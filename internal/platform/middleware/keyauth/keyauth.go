// Package keyauth provides the gin middleware that verifies northbound
// external-system API keys. It is the third credential type alongside the
// user-JWT (ginauth) and service-token (grpcauth) PEPs: each trust domain
// authenticates with exactly one credential type.
package keyauth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/identity"
)

// ErrInvalidKey reports that the presented key is not in the registry.
var ErrInvalidKey = errors.New("keyauth: invalid API key")

// Resolver validates a presented API key and returns the external client name.
// Production should use a registry with hashed keys, rotation, and revocation;
// the pilot uses StaticKeys.
type Resolver func(ctx context.Context, key string) (string, error)

// Config configures Middleware.
type Config struct {
	// Mode is enforce or off. off (or the zero value) disables verification.
	Mode authn.Mode
	// Resolver validates the key. It must be non-nil in enforce mode.
	Resolver Resolver
	// KeyHeader is the header carrying the key. Defaults to X-API-KEY.
	KeyHeader string
	// Metrics records verification outcomes; may be nil.
	Metrics *authn.Metrics
}

// Middleware verifies the external-system API key. off bypasses verification;
// enforce rejects missing or invalid keys with 401.
func Middleware(cfg Config) gin.HandlerFunc {
	if cfg.KeyHeader == "" {
		cfg.KeyHeader = "X-API-KEY"
	}
	return func(c *gin.Context) {
		switch cfg.Mode {
		case authn.ModeOff:
			c.Next()
			return
		case authn.ModeEnforce:
			// continue below
		default:
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "invalid auth mode"})
			return
		}
		if cfg.Resolver == nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "api key resolver not configured"})
			return
		}
		if c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}

		key := strings.TrimSpace(c.GetHeader(cfg.KeyHeader))
		if key == "" {
			cfg.record(authn.KeyVerifyMissing)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing API key"})
			return
		}

		name, err := cfg.Resolver(c.Request.Context(), key)
		if err != nil {
			logrus.WithError(err).Warn("API key verification failed")
		}
		if err != nil || name == "" {
			cfg.record(authn.KeyVerifyInvalid)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid API key"})
			return
		}

		cfg.record(authn.KeyVerifyOK)
		client := identity.ExternalClient{Name: name}
		c.Request = c.Request.WithContext(identity.NewExternalContext(c.Request.Context(), client))
		c.Next()
	}
}

func (c Config) record(result string) {
	if c.Metrics != nil {
		c.Metrics.ObserveKeyVerify(result)
	}
}

// StaticKeys returns a Resolver backed by an in-memory key→name table. It is
// the pilot implementation; production should hash the keys and store them in
// a registry with rotation and revocation.
func StaticKeys(keys map[string]string) Resolver {
	return func(_ context.Context, key string) (string, error) {
		name, ok := keys[key]
		if !ok {
			return "", ErrInvalidKey
		}
		return name, nil
	}
}
