package http

import (
	"regexp"

	"github.com/gin-gonic/gin"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/ginauth"
)

// AuthConfig is the shared gin auth middleware config; alarm fills in its own
// tenant extractor and catalog automatically.
type AuthConfig = ginauth.Config

// tenantPathRE matches alarm's /api/v1/tenants/<tenant>/... routes.
var tenantPathRE = regexp.MustCompile(`^/api/v1/tenants/([^/]+)(?:/|$)`)

// TenantID extracts the path tenant for tenant binding.
func TenantID(path string) (string, bool) {
	m := tenantPathRE.FindStringSubmatch(path)
	if len(m) < 2 {
		return "", false
	}
	return m[1], true
}

// Catalog maps a request to (resource, action) for authorization.
func Catalog(method, path string) (resource, action string) {
	return resourceOf(path), actionOf(method, path)
}

// AuthMiddleware is alarm's user-JWT / legacy-X-Userinfo PEP. It wires the
// service-specific tenant extractor and catalog into the shared middleware.
func AuthMiddleware(cfg AuthConfig, parsePrincipal authn.PrincipalParser, checker authz.PermissionChecker) gin.HandlerFunc {
	if cfg.TenantID == nil {
		cfg.TenantID = TenantID
	}
	if cfg.Catalog == nil {
		cfg.Catalog = Catalog
	}
	return ginauth.Middleware(cfg, parsePrincipal, checker)
}

// PrincipalFromGin returns the authenticated principal set by AuthMiddleware.
func PrincipalFromGin(c *gin.Context) (identity.Principal, bool) {
	return ginauth.PrincipalFromGin(c)
}
