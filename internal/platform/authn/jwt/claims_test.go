package jwt

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestAuthorizedParty(t *testing.T) {
	if got := AuthorizedParty(jwt.MapClaims{"azp": "vpp-gateway-svc"}); got != "vpp-gateway-svc" {
		t.Fatalf("azp=%q", got)
	}
	if got := AuthorizedParty(jwt.MapClaims{}); got != "" {
		t.Fatalf("missing azp=%q", got)
	}
}
