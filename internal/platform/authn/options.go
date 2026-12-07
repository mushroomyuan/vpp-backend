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

// Options is the shared YAML shape of the per-service `auth` section for
// service-side JWT verification and east-west service tokens.
type Options struct {
	// Mode is enforce|off. It is required; off is only valid in dev/test.
	Mode Mode `mapstructure:"mode"`

	// JWT verifies northbound user tokens.
	JWT JWTConfig `mapstructure:"jwt"`

	// Service is the outbound client_credentials source. Empty
	// ClientID disables outbound token injection.
	Service ServiceConfig `mapstructure:"service"`

	// RPCAllowlist maps inbound gRPC methods to allowed caller azp names.
	RPCAllowlist []RPCAllow `mapstructure:"rpc-allowlist"`
	// External configures inbound API-key verification for external systems.
	External ExternalConfig `mapstructure:"external"`
}

// JWTConfig is the user-token verifier configuration.
type JWTConfig struct {
	Issuer      string `mapstructure:"issuer"`
	Audience    string `mapstructure:"audience"`
	JWKSURL     string `mapstructure:"jwks-url"`
	JWKSRefresh string `mapstructure:"jwks-refresh"`
	ClockSkew   string `mapstructure:"clock-skew"`
}

// ServiceConfig is the outbound service-token source configuration.
type ServiceConfig struct {
	TokenURL      string `mapstructure:"token-url"`
	ClientID      string `mapstructure:"client-id"`
	ClientSecret  string `mapstructure:"client-secret"`
	RefreshMargin string `mapstructure:"refresh-margin"`
}

// RPCAllow is one inbound gRPC allowlist entry. In enforce mode every listed
// method rejects callers outside its allowlist; methods absent from the list
// are denied (fail-closed).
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

	JWTEnabled  bool
	Issuer      string
	Audience    string
	JWKSURL     string
	JWKSRefresh time.Duration
	ClockSkew   time.Duration

	ServiceEnabled bool
	TokenURL       string
	ClientID       string
	ClientSecret   string
	RefreshMargin  time.Duration

	// Rules maps an inbound gRPC full method to its allowlist.
	Rules map[string]ServiceRule

	// ServiceAudiences is the union of all inbound gRPC caller client IDs
	// (rpc-allowlist[].callers). It is the aud set accepted on the gRPC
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
	rules := rulesMap(o.RPCAllowlist)
	return Resolved{
		Mode:             o.Mode,
		JWTEnabled:       o.JWT.Issuer != "" && o.JWT.JWKSURL != "",
		Issuer:           o.JWT.Issuer,
		Audience:         o.JWT.Audience,
		JWKSURL:          o.JWT.JWKSURL,
		JWKSRefresh:      durationOr(o.JWT.JWKSRefresh, 15*time.Minute),
		ClockSkew:        durationOr(o.JWT.ClockSkew, 30*time.Second),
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
