// Package token provides the outbound service-token source: a client_credentials
// grant against Casdoor, cached with lazy refresh and singleflight dedup, plus
// a gRPC client interceptor that injects the token.
package token

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"golang.org/x/sync/singleflight"
)

// Config configures a client_credentials service-token source.
type Config struct {
	// TokenURL is the OAuth2 token endpoint (POST form-encoded).
	TokenURL string
	// ClientID / ClientSecret are the service's Casdoor client credentials.
	ClientID     string
	ClientSecret string
	// Scope is requested on every grant; east-west tokens use "internal".
	Scope string
	// RefreshMargin is how far before expiry a token is proactively refreshed.
	// Defaults to 30s.
	RefreshMargin time.Duration
	// HTTPClient overrides the default client.
	HTTPClient *http.Client
}

// Provider is the outbound identity seam: it returns a valid bearer token for
// the calling service. Swap the implementation (e.g. an mTLS credential source)
// without changing downstream allowlists.
type Provider interface {
	Token(ctx context.Context) (string, error)
}

// Source fetches and caches client_credentials tokens with lazy refresh and
// singleflight dedup. client_credentials has no refresh token, so refresh is
// simply re-calling the token endpoint.
type Source struct {
	cfg    Config
	client *http.Client

	mu     sync.Mutex
	cached cachedToken

	group   singleflight.Group
	metrics *authn.Metrics
}

type cachedToken struct {
	raw string
	exp time.Time
}

// NewSource builds a Source from cfg. m may be nil to disable metrics.
func NewSource(cfg Config, m *authn.Metrics) (*Source, error) {
	if cfg.TokenURL == "" {
		return nil, fmt.Errorf("token: TokenURL is required")
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, fmt.Errorf("token: ClientID and ClientSecret are required")
	}
	if cfg.RefreshMargin <= 0 {
		cfg.RefreshMargin = 30 * time.Second
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Source{cfg: cfg, client: client, metrics: m}, nil
}

// Token returns a cached token when it is still well within its lifetime, and
// otherwise fetches (singleflight-deduplicated) a fresh one. On refresh failure
// it keeps serving an unexpired stale token, and only errors once the token is
// hard-expired.
func (s *Source) Token(ctx context.Context) (string, error) {
	if tok, ok := s.validCached(); ok {
		return tok, nil
	}

	v, err, _ := s.group.Do("token", func() (interface{}, error) {
		return s.fetch(ctx)
	})
	if err != nil {
		// Keep serving the stale token until hard expiry.
		s.mu.Lock()
		stale := s.cached
		s.mu.Unlock()
		if stale.raw != "" && time.Now().Before(stale.exp) {
			s.observe(authn.TokenFetchStale)
			return stale.raw, nil
		}
		return "", err
	}
	return v.(string), nil
}

func (s *Source) validCached() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached.raw == "" {
		return "", false
	}
	if time.Now().Add(s.cfg.RefreshMargin).Before(s.cached.exp) {
		return s.cached.raw, true
	}
	return "", false
}

func (s *Source) fetch(ctx context.Context) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", s.cfg.ClientID)
	form.Set("client_secret", s.cfg.ClientSecret)
	if s.cfg.Scope != "" {
		form.Set("scope", s.cfg.Scope)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		s.observe(authn.TokenFetchFail)
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.client.Do(req)
	if err != nil {
		s.observe(authn.TokenFetchFail)
		return "", fmt.Errorf("token: request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		s.observe(authn.TokenFetchFail)
		return "", fmt.Errorf("token: read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.observe(authn.TokenFetchFail)
		return "", fmt.Errorf("token: token endpoint status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var grant struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &grant); err != nil {
		s.observe(authn.TokenFetchFail)
		return "", fmt.Errorf("token: decode response: %w", err)
	}
	if grant.AccessToken == "" {
		s.observe(authn.TokenFetchFail)
		return "", fmt.Errorf("token: response missing access_token")
	}

	exp, err := expiryOf(grant.AccessToken)
	if err != nil {
		if grant.ExpiresIn > 0 {
			exp = time.Now().Add(time.Duration(grant.ExpiresIn) * time.Second)
		} else {
			s.observe(authn.TokenFetchFail)
			return "", fmt.Errorf("token: cannot determine expiry: %w", err)
		}
	}

	s.mu.Lock()
	s.cached = cachedToken{raw: grant.AccessToken, exp: exp}
	s.mu.Unlock()
	s.observe(authn.TokenFetchOK)
	return grant.AccessToken, nil
}

// expiryOf decodes the JWT payload's exp claim without verifying the signature.
// The caller only uses it to schedule refreshes; security lives in verification.
func expiryOf(raw string) (time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) < 2 {
		return time.Time{}, fmt.Errorf("not a JWT")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, err
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return time.Time{}, err
	}
	if claims.Exp <= 0 {
		return time.Time{}, fmt.Errorf("missing exp")
	}
	return time.Unix(claims.Exp, 0), nil
}

func (s *Source) observe(result string) {
	if s.metrics != nil {
		s.metrics.ObserveTokenFetch(result)
	}
}
