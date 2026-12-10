package grpcauth

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type fakeTokenProvider struct {
	token string
	err   error
	calls int
}

func (f *fakeTokenProvider) Token(ctx context.Context) (string, error) {
	f.calls++
	return f.token, f.err
}

// invokeClient runs an outbound unary interceptor and reports the outgoing
// metadata the invoker would have put on the wire.
func invokeClient(
	t *testing.T,
	interceptor grpc.UnaryClientInterceptor,
	ctx context.Context,
) (md metadata.MD, err error) {
	t.Helper()
	invoker := func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		opts ...grpc.CallOption,
	) error {
		if method != "/resourcepb.ResourceService/ListPoints" {
			t.Fatalf("method = %q", method)
		}
		out, ok := metadata.FromOutgoingContext(ctx)
		if !ok {
			t.Fatal("invoker received no outgoing metadata")
		}
		md = out
		return nil
	}
	err = interceptor(ctx, "/resourcepb.ResourceService/ListPoints", "req", "reply", nil, invoker)
	return md, err
}

func TestServiceTokenUnaryClientInterceptorInjectsBearer(t *testing.T) {
	p := &fakeTokenProvider{token: "svc-token"}
	interceptor := ServiceTokenUnaryClientInterceptor(p)

	for i := 1; i <= 2; i++ {
		md, err := invokeClient(t, interceptor, context.Background())
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		got := md.Get("authorization")
		if len(got) != 1 || got[0] != "Bearer svc-token" {
			t.Fatalf("call %d: authorization = %v", i, got)
		}
	}
	// The interceptor asks the provider per RPC so a rotated token is picked up
	// without re-dialing; caching is the provider's job (token.Source).
	if p.calls != 2 {
		t.Fatalf("provider calls = %d, want 2", p.calls)
	}
}

func TestServiceTokenUnaryClientInterceptorPreservesCallerMetadata(t *testing.T) {
	interceptor := ServiceTokenUnaryClientInterceptor(&fakeTokenProvider{token: "svc-token"})
	ctx := metadata.AppendToOutgoingContext(context.Background(), "x-request-id", "abc")

	md, err := invokeClient(t, interceptor, ctx)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if got := md.Get("x-request-id"); len(got) != 1 || got[0] != "abc" {
		t.Fatalf("x-request-id = %v", got)
	}
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer svc-token" {
		t.Fatalf("authorization = %v", got)
	}
}

func TestServiceTokenUnaryClientInterceptorProviderErrorAbortsRPC(t *testing.T) {
	boom := errors.New("token endpoint down")
	interceptor := ServiceTokenUnaryClientInterceptor(&fakeTokenProvider{err: boom})

	invoked := false
	invoker := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		invoked = true
		return nil
	}
	err := interceptor(context.Background(), "/svc/Method", nil, nil, nil, invoker)
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped %v", err, boom)
	}
	if invoked {
		t.Fatal("invoker must not run without a service token")
	}
}

func TestServiceTokenUnaryClientInterceptorNilProviderPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil provider must panic at assembly, not call anonymously")
		}
	}()
	ServiceTokenUnaryClientInterceptor(nil)
}
