package httpgateway

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/ginauth"
)

// AuthConfig is the shared gin auth middleware config; the service fills in
// its own tenant extractor and catalog automatically.
type AuthConfig = ginauth.Config

var tenantPathRE = regexp.MustCompile(`^/api/tenants/([^/]+)(?:/|$)`)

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
	return resourceOf(path), actionOf(method)
}

func resourceOf(path string) string {
	switch {
	case strings.Contains(path, "/aggregation"):
		return "telemetry:aggregation"
	case strings.Contains(path, "/snapshot"):
		return "telemetry:snapshots"
	case strings.Contains(path, "/telemetry"):
		return "telemetry:telemetry"
	default:
		return ""
	}
}

func actionOf(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead:
		return "read"
	default:
		return ""
	}
}

// AuthMiddleware is the service's user-JWT / legacy-X-Userinfo PEP. It wires
// the service-specific tenant extractor and catalog into the shared middleware.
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
