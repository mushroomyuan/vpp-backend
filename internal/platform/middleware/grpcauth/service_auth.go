// Package grpcauth provides the gRPC policy-enforcement middleware for
// service-to-service credentials.
package grpcauth

import (
	"context"
	"fmt"
	"strings"

	gjwt "github.com/golang-jwt/jwt/v5"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// ServiceIdentityResolver verifies the caller's service credential from the
// incoming context and returns the verified ServiceIdentity. Implementations
// may verify a bearer JWT (NewJWTServiceResolver) or, later, an mTLS SAN.
type ServiceIdentityResolver func(ctx context.Context) (identity.ServiceIdentity, error)

// ServiceConfig configures ServiceAuthUnaryServerInterceptor.
type ServiceConfig struct {
	// Mode is enforce or off. off bypasses both authentication and
	// authorization for local debugging.
	Mode authn.Mode
	// Resolver verifies the inbound service credential. It must be non-nil
	// in enforce mode.
	Resolver ServiceIdentityResolver
	// Rules maps a full method to its allowed caller names (azp). A method
	// absent from Rules is fail-closed: denied in enforce.
	Rules map[string]authn.ServiceRule
	// Metrics records denials; may be nil.
	Metrics *authn.Metrics
}

// healthMethodPrefix is the standard gRPC health-checking service. Kubelet's
// gRPC probes call Health/Check without credentials, so it must bypass the
// service-auth allowlist. Health/Watch is a stream and is not covered by this
// unary interceptor either.
const healthMethodPrefix = "/grpc.health.v1.Health/"

// ServiceAuthUnaryServerInterceptor enforces the east-west caller allowlist.
// off bypasses everything; enforce rejects missing/invalid credentials with
// Unauthenticated and non-allowlisted callers with PermissionDenied.
func ServiceAuthUnaryServerInterceptor(cfg ServiceConfig) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		switch cfg.Mode {
		case authn.ModeOff:
			return handler(ctx, req)
		case authn.ModeEnforce:
			return enforceUnary(ctx, req, info, handler, cfg)
		default:
			return nil, status.Error(codes.Internal, "invalid auth mode")
		}
	}
}

func enforceUnary(
	ctx context.Context,
	req any,
	info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
	cfg ServiceConfig,
) (any, error) {
	if strings.HasPrefix(info.FullMethod, healthMethodPrefix) {
		return handler(ctx, req)
	}
	if cfg.Resolver == nil {
		return nil, status.Error(codes.Internal, "service auth resolver not configured")
	}

	rule, known := cfg.Rules[info.FullMethod]
	svc, err := cfg.Resolver(ctx)
	if err != nil {
		cfg.deny("", info.FullMethod, err)
		return nil, status.Error(codes.Unauthenticated, "missing or invalid service credentials")
	}
	if svc.Name == "" {
		cfg.deny("", info.FullMethod, fmt.Errorf("empty caller name"))
		return nil, status.Error(codes.Unauthenticated, "missing caller identity")
	}

	if !known || !containsCaller(rule.Callers, svc.Name) {
		cfg.deny(svc.Name, info.FullMethod, fmt.Errorf("caller %q not allowlisted", svc.Name))
		return nil, status.Error(codes.PermissionDenied, "caller not allowlisted for this method")
	}
	return handler(identity.NewServiceContext(ctx, svc), req)
}

func containsCaller(callers []string, name string) bool {
	for _, c := range callers {
		if c == name {
			return true
		}
	}
	return false
}

func (c ServiceConfig) deny(caller, method string, err error) {
	if c.Metrics != nil {
		c.Metrics.ObserveIdentityDenied(caller, method)
	}
	logrus.WithError(err).WithFields(logrus.Fields{
		"caller": caller,
		"method": method,
		"mode":   c.Mode,
	}).Warn("service auth rejected")
}

// serviceTokenVerifier is the consumer-side seam for the verifier used by
// NewJWTServiceResolver. It is deliberately unexported: production passes
// *jwt.Verifier, which satisfies it structurally and needs no registration,
// while tests pass a fake so the resolver's own branches (metadata → bearer →
// Verify → azp → ServiceIdentity) stay covered without a live JWKS.
//
// This is a test seam, not a second abstraction: swapping the credential type
// (e.g. an mTLS SAN) still happens one level up, through
// ServiceIdentityResolver.
type serviceTokenVerifier interface {
	Verify(ctx context.Context, rawToken string) (gjwt.MapClaims, error)
}

// NewJWTServiceResolver builds a ServiceIdentityResolver that reads the Bearer
// token from incoming gRPC metadata, verifies it with v (iss/exp/aud/kid/RS256),
// and returns the azp claim as the caller's name. The verifier is configured
// with the service's allowed caller audiences, so aud is checked there.
func NewJWTServiceResolver(v serviceTokenVerifier) ServiceIdentityResolver {
	return func(ctx context.Context) (identity.ServiceIdentity, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		raw := authn.BearerToken(firstMetadata(md, "authorization"))
		if raw == "" {
			return identity.ServiceIdentity{}, status.Error(codes.Unauthenticated, "missing bearer token")
		}
		claims, err := v.Verify(ctx, raw)
		if err != nil {
			return identity.ServiceIdentity{}, err
		}
		name := jwt.AuthorizedParty(claims)
		if name == "" {
			return identity.ServiceIdentity{}, status.Error(codes.Unauthenticated, "token missing azp")
		}
		return identity.ServiceIdentity{Name: name}, nil
	}
}

func firstMetadata(md metadata.MD, key string) string {
	if md == nil {
		return ""
	}
	values := md.Get(key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
