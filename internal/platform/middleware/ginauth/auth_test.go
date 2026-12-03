package ginauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	gjwt "github.com/golang-jwt/jwt/v5"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
)

type fakeVerifier struct {
	claims gjwt.MapClaims
	err    error
}

func (f fakeVerifier) Verify(context.Context, string) (gjwt.MapClaims, error) {
	return f.claims, f.err
}

type allowChecker struct{ allowed bool }

func (a allowChecker) Allow(context.Context, identity.Principal, string, string) (authz.Decision, error) {
	return authz.Decision{Allowed: a.allowed}, nil
}

func userClaims() gjwt.MapClaims {
	return gjwt.MapClaims{
		"sub":   "u1",
		"owner": "default",
		"name":  "admin",
		"roles": []any{map[string]any{"name": "admin", "owner": "default"}},
	}
}

func newTestRouter(cfg Config, checker authz.PermissionChecker) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Middleware(cfg, nil, checker))
	r.GET("/api/tenants/default/sites", func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

func TestJWTAuth_ObserveVerifyFailureContinues(t *testing.T) {
	r := newTestRouter(Config{
		Mode:     authn.ModeObserve,
		Verifier: fakeVerifier{err: errors.New("bad token")},
	}, allowChecker{true})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/sites", nil)
	req.Header.Set("Authorization", "Bearer x")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestJWTAuth_EnforceVerifyFailureRejects(t *testing.T) {
	r := newTestRouter(Config{
		Mode:     authn.ModeEnforce,
		Verifier: fakeVerifier{err: errors.New("bad token")},
	}, allowChecker{true})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/sites", nil)
	req.Header.Set("Authorization", "Bearer x")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestJWTAuth_EnforceVerifyOKAllows(t *testing.T) {
	r := newTestRouter(Config{
		Mode:     authn.ModeEnforce,
		Verifier: fakeVerifier{claims: userClaims()},
		TenantID: func(p string) (string, bool) { return "default", true },
		Catalog:  func(m, p string) (string, string) { return "resource:sites", "read" },
	}, allowChecker{true})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/sites", nil)
	req.Header.Set("Authorization", "Bearer x")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestJWTAuth_EnforceRBACDeny(t *testing.T) {
	r := newTestRouter(Config{
		Mode:     authn.ModeEnforce,
		Verifier: fakeVerifier{claims: userClaims()},
		TenantID: func(p string) (string, bool) { return "default", true },
		Catalog:  func(m, p string) (string, string) { return "resource:sites", "read" },
	}, allowChecker{false})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/sites", nil)
	req.Header.Set("Authorization", "Bearer x")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("code=%d", w.Code)
	}
}

func TestLegacy_BypassWhenTrustFalse(t *testing.T) {
	r := newTestRouter(Config{TrustProxyHeaders: false}, nil)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/sites", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d", w.Code)
	}
}
