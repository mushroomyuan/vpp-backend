package httpgateway

import (
	"context"
	"errors"
	"strings"

	gjwt "github.com/golang-jwt/jwt/v5"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
)

// testUserVerifier maps a synthetic bearer token "tenant|role" to claims so
// middleware tests exercise the JWT path without a real IdP.
type testUserVerifier struct{}

func (testUserVerifier) Verify(_ context.Context, raw string) (gjwt.MapClaims, error) {
	tenant, role, ok := strings.Cut(raw, "|")
	if !ok || tenant == "" || role == "" {
		return nil, errors.New("invalid test token")
	}
	return gjwt.MapClaims{
		"sub":   "u-" + role,
		"owner": tenant,
		"name":  role,
		"roles": []any{map[string]any{"name": role, "owner": tenant}},
	}, nil
}

func enforceConfig() AuthConfig {
	return AuthConfig{Mode: authn.ModeEnforce, Verifier: testUserVerifier{}}
}

func enforceConfigNoVerifier() AuthConfig {
	return AuthConfig{Mode: authn.ModeEnforce}
}

func offConfig() AuthConfig {
	return AuthConfig{Mode: authn.ModeOff}
}

func bearer(tenant, role string) string {
	return "Bearer " + tenant + "|" + role
}
