// Package jwt verifies RS256 JWTs against a cached JWKS and validates issuer,
// audience, and expiry. It is the service-side replacement for trusting the
// APISIX-injected X-Userinfo header.
package jwt

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
)

// Config configures a Verifier against a single IdP (Casdoor).
type Config struct {
	// Issuer is the exact `iss` claim value, e.g. "http://host.docker.internal:8000".
	Issuer string
	// Audience is the required `aud` value; empty skips the audience check.
	// Mutually exclusive with AllowedAudiences.
	Audience string
	// AllowedAudiences, when non-empty, requires the token's aud claim to
	// contain at least one of these values. Mutually exclusive with Audience.
	AllowedAudiences []string
	// JWKSURL is the IdP's jwks_uri.
	JWKSURL string
	// JWKSRefresh is the key-set cache TTL. Defaults to 15m.
	JWKSRefresh time.Duration
	// ClockSkew tolerates clock drift when validating exp/nbf. Defaults to 30s.
	ClockSkew time.Duration
	// Kind labels authn_jwt_verify_total: "user" or "service". Defaults to
	// "unknown" when unset.
	Kind string
	// HTTPClient overrides the default client used to fetch the JWKS.
	HTTPClient *http.Client
}

// Verifier cryptographically verifies RS256 JWTs against a cached JWKS and
// validates issuer, audience, and expiry. It never trusts caller-supplied
// identity headers.
type Verifier struct {
	cfg    Config
	client *http.Client

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time

	metrics *authn.Metrics
}

// NewVerifier builds a Verifier from cfg. m may be nil to disable metrics.
func NewVerifier(cfg Config, m *authn.Metrics) (*Verifier, error) {
	if cfg.Issuer == "" {
		return nil, fmt.Errorf("jwt: Issuer is required")
	}
	if cfg.JWKSURL == "" {
		return nil, fmt.Errorf("jwt: JWKSURL is required")
	}
	if cfg.Audience != "" && len(cfg.AllowedAudiences) > 0 {
		return nil, fmt.Errorf("jwt: Audience and AllowedAudiences are mutually exclusive")
	}
	cfg.AllowedAudiences = append([]string(nil), cfg.AllowedAudiences...)
	if cfg.JWKSRefresh <= 0 {
		cfg.JWKSRefresh = 15 * time.Minute
	}
	if cfg.ClockSkew <= 0 {
		cfg.ClockSkew = 30 * time.Second
	}
	if cfg.Kind == "" {
		cfg.Kind = authn.VerifyKindUnknown
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Verifier{cfg: cfg, client: client, metrics: m}, nil
}

// Verify parses and cryptographically verifies rawToken, validates iss/exp/aud,
// and returns the decoded claims on success. The returned claims are verified
// and safe to map into identity.Principal.
func (v *Verifier) Verify(ctx context.Context, rawToken string) (jwt.MapClaims, error) {
	if strings.TrimSpace(rawToken) == "" {
		v.observe(authn.VerifyMissing)
		return nil, fmt.Errorf("jwt: empty token")
	}

	keys, err := v.keySet(ctx)
	if err != nil {
		v.observe(authn.VerifyKeysUnavailable)
		return nil, err
	}

	parsed, err := jwt.Parse(rawToken, v.keyFunc(keys),
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(v.cfg.Issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(v.cfg.ClockSkew),
	)
	if err != nil {
		v.observe(resultForError(err))
		return nil, fmt.Errorf("jwt: verify: %w", err)
	}

	if len(v.cfg.AllowedAudiences) > 0 {
		if err := validateAnyAudience(parsed, v.cfg.AllowedAudiences); err != nil {
			v.observe(authn.VerifyInvalidClaims)
			return nil, err
		}
	} else if v.cfg.Audience != "" {
		if err := validateAudience(parsed, v.cfg.Audience); err != nil {
			v.observe(authn.VerifyInvalidClaims)
			return nil, err
		}
	}

	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok || claims == nil {
		v.observe(authn.VerifyMalformed)
		return nil, fmt.Errorf("jwt: unexpected claims type")
	}

	v.observe(authn.VerifyOK)
	return claims, nil
}

func (v *Verifier) observe(result string) {
	if v.metrics != nil {
		v.metrics.ObserveJWTVerify(v.cfg.Kind, result)
	}
}

// keySet returns the cached key set, refreshing it when the TTL has elapsed.
// A transient refresh failure keeps serving the stale set (keys rarely rotate).
func (v *Verifier) keySet(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	v.mu.Lock()
	if v.keys != nil && time.Since(v.fetchedAt) < v.cfg.JWKSRefresh {
		keys := v.keys
		v.mu.Unlock()
		return keys, nil
	}
	v.mu.Unlock()

	keys, err := v.fetchKeys(ctx)
	if err != nil {
		v.mu.Lock()
		stale := v.keys
		v.mu.Unlock()
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}

	v.mu.Lock()
	v.keys = keys
	v.fetchedAt = time.Now()
	v.mu.Unlock()
	return keys, nil
}

func (v *Verifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jwt: fetch jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwt: fetch jwks: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("jwt: read jwks: %w", err)
	}
	return parseJWKS(body)
}

func (v *Verifier) keyFunc(keys map[string]*rsa.PublicKey) jwt.Keyfunc {
	return func(token *jwt.Token) (interface{}, error) {
		if token.Method != jwt.SigningMethodRS256 {
			return nil, fmt.Errorf("jwt: unexpected signing method %v", token.Header["alg"])
		}
		kid, _ := token.Header["kid"].(string)
		key, ok := keys[kid]
		if !ok {
			return nil, fmt.Errorf("jwt: no key for kid %q", kid)
		}
		return key, nil
	}
}

func validateAudience(parsed *jwt.Token, want string) error {
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return fmt.Errorf("jwt: unexpected claims type")
	}
	values, ok := audienceValues(claims)
	if !ok {
		return fmt.Errorf("jwt: token missing or invalid aud claim")
	}
	for _, value := range values {
		if value == want {
			return nil
		}
	}
	return fmt.Errorf("jwt: token audience %v does not include %q", values, want)
}

func validateAnyAudience(parsed *jwt.Token, allowed []string) error {
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return fmt.Errorf("jwt: unexpected claims type")
	}
	values, ok := audienceValues(claims)
	if !ok {
		return fmt.Errorf("jwt: token missing or invalid aud claim")
	}
	for _, value := range values {
		for _, want := range allowed {
			if value == want {
				return nil
			}
		}
	}
	return fmt.Errorf("jwt: token audience %v does not include any of %v", values, allowed)
}

func audienceValues(claims jwt.MapClaims) ([]string, bool) {
	aud, ok := claims["aud"]
	if !ok {
		return nil, false
	}
	switch values := aud.(type) {
	case string:
		return []string{values}, true
	case []string:
		return values, true
	case []interface{}:
		out := make([]string, 0, len(values))
		for _, item := range values {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func resultForError(err error) string {
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return authn.VerifyExpired
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return authn.VerifyInvalidSignature
	case errors.Is(err, jwt.ErrTokenInvalidIssuer), errors.Is(err, jwt.ErrTokenInvalidAudience):
		return authn.VerifyInvalidClaims
	default:
		return authn.VerifyMalformed
	}
}
