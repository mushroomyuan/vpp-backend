package grpcauth

import (
	"context"
	"errors"
	"testing"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testMethod = "/resourcepb.ResourceService/ListPoints"

func invokeService(t *testing.T, interceptor grpc.UnaryServerInterceptor, handler grpc.UnaryHandler) (any, error) {
	t.Helper()
	info := &grpc.UnaryServerInfo{FullMethod: testMethod}
	return interceptor(context.Background(), "req", info, handler)
}

func okHandler(ctx context.Context, req any) (any, error) {
	return "ok", nil
}

func fixedResolver(svc identity.ServiceIdentity, err error) ServiceIdentityResolver {
	return func(ctx context.Context) (identity.ServiceIdentity, error) {
		return svc, err
	}
}

func rules(method string, callers []string) map[string]authn.ServiceRule {
	return map[string]authn.ServiceRule{method: {Callers: callers}}
}

func TestServiceAuthOffBypasses(t *testing.T) {
	calls := 0
	handler := func(ctx context.Context, req any) (any, error) {
		calls++
		return "ok", nil
	}
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{Mode: authn.ModeOff})
	if _, err := invokeService(t, interceptor, handler); err != nil {
		t.Fatalf("off mode should pass through: %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler calls=%d", calls)
	}
}

func TestServiceAuthEnforceAllowlisted(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{
		Mode:     authn.ModeEnforce,
		Resolver: fixedResolver(identity.ServiceIdentity{Name: "vpp-gateway-svc"}, nil),
		Rules:    rules(testMethod, []string{"vpp-gateway-svc"}),
	})
	got, err := invokeService(t, interceptor, func(ctx context.Context, req any) (any, error) {
		svc, ok := identity.ServiceFromContext(ctx)
		if !ok || svc.Name != "vpp-gateway-svc" {
			return nil, errors.New("identity not attached")
		}
		return "ok", nil
	})
	if err != nil || got != "ok" {
		t.Fatalf("allowlisted caller should pass: got=%v err=%v", got, err)
	}
}

func TestServiceAuthEnforceNotAllowlisted(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{
		Mode:     authn.ModeEnforce,
		Resolver: fixedResolver(identity.ServiceIdentity{Name: "vpp-intruder-svc"}, nil),
		Rules:    rules(testMethod, []string{"vpp-gateway-svc"}),
	})
	_, err := invokeService(t, interceptor, okHandler)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied, got %v", err)
	}
}

func TestServiceAuthEnforceUnknownMethod(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{
		Mode:     authn.ModeEnforce,
		Resolver: fixedResolver(identity.ServiceIdentity{Name: "vpp-gateway-svc"}, nil),
		Rules:    map[string]authn.ServiceRule{},
	})
	_, err := invokeService(t, interceptor, okHandler)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for unknown method, got %v", err)
	}
}

func TestServiceAuthEnforceMissingToken(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{
		Mode:     authn.ModeEnforce,
		Resolver: fixedResolver(identity.ServiceIdentity{}, errors.New("missing token")),
		Rules:    rules(testMethod, []string{"vpp-gateway-svc"}),
	})
	_, err := invokeService(t, interceptor, okHandler)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}
}

func TestServiceAuthEnforceNilResolverFailsClosed(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{
		Mode:  authn.ModeEnforce,
		Rules: rules(testMethod, []string{"vpp-gateway-svc"}),
	})
	_, err := invokeService(t, interceptor, okHandler)
	if status.Code(err) != codes.Internal {
		t.Fatalf("expected Internal, got %v", err)
	}
}

func TestServiceAuthEnforceHealthBypasses(t *testing.T) {
	for _, method := range []string{
		"/grpc.health.v1.Health/Check",
		"/grpc.health.v1.Health/Watch",
	} {
		interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{Mode: authn.ModeEnforce})
		info := &grpc.UnaryServerInfo{FullMethod: method}
		got, err := interceptor(context.Background(), "req", info, okHandler)
		if err != nil || got != "ok" {
			t.Fatalf("%s should bypass service auth: got=%v err=%v", method, got, err)
		}
	}
}

func TestServiceAuthInvalidModeFailsClosed(t *testing.T) {
	interceptor := ServiceAuthUnaryServerInterceptor(ServiceConfig{Mode: "observe"})
	_, err := invokeService(t, interceptor, okHandler)
	if status.Code(err) != codes.Internal {
		t.Fatalf("expected Internal, got %v", err)
	}
}
