package jwt

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testIssuer   = "http://issuer.test"
	testAudience = "vpp-api"
)

type testEnv struct {
	key *rsa.PrivateKey
	srv *httptest.Server
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"kid": "k1", "kty": "RSA", "alg": "RS256", "use": "sig", "n": n, "e": e},
			},
		})
	}))
	t.Cleanup(srv.Close)
	return &testEnv{key: key, srv: srv}
}

func (e *testEnv) verifier(t *testing.T, audience string) *Verifier {
	t.Helper()
	v, err := NewVerifier(Config{
		Issuer:      testIssuer,
		Audience:    audience,
		JWKSURL:     e.srv.URL,
		JWKSRefresh: time.Hour,
		ClockSkew:   30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return v
}

func (e *testEnv) serviceVerifier(t *testing.T, allowed ...string) *Verifier {
	t.Helper()
	v, err := NewVerifier(Config{
		Issuer:           testIssuer,
		AllowedAudiences: allowed,
		JWKSURL:          e.srv.URL,
		JWKSRefresh:      time.Hour,
		ClockSkew:        30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return v
}

func signWithKey(t *testing.T, key *rsa.PrivateKey, claims jwt.MapClaims, kid string) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	s, err := token.SignedString(key)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return s
}

func (e *testEnv) sign(t *testing.T, claims jwt.MapClaims) string {
	return signWithKey(t, e.key, claims, "k1")
}

func userClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss":   testIssuer,
		"aud":   []string{testAudience},
		"sub":   "a7779b0e-84b2-44aa-81fa-d2de494dee6f",
		"id":    "a7779b0e-84b2-44aa-81fa-d2de494dee6f",
		"owner": "default",
		"name":  "admin",
		"roles": []any{map[string]any{"name": "admin"}},
		"exp":   time.Now().Add(time.Hour).Unix(),
		"iat":   time.Now().Add(-time.Minute).Unix(),
		"azp":   "vpp-resource-dev-client",
	}
}

func TestVerifyValid(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	claims, err := v.Verify(context.Background(), env.sign(t, userClaims()))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got := claims["name"]; got != "admin" {
		t.Fatalf("name=%v", got)
	}
}

func TestVerifyAllowedAudiences(t *testing.T) {
	env := newTestEnv(t)
	tests := []struct {
		name    string
		aud     any
		scope   string
		allowed []string
		wantErr bool
	}{
		{name: "array match", aud: []string{"vpp-decision-svc"}, allowed: []string{"vpp-gateway-svc", "vpp-decision-svc"}},
		{name: "string match", aud: "vpp-decision-svc", allowed: []string{"vpp-decision-svc"}},
		{name: "no match", aud: []string{"vpp-resource-dev-client"}, allowed: []string{"vpp-decision-svc"}, wantErr: true},
		{name: "user aud with internal scope", aud: []string{"vpp-resource-dev-client"}, scope: "internal", allowed: []string{"vpp-decision-svc"}, wantErr: true},
		{name: "missing", aud: nil, allowed: []string{"vpp-decision-svc"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := userClaims()
			if tt.aud == nil {
				delete(c, "aud")
			} else {
				c["aud"] = tt.aud
			}
			if tt.scope != "" {
				c["scope"] = tt.scope
			}
			_, err := env.serviceVerifier(t, tt.allowed...).Verify(context.Background(), env.sign(t, c))
			if tt.wantErr && err == nil {
				t.Fatal("expected audience error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Verify: %v", err)
			}
		})
	}
}

func TestNewVerifierRejectsBothAudienceModes(t *testing.T) {
	env := newTestEnv(t)
	_, err := NewVerifier(Config{
		Issuer:           testIssuer,
		Audience:         testAudience,
		AllowedAudiences: []string{"vpp-decision-svc"},
		JWKSURL:          env.srv.URL,
	}, nil)
	if err == nil {
		t.Fatal("expected mutually exclusive audience error")
	}
}

func TestVerifyWrongAudience(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	c := userClaims()
	c["aud"] = []string{"other-client"}
	if _, err := v.Verify(context.Background(), env.sign(t, c)); err == nil {
		t.Fatal("expected audience error")
	}
}

func TestVerifyExpired(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	c := userClaims()
	c["exp"] = time.Now().Add(-time.Minute).Unix()
	c["iat"] = time.Now().Add(-2 * time.Minute).Unix()
	if _, err := v.Verify(context.Background(), env.sign(t, c)); err == nil {
		t.Fatal("expected expiry error")
	}
}

func TestVerifyWrongIssuer(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	c := userClaims()
	c["iss"] = "http://evil.test"
	if _, err := v.Verify(context.Background(), env.sign(t, c)); err == nil {
		t.Fatal("expected issuer error")
	}
}

func TestVerifyBadSignature(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate other key: %v", err)
	}
	if _, err := v.Verify(context.Background(), signWithKey(t, otherKey, userClaims(), "k1")); err == nil {
		t.Fatal("expected signature error")
	}
}

func TestVerifyUnknownKid(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	if _, err := v.Verify(context.Background(), signWithKey(t, env.key, userClaims(), "unknown")); err == nil {
		t.Fatal("expected unknown kid error")
	}
}

func TestVerifyEmptyToken(t *testing.T) {
	env := newTestEnv(t)
	v := env.verifier(t, testAudience)

	if _, err := v.Verify(context.Background(), ""); err == nil {
		t.Fatal("expected empty token error")
	}
}
