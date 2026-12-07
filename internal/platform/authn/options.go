package authn

import (
	"sort"
	"strings"
	"time"
)

// Mode controls service-side authentication and authorization enforcement.
// enforce verifies credentials and rejects failures; off bypasses both
// authentication and authorization and is only valid in local/test
// environments (see ValidateMode).
type Mode string

const (
	ModeOff     Mode = "off"
	ModeEnforce Mode = "enforce"
)

// Options is the shared YAML shape of the per-service `auth` section.
//
// The tree is organized by ownership, not by dependency: IDP owns the shared
// signing trust root, User owns the northbound acceptance constraint, and
// Service owns the east-west credentials and inbound allowlist. All three
// depend on IDP, but that dependency is documented and validated rather than
// nested.
type Options struct {
	// Mode is enforce|off. It is required; off is only valid in dev/test.
	Mode Mode `mapstructure:"mode"`

	// IDP is the shared identity-provider trust root. Both northbound user
	// tokens and east-west service tokens are signed by the same IdP and are
	// verified against this issuer and JWKS; only their audiences differ.
	IDP IDPConfig `mapstructure:"idp"`

	// User constrains northbound user tokens.
	User UserConfig `mapstructure:"user"`

	// Service is the east-west service surface. An empty ClientID disables
	// outbound token injection; an empty Allowlist disables inbound checks.
	Service ServiceConfig `mapstructure:"service"`

	// External configures inbound API-key verification for external systems.
	External ExternalConfig `mapstructure:"external"`
}

// IDPConfig is the shared IdP trust root. One Casdoor instance signs both user
// tokens (authorization_code / password) and service tokens
// (client_credentials); keeping one issuer/JWKS pair avoids two trust roots
// drifting apart. Audiences are acceptance policy and live on the surfaces:
// User.Audience for northbound, Service.Allowlist for east-west.
type IDPConfig struct {
	Issuer      string `mapstructure:"issuer"`
	JWKSURL     string `mapstructure:"jwks-url"`
	JWKSRefresh string `mapstructure:"jwks-refresh"`
	ClockSkew   string `mapstructure:"clock-skew"`
}

// UserConfig constrains northbound user tokens.
type UserConfig struct {
	Audience string `mapstructure:"audience"`
}

// ServiceConfig is the east-west service surface: the outbound
// client_credentials source and the inbound gRPC caller allowlist. Either half
// is optional; outbound is enabled by ClientID+TokenURL, inbound by Allowlist.
type ServiceConfig struct {
	TokenURL      string `mapstructure:"token-url"`
	ClientID      string `mapstructure:"client-id"`
	ClientSecret  string `mapstructure:"client-secret"`
	RefreshMargin string `mapstructure:"refresh-margin"`

	// Allowlist maps inbound gRPC methods to allowed caller azp names.
	Allowlist []RPCAllow `mapstructure:"allowlist"`
}

// RPCAllow is one inbound gRPC allowlist entry from service.allowlist. In
// enforce mode every listed method rejects callers outside its allowlist;
// methods absent from the list are denied (fail-closed).
type RPCAllow struct {
	Method  string   `mapstructure:"method"`
	Callers []string `mapstructure:"callers"`
}

// ExternalKey is one inbound API-key entry for a northbound external system.
type ExternalKey struct {
	Name string `mapstructure:"name"`
	Key  string `mapstructure:"key"`
}

// ExternalConfig configures inbound API-key verification for external systems.
type ExternalConfig struct {
	Keys []ExternalKey `mapstructure:"keys"`
}

// ServiceRule is the resolved allowlist entry for one inbound gRPC method.
type ServiceRule struct {
	Callers []string
}

// Resolved is the application-level authn config after defaults.
type Resolved struct {
	Mode Mode

	// IDPEnabled reports whether the shared IdP trust root is configured.
	// It gates both verifiers; in enforce mode ValidateResolved requires it.
	IDPEnabled  bool
	Issuer      string
	JWKSURL     string
	JWKSRefresh time.Duration
	ClockSkew   time.Duration

	// UserAudience is the `aud` accepted on the northbound user surface.
	UserAudience string

	ServiceEnabled bool
	TokenURL       string
	ClientID       string
	ClientSecret   string
	RefreshMargin  time.Duration

	// Rules maps an inbound gRPC full method to its allowlist
	// (service.allowlist).
	Rules map[string]ServiceRule

	// ServiceAudiences is the union of all inbound gRPC caller client IDs
	// (service.allowlist[].callers). It is the aud set accepted on the gRPC
	// service surface.
	ServiceAudiences []string

	// ExternalEnabled reports whether inbound API-key verification is configured.
	ExternalEnabled bool
	// ExternalKeys maps an API key value to its external client name.
	ExternalKeys map[string]string
}

// Enabled reports whether authentication and authorization are enforced.
func (r Resolved) Enabled() bool {
	return r.Mode == ModeEnforce
}

// Resolve applies defaults and parses duration strings.
func Resolve(o Options) Resolved {
	rules := rulesMap(o.Service.Allowlist)
	return Resolved{
		Mode:             o.Mode,
		IDPEnabled:       o.IDP.Issuer != "" && o.IDP.JWKSURL != "",
		Issuer:           o.IDP.Issuer,
		JWKSURL:          o.IDP.JWKSURL,
		JWKSRefresh:      durationOr(o.IDP.JWKSRefresh, 15*time.Minute),
		ClockSkew:        durationOr(o.IDP.ClockSkew, 30*time.Second),
		UserAudience:     o.User.Audience,
		ServiceEnabled:   o.Service.ClientID != "" && o.Service.TokenURL != "",
		TokenURL:         o.Service.TokenURL,
		ClientID:         o.Service.ClientID,
		ClientSecret:     o.Service.ClientSecret,
		RefreshMargin:    durationOr(o.Service.RefreshMargin, 30*time.Second),
		Rules:            rules,
		ServiceAudiences: serviceAudiences(rules),
		ExternalEnabled:  len(o.External.Keys) > 0,
		ExternalKeys:     externalKeysMap(o.External.Keys),
	}
}

// serviceAudiences returns the sorted, de-duplicated union of every caller
// listed in the inbound gRPC allowlist. Casdoor issues service tokens with
// aud = the caller's client_id, so this is the aud set the gRPC verifier
// accepts.
func serviceAudiences(rules map[string]ServiceRule) []string {
	if len(rules) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, rule := range rules {
		for _, caller := range rule.Callers {
			caller = strings.TrimSpace(caller)
			if caller == "" {
				continue
			}
			if _, ok := seen[caller]; ok {
				continue
			}
			seen[caller] = struct{}{}
			out = append(out, caller)
		}
	}
	sort.Strings(out)
	return out
}

func rulesMap(list []RPCAllow) map[string]ServiceRule {
	if len(list) == 0 {
		return nil
	}
	m := make(map[string]ServiceRule, len(list))
	for _, e := range list {
		if e.Method == "" {
			continue
		}
		m[e.Method] = ServiceRule{Callers: e.Callers}
	}
	return m
}

func externalKeysMap(keys []ExternalKey) map[string]string {
	if len(keys) == 0 {
		return nil
	}
	m := make(map[string]string, len(keys))
	for _, k := range keys {
		if k.Key == "" || k.Name == "" {
			continue
		}
		m[k.Key] = k.Name
	}
	return m
}

func durationOr(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return def
	}
	return d
}
