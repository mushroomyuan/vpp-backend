package authn

import (
	"fmt"
	"strings"
	"time"
)

// ValidateMode checks the mode enum and the environment gate for off.
// off is only allowed in local/test environments; empty and unknown values
// are rejected so misconfiguration cannot silently fail open.
func ValidateMode(m Mode, env string) error {
	switch m {
	case ModeEnforce:
		return nil
	case ModeOff:
		if !isInsecureEnv(env) {
			return fmt.Errorf("auth.mode=off is only allowed when APP_ENV is dev|local|test|ci (got %q)", env)
		}
		return nil
	case "":
		return fmt.Errorf("auth.mode is required (enforce|off)")
	default:
		return fmt.Errorf("auth.mode must be enforce|off, got %q", m)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// IsInsecureEnv reports whether env is one of the local/test environments where
// security- or availability-degrading settings are permitted.
func IsInsecureEnv(env string) bool { return isInsecureEnv(env) }

func isInsecureEnv(env string) bool {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "dev", "local", "test", "ci":
		return true
	default:
		return false
	}
}

// ValidateResolved fails fast for enforce mode before listeners start: the
// shared IdP trust root needs issuer and JWKS URL, and the user surface needs
// an audience distinct from the gRPC service callers.
func ValidateResolved(r Resolved) error {
	switch r.Mode {
	case ModeOff:
		return nil
	case ModeEnforce:
		if !r.IDPEnabled {
			return fmt.Errorf("auth.mode=enforce requires auth.idp.issuer and auth.idp.jwks-url")
		}
		if strings.TrimSpace(r.UserAudience) == "" {
			return fmt.Errorf("auth.mode=enforce requires auth.user.audience")
		}
		if containsString(r.ServiceAudiences, r.UserAudience) {
			return fmt.Errorf("auth.mode=enforce: auth.user.audience %q must not be a gRPC service caller (auth.service.allowlist[].callers)", r.UserAudience)
		}
		return nil
	default:
		return fmt.Errorf("auth.mode must be enforce|off, got %q", r.Mode)
	}
}

// ValidateOutboundForEnforce fails fast when a service that dials its peers
// enforces authentication but has no outbound credentials: without
// service.client-id/token-url no token can be obtained, the outbound
// interceptor is never installed, and every east-west call leaves anonymously
// only to die at the callee as Unauthenticated — with the cause several hops
// away from the misconfiguration. Call it from the assembly of every service
// that creates outbound gRPC clients; pure callees must not call it, they never
// present an outbound identity.
func ValidateOutboundForEnforce(m Mode, serviceEnabled bool) error {
	if m == ModeEnforce && !serviceEnabled {
		return fmt.Errorf("auth.mode=enforce requires auth.service.token-url and auth.service.client-id for outbound east-west calls")
	}
	return nil
}

// ValidateExternalForEnforce ensures the gateway's external ingest route is
// not mounted anonymously when authentication is enforced.
func ValidateExternalForEnforce(m Mode, enabled bool) error {
	if m == ModeEnforce && !enabled {
		return fmt.Errorf("auth.mode=enforce requires auth.external.keys for gateway telemetry:ingest")
	}
	return nil
}

// ValidateDurations rejects malformed or non-positive auth tuning values.
// An empty string means "use the code default" (applied by Resolve); anything
// else must parse and be greater than zero, so a typo fails startup instead of
// silently reverting to the default.
func (c IDPConfig) ValidateDurations() error {
	if err := validateDuration("auth.idp.jwks-refresh", c.JWKSRefresh); err != nil {
		return err
	}
	return validateDuration("auth.idp.clock-skew", c.ClockSkew)
}

// ValidateDurations rejects a malformed or non-positive refresh margin.
func (c ServiceConfig) ValidateDurations() error {
	return validateDuration("auth.service.refresh-margin", c.RefreshMargin)
}

func validateDuration(name, value string) error {
	if value == "" {
		return nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("%s: invalid duration %q: %w", name, value, err)
	}
	if d <= 0 {
		return fmt.Errorf("%s must be positive, got %q", name, value)
	}
	return nil
}
