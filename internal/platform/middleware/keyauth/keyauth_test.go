package keyauth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
)

func staticResolver() Resolver {
	return StaticKeys(map[string]string{
		"k-sim": "vpp-simulator",
	})
}

func newRouter(t *testing.T, cfg Config) (*gin.Engine, *bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var attached bool
	r.Use(Middleware(cfg))
	r.POST("/api/v1/tenants/default/telemetry:ingest", func(c *gin.Context) {
		_, attached = identity.ExternalFromContext(c.Request.Context())
		c.Status(http.StatusOK)
	})
	return r, &attached
}

func post(t *testing.T, r *gin.Engine, key string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants/default/telemetry:ingest", nil)
	if key != "" {
		req.Header.Set("X-API-KEY", key)
	}
	r.ServeHTTP(w, req)
	return w
}

func TestOffPassthrough(t *testing.T) {
	r, attached := newRouter(t, Config{Mode: authn.ModeOff, Resolver: staticResolver()})
	if w := post(t, r, ""); w.Code != http.StatusOK {
		t.Fatalf("off code=%d", w.Code)
	}
	if *attached {
		t.Fatal("off must not attach identity")
	}
}

func TestObserveMissingKeyContinues(t *testing.T) {
	r, attached := newRouter(t, Config{Mode: authn.ModeObserve, Resolver: staticResolver()})
	if w := post(t, r, ""); w.Code != http.StatusOK {
		t.Fatalf("observe missing code=%d", w.Code)
	}
	if *attached {
		t.Fatal("missing key must not attach identity")
	}
}

func TestObserveInvalidKeyContinues(t *testing.T) {
	r, attached := newRouter(t, Config{Mode: authn.ModeObserve, Resolver: staticResolver()})
	if w := post(t, r, "wrong"); w.Code != http.StatusOK {
		t.Fatalf("observe invalid code=%d", w.Code)
	}
	if *attached {
		t.Fatal("invalid key must not attach identity")
	}
}

func TestEnforceMissingKeyRejects(t *testing.T) {
	r, _ := newRouter(t, Config{Mode: authn.ModeEnforce, Resolver: staticResolver()})
	if w := post(t, r, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("enforce missing code=%d", w.Code)
	}
}

func TestEnforceInvalidKeyRejects(t *testing.T) {
	r, _ := newRouter(t, Config{Mode: authn.ModeEnforce, Resolver: staticResolver()})
	if w := post(t, r, "wrong"); w.Code != http.StatusUnauthorized {
		t.Fatalf("enforce invalid code=%d", w.Code)
	}
}

func TestEnforceValidKeyAttachesClient(t *testing.T) {
	r, attached := newRouter(t, Config{Mode: authn.ModeEnforce, Resolver: staticResolver()})
	if w := post(t, r, "k-sim"); w.Code != http.StatusOK {
		t.Fatalf("enforce valid code=%d body=%s", w.Code, w.Body.String())
	}
	if !*attached {
		t.Fatal("valid key must attach identity")
	}
}
