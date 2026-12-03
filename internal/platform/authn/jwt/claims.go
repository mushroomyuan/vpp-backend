package jwt

import (
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
)

// HasInternalScope reports whether the verified claims' scope contains the
// east-west scope ("internal").
func HasInternalScope(claims jwt.MapClaims) bool {
	scope, _ := claims["scope"].(string)
	for _, s := range strings.Fields(scope) {
		if s == authn.InternalScope {
			return true
		}
	}
	return false
}

// AuthorizedParty extracts the azp claim (the caller's client_id). azp — not
// sub — identifies the calling service: for client_credentials the sub is the
// application's owner/name, not the caller.
func AuthorizedParty(claims jwt.MapClaims) string {
	azp, _ := claims["azp"].(string)
	return azp
}
