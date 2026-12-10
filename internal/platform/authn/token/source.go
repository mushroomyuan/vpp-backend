// Package token provides the outbound service-token source: a client_credentials
// grant against Casdoor, cached with lazy refresh and singleflight dedup. It is
// transport-agnostic: the gRPC client interceptor that injects the token lives
// in platform/middleware/grpcauth.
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
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/singleflight"
)

// tokenFetchTimeout bounds a shared refresh even after every caller that
// triggered it has gone away. It is intentionally independent of any single
// caller's deadline; the default HTTP client uses the same 10s timeout.
const tokenFetchTimeout = 10 * time.Second

// Config configures a client_credentials service-token source.
type Config struct {
	// TokenURL is the OAuth2 token endpoint (POST form-encoded).
	TokenURL string
	// ClientID / ClientSecret are the service's Casdoor client credentials.
	// Casdoor signs aud/azp from ClientID; this source does not request a scope.
	ClientID     string
	ClientSecret string
	// RefreshMargin is how far before expiry a token is proactively refreshed.
	// Defaults to 30s. If it covers the whole token lifetime it is clamped to
	// half the lifetime at fetch time, so the cache cannot become permanently
	// invalid.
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

	// now is a test seam; production always uses time.Now.
	now func() time.Time
}

type cachedToken struct {
	raw string
	exp time.Time
	// refreshAt is when the cached token should be refreshed proactively.
	// It is exp - effective margin, where margin is clamped at fetch time.
	refreshAt time.Time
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
	return &Source{cfg: cfg, client: client, metrics: m, now: time.Now}, nil
}

// Token returns a cached token when it is still well within its lifetime, and
// otherwise fetches (singleflight-deduplicated) a fresh one. On refresh failure
// it keeps serving an unexpired stale token, and only errors once the token is
// hard-expired.
func (s *Source) Token(ctx context.Context) (string, error) {
	if tok, ok := s.validCached(); ok {
		return tok, nil
	}

	ch := s.group.DoChan("token", func() (interface{}, error) {
		// Detach the shared refresh from the first caller's cancellation:
		// otherwise one canceled request fails every waiter. Preserve context
		// values (tracing) but replace the caller's deadline with our own.
		fetchCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			tokenFetchTimeout,
		)
		defer cancel()
		return s.fetch(fetchCtx)
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			// Keep serving the stale token until hard expiry.
			s.mu.Lock()
			stale := s.cached
			s.mu.Unlock()
			if stale.raw != "" && s.now().Before(stale.exp) {
				s.observe(authn.TokenFetchStale)
				return stale.raw, nil
			}
			return "", res.Err
		}
		token, ok := res.Val.(string)
		if !ok {
			return "", fmt.Errorf("token: unexpected fetch result type %T", res.Val)
		}
		return token, nil
	case <-ctx.Done():
		// The caller gave up, but the shared fetch keeps running so other
		// waiters and future callers can still use its result.
		return "", ctx.Err()
	}
}

func (s *Source) validCached() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached.raw == "" {
		return "", false
	}
	if s.now().Before(s.cached.refreshAt) {
		return s.cached.raw, true
	}
	return "", false
}

func (s *Source) fetch(ctx context.Context) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", s.cfg.ClientID)
	form.Set("client_secret", s.cfg.ClientSecret)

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

	now := s.now()
	exp, err := expiryOf(grant.AccessToken)
	if err != nil {
		if grant.ExpiresIn > 0 {
			exp = now.Add(time.Duration(grant.ExpiresIn) * time.Second)
		} else {
			s.observe(authn.TokenFetchFail)
			return "", fmt.Errorf("token: cannot determine expiry: %w", err)
		}
	}

	lifetime := exp.Sub(now)
	margin := s.cfg.RefreshMargin
	switch {
	case lifetime <= 0:
		// The endpoint returned an already-expired token. Keep returning it
		// (downstream verification decides), but cache it as immediately stale
		// instead of deriving a negative refresh margin.
		logrus.WithFields(logrus.Fields{
			"token_exp": exp,
			"now":       now,
		}).Warn("service token endpoint returned an already-expired token")
		margin = 0
	case margin >= lifetime:
		// A margin covering the whole lifetime would make the cache
		// permanently invalid and fetch on every call. Use half the lifetime
		// so there is still a cache window, and surface the misconfiguration.
		effective := lifetime / 2
		logrus.WithFields(logrus.Fields{
			"refresh_margin":   margin,
			"token_lifetime":   lifetime,
			"effective_margin": effective,
		}).Warn("service token refresh margin >= token lifetime; clamping")
		margin = effective
	}

	s.mu.Lock()
	s.cached = cachedToken{
		raw:       grant.AccessToken,
		exp:       exp,
		refreshAt: exp.Add(-margin),
	}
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
