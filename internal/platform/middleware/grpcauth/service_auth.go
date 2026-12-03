package grpcauth

import (
	"context"
	"fmt"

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
	// Mode is the global enforcement level (authn.ModeOff/Observe/Enforce).
	Mode authn.Mode
	// Resolver verifies the inbound service credential.
	Resolver ServiceIdentityResolver
	// Rules maps a full method to its allowed caller names (azp) and an
	// optional per-method enforcement escalation. A method absent from Rules
	// is fail-closed: allowed only in observe, denied in enforce.
	Rules map[string]authn.ServiceRule
	// Metrics records denials; may be nil.
	Metrics *authn.Metrics
}

// ServiceAuthUnaryServerInterceptor enforces the east-west caller allowlist.
// Behavior by mode:
//
//	off:     passthrough.
//	observe: verify and allowlist-check, but never reject — only metrics/log.
//	enforce: reject missing/invalid credentials (Unauthenticated) and
//	         non-allowlisted callers (PermissionDenied).
//
// A per-method rule with Enforce=true escalates that method to reject
// regardless of the global mode, so one safe pair can be hardened while the
// rest stays in observe. A verified identity is always attached to the
// context, including in observe mode.
func ServiceAuthUnaryServerInterceptor(cfg ServiceConfig) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		if cfg.Mode == "" || cfg.Mode == authn.ModeOff || cfg.Resolver == nil {
			return handler(ctx, req)
		}

		rule, known := cfg.Rules[info.FullMethod]
		enforce := cfg.Mode == authn.ModeEnforce || (known && rule.Enforce)

		svc, err := cfg.Resolver(ctx)
		if err != nil {
			cfg.deny("", info.FullMethod, err)
			if enforce {
				return nil, status.Error(codes.Unauthenticated, "missing or invalid service credentials")
			}
			return handler(ctx, req)
		}
		if svc.Name == "" {
			cfg.deny("", info.FullMethod, fmt.Errorf("empty caller name"))
			if enforce {
				return nil, status.Error(codes.Unauthenticated, "missing caller identity")
			}
			return handler(ctx, req)
		}

		authCtx := identity.NewServiceContext(ctx, svc)
		if !known || !containsCaller(rule.Callers, svc.Name) {
			cfg.deny(svc.Name, info.FullMethod, fmt.Errorf("caller %q not allowlisted", svc.Name))
			if enforce {
				return nil, status.Error(codes.PermissionDenied, "caller not allowlisted for this method")
			}
			return handler(authCtx, req)
		}
		return handler(authCtx, req)
	}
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
	}).Warn("service auth rejected or absent")
}

// NewJWTServiceResolver builds a ServiceIdentityResolver that reads the Bearer
// token from incoming gRPC metadata, verifies it with v (iss/exp/kid/RS256),
// requires the east-west scope ("internal"), and returns the azp claim as the
// caller's name.
func NewJWTServiceResolver(v *jwt.Verifier) ServiceIdentityResolver {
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
		if !jwt.HasInternalScope(claims) {
			return identity.ServiceIdentity{}, status.Error(codes.Unauthenticated, "token missing internal scope")
		}
		name := jwt.AuthorizedParty(claims)
		if name == "" {
			return identity.ServiceIdentity{}, status.Error(codes.Unauthenticated, "token missing azp")
		}
		return identity.ServiceIdentity{Name: name}, nil
	}
}
