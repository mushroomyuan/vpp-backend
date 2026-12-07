package jwt

import "github.com/golang-jwt/jwt/v5"

// AuthorizedParty extracts the azp claim (the caller's client_id). azp — not
// sub — identifies the calling service: for client_credentials the sub is the
// application's owner/name, not the caller.
func AuthorizedParty(claims jwt.MapClaims) string {
	azp, _ := claims["azp"].(string)
	return azp
}
