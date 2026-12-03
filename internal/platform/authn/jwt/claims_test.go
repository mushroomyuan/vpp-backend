package jwt

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestHasInternalScope(t *testing.T) {
	cases := []struct {
		scope string
		want  bool
	}{
		{"", false},
		{"internal", true},
		{"internal profile", true},
		{"profile internal", true},
		{"external", false},
	}
	for _, c := range cases {
		claims := jwt.MapClaims{"scope": c.scope}
		if got := HasInternalScope(claims); got != c.want {
			t.Errorf("HasInternalScope(%q)=%v want %v", c.scope, got, c.want)
		}
	}
}

func TestAuthorizedParty(t *testing.T) {
	if got := AuthorizedParty(jwt.MapClaims{"azp": "vpp-gateway-svc"}); got != "vpp-gateway-svc" {
		t.Fatalf("azp=%q", got)
	}
	if got := AuthorizedParty(jwt.MapClaims{}); got != "" {
		t.Fatalf("missing azp=%q", got)
	}
}
