package grpcauth

import (
	"context"
	"errors"
	"strings"
	"testing"

	gjwt "github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type fakeServiceVerifier struct {
	claims gjwt.MapClaims
	err    error
	raw    string
	calls  int
}

func (f *fakeServiceVerifier) Verify(_ context.Context, raw string) (gjwt.MapClaims, error) {
	f.calls++
	f.raw = raw
	return f.claims, f.err
}

func serviceCtx(pairs ...string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(pairs...))
}

func TestNewJWTServiceResolverReadsBearerToken(t *testing.T) {
	v := &fakeServiceVerifier{claims: gjwt.MapClaims{"azp": "vpp-gateway-svc"}}
	resolve := NewJWTServiceResolver(v)

	svc, err := resolve(serviceCtx("authorization", "Bearer svc-token"))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if svc.Name != "vpp-gateway-svc" {
		t.Fatalf("caller = %q, want vpp-gateway-svc", svc.Name)
	}
	// The resolver must hand the verifier the raw token, not the header value.
	if v.raw != "svc-token" {
		t.Fatalf("verifier saw raw = %q, want svc-token", v.raw)
	}
}

func TestNewJWTServiceResolverMissingMetadata(t *testing.T) {
	v := &fakeServiceVerifier{claims: gjwt.MapClaims{"azp": "vpp-gateway-svc"}}
	resolve := NewJWTServiceResolver(v)

	_, err := resolve(context.Background())
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}
	if v.calls != 0 {
		t.Fatalf("verifier must not run without a token, calls = %d", v.calls)
	}
}

func TestNewJWTServiceResolverRejectsNonBearerScheme(t *testing.T) {
	resolve := NewJWTServiceResolver(&fakeServiceVerifier{})

	_, err := resolve(serviceCtx("authorization", "Basic dXNlcjpwYXNz"))
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}
}

func TestNewJWTServiceResolverPropagatesVerifyError(t *testing.T) {
	boom := errors.New("signature invalid")
	resolve := NewJWTServiceResolver(&fakeServiceVerifier{err: boom})

	_, err := resolve(serviceCtx("authorization", "Bearer bad"))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func TestNewJWTServiceResolverMissingAZP(t *testing.T) {
	// A valid token without azp identifies nobody: denied, not an empty caller.
	resolve := NewJWTServiceResolver(&fakeServiceVerifier{claims: gjwt.MapClaims{"sub": "svc"}})

	_, err := resolve(serviceCtx("authorization", "Bearer svc-token"))
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}
	if !strings.Contains(err.Error(), "azp") {
		t.Fatalf("err = %v, want mention of azp", err)
	}
}
