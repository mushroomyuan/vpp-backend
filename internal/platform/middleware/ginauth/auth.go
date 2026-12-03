// Package ginauth provides the shared gin HTTP identity and authorization
// middleware used by every service that exposes user-facing HTTP APIs. In
// observe/enforce mode it verifies the northbound user JWT from the
// Authorization header; in off mode it preserves the legacy trusted-proxy
// X-Userinfo path.
package ginauth

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	gjwt "github.com/golang-jwt/jwt/v5"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/casdoor"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
)

const principalKey = "vpp_principal"

// UserVerifier verifies a raw bearer token into verified claims.
// *jwt.Verifier satisfies it; tests may provide a fake.
type UserVerifier interface {
	Verify(ctx context.Context, rawToken string) (gjwt.MapClaims, error)
}

// Config configures Middleware. TenantID and Catalog are service-specific;
// a nil TenantID disables tenant binding and a nil Catalog denies every
// request (misconfiguration).
type Config struct {
	// Mode is off/observe/enforce for the service-side user-JWT verifier.
	// off falls back to the legacy trust-proxy-headers path.
	Mode authn.Mode
	// TrustProxyHeaders requires a valid X-Userinfo header when Mode is off.
	// When off and false, auth is fully bypassed (local debug).
	TrustProxyHeaders bool
	// Verifier verifies user JWTs when Mode is observe/enforce.
	Verifier UserVerifier
	// TenantID extracts the path tenant for tenant binding. nil disables binding.
	TenantID func(path string) (string, bool)
	// Catalog maps a request to (resource, action). An empty resource or action
	// denies the request.
	Catalog func(method, path string) (resource, action string)
}

// Middleware enforces identity, path-tenant binding, and PermissionChecker.
// In off mode it keeps the legacy X-Userinfo path; in observe/enforce it
// verifies the user JWT from Authorization. checker must be non-nil when auth
// is active.
func Middleware(cfg Config, parsePrincipal authn.PrincipalParser, checker authz.PermissionChecker) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !cfg.Mode.IsZero() {
			jwtAuth(c, cfg, checker)
			return
		}
		legacyAuth(c, cfg, parsePrincipal, checker)
	}
}

// legacyAuth preserves the legacy X-Userinfo path used when Mode is off.
func legacyAuth(c *gin.Context, cfg Config, parsePrincipal authn.PrincipalParser, checker authz.PermissionChecker) {
	if !cfg.TrustProxyHeaders {
		c.Next()
		return
	}
	if c.Request.Method == http.MethodOptions {
		c.Next()
		return
	}
	if parsePrincipal == nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "principal parser not configured",
		})
		return
	}

	principal, err := parsePrincipal(c.GetHeader("X-Userinfo"))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
			"error": "missing or invalid X-Userinfo (enable APISIX OIDC or set auth.trust-proxy-headers: false for local debug)",
		})
		return
	}

	enforcePrincipal(c, cfg, principal, checker)
}

// jwtAuth verifies the user JWT from Authorization. observe records failures
// and continues; enforce rejects with 401.
func jwtAuth(c *gin.Context, cfg Config, checker authz.PermissionChecker) {
	if c.Request.Method == http.MethodOptions {
		c.Next()
		return
	}
	if cfg.Verifier == nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "jwt verifier not configured",
		})
		return
	}

	claims, err := cfg.Verifier.Verify(c.Request.Context(), authn.BearerToken(c.GetHeader("Authorization")))
	if err != nil {
		logrus.WithError(err).Warn("user JWT verification failed")
		if cfg.Mode == authn.ModeEnforce {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing or invalid bearer token"})
			return
		}
		// observe: continue without a principal (the verifier records the metric)
		c.Next()
		return
	}

	principal, err := casdoor.ParseClaims(map[string]any(claims))
	if err != nil {
		logrus.WithError(err).Warn("map verified claims to principal")
		if cfg.Mode == authn.ModeEnforce {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid user identity"})
			return
		}
		c.Next()
		return
	}

	enforcePrincipal(c, cfg, principal, checker)
}

// enforcePrincipal performs path-tenant binding and RBAC, then attaches the
// verified principal. Shared by the JWT and legacy paths.
func enforcePrincipal(c *gin.Context, cfg Config, principal identity.Principal, checker authz.PermissionChecker) {
	if cfg.TenantID != nil {
		if pathTenant, ok := cfg.TenantID(c.Request.URL.Path); ok {
			if pathTenant != principal.TenantID {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"error": "tenant mismatch: path tenant does not match identity TenantID",
				})
				return
			}
		}
	}

	if checker == nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "authorization checker not configured",
		})
		return
	}
	if cfg.Catalog == nil {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
			"error": "authorization catalog not configured",
		})
		return
	}

	resource, action := cfg.Catalog(c.Request.Method, c.Request.URL.Path)
	if resource == "" || action == "" {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error": "forbidden: role cannot perform this action",
		})
		return
	}

	decision, err := checker.Allow(c.Request.Context(), principal, resource, action)
	if err != nil {
		logrus.WithError(err).WithFields(logrus.Fields{
			"resource": resource,
			"action":   action,
			"user":     principal.Username,
		}).Error("authz Allow failed")
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error": "forbidden: authorization error",
		})
		return
	}
	if !decision.Allowed {
		msg := "forbidden: role cannot perform this action"
		if decision.Degraded {
			msg = "forbidden: authorization unavailable or policy stale"
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": msg})
		return
	}
	if decision.Degraded {
		logrus.WithFields(logrus.Fields{
			"resource": resource,
			"action":   action,
			"user":     principal.Username,
			"roles":    principal.Roles,
		}).Warn("authz decision made in degraded mode")
	}

	c.Set(principalKey, principal)
	c.Request = c.Request.WithContext(identity.NewContext(c.Request.Context(), principal))
	c.Next()
}

// PrincipalFromGin returns the authenticated principal set by Middleware.
func PrincipalFromGin(c *gin.Context) (identity.Principal, bool) {
	v, ok := c.Get(principalKey)
	if !ok {
		return identity.Principal{}, false
	}
	principal, ok := v.(identity.Principal)
	return principal, ok
}
