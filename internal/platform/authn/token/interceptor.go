package token

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// ServiceTokenUnaryClientInterceptor injects the caller's service token as an
// Authorization: Bearer header on every outbound unary RPC. It uses the
// Provider seam so the credential source can be swapped without touching
// callers. Token acquisition failures abort the RPC — a service must not make
// anonymous east-west calls once enforcement is on.
func ServiceTokenUnaryClientInterceptor(p Provider) grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply interface{},
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		if p == nil {
			return invoker(ctx, method, req, reply, cc, opts...)
		}
		token, err := p.Token(ctx)
		if err != nil {
			return fmt.Errorf("token: obtain service token: %w", err)
		}
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
