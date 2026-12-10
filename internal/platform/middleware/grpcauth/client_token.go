package grpcauth

import (
	"context"
	"fmt"

	"github.com/mushroomyuan/vpp-backend/platform/authn/token"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// ServiceTokenUnaryClientInterceptor injects the caller's service token as an
// Authorization: Bearer header on every outbound unary RPC. It uses the
// token.Provider seam so the credential source can be swapped without touching
// callers. Token acquisition failures abort the RPC — a service must not make
// anonymous east-west calls once enforcement is on.
//
// p must be non-nil. "This service presents no outbound identity" is expressed
// by not installing the interceptor (see the dial sites), never by passing nil:
// a nil-tolerant interceptor turns a missing auth.service.client-id into
// anonymous traffic that only fails at the callee, as Unauthenticated, with the
// cause several hops away from the misconfiguration. Passing nil panics at
// assembly instead (same fail-fast rule as the adapter constructors).
func ServiceTokenUnaryClientInterceptor(p token.Provider) grpc.UnaryClientInterceptor {
	if p == nil {
		panic("grpcauth: ServiceTokenUnaryClientInterceptor parameter p is nil; do not install the interceptor instead of passing a nil provider")
	}
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		token, err := p.Token(ctx)
		if err != nil {
			return fmt.Errorf("token: obtain service token: %w", err)
		}
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
