package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	gjwt "github.com/golang-jwt/jwt/v5"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
)

// fakeUserVerifier returns pre-baked claims so the JWT path can be exercised
// without a JWKS endpoint.
type fakeUserVerifier struct {
	claims gjwt.MapClaims
	err    error
}

func (f fakeUserVerifier) Verify(context.Context, string) (gjwt.MapClaims, error) {
	return f.claims, f.err
}

func jwtClaims(tenant, role string) gjwt.MapClaims {
	return gjwt.MapClaims{
		"sub":   "u-" + role,
		"owner": tenant,
		"name":  role,
		"roles": []any{map[string]any{"name": role, "owner": tenant}},
	}
}

// TestAuthMiddleware_EnforceJWT pins the wiring the thin wrapper is
// responsible for: in JWT mode it must still inject alarm's own tenant
// extractor and catalog (a nil catalog would deny every request).
func TestAuthMiddleware_EnforceJWT(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(AuthMiddleware(AuthConfig{
		Mode:     authn.ModeEnforce,
		Verifier: fakeUserVerifier{claims: jwtClaims("default", "viewer")},
	}, nil, mustHealthyChecker(t)))
	r.GET("/api/v1/tenants/default/alarms", func(c *gin.Context) {
		if _, ok := PrincipalFromGin(c); !ok {
			t.Fatal("verified principal not attached")
		}
		c.Status(http.StatusOK)
	})
	r.POST("/api/v1/tenants/default/alarms/a1/ack", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/default/alarms", nil)
	req.Header.Set("Authorization", "Bearer fake")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("viewer read code=%d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tenants/default/alarms/a1/ack", nil)
	req.Header.Set("Authorization", "Bearer fake")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("viewer ack code=%d body=%s", w.Code, w.Body.String())
	}
}

// TestAuthMiddleware_EnforceJWTRejectsMissingToken keeps the 401 contract.
func TestAuthMiddleware_EnforceJWTRejectsMissingToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(AuthMiddleware(AuthConfig{
		Mode:     authn.ModeEnforce,
		Verifier: fakeUserVerifier{err: errors.New("bad token")},
	}, nil, mustHealthyChecker(t)))
	r.GET("/api/v1/tenants/default/alarms", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/default/alarms", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}
