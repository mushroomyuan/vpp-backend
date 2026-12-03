package authn

import "time"

// Mode controls service-side authentication enforcement.
// off = legacy trust-proxy-headers behavior; observe = verify but never reject;
// enforce = reject on verification or allowlist failure.
type Mode string

const (
	ModeOff     Mode = "off"
	ModeObserve Mode = "observe"
	ModeEnforce Mode = "enforce"
)

// InternalScope is the scope required on east-west service tokens. Casdoor
// cannot customize `aud` (it is always the client_id), so `scope=internal` is
// the discriminator between user and service tokens.
const InternalScope = "internal"

// IsZero reports whether m is unset or off.
func (m Mode) IsZero() bool {
	return m == "" || m == ModeOff
}

// Options is the shared YAML shape of the per-service `auth` section for
// service-side JWT verification and east-west service tokens.
type Options struct {
	// Mode is off/observe/enforce.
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
	Scope         string `mapstructure:"scope"`
	RefreshMargin string `mapstructure:"refresh-margin"`
}

// RPCAllow is one inbound gRPC allowlist entry.
type RPCAllow struct {
	Method  string   `mapstructure:"method"`
	Callers []string `mapstructure:"callers"`
	// Enforce escalates this method to reject-on-failure regardless of the
	// global auth.mode. Used to harden one safe pair (gateway→ListPoints)
	// while the rest stays in observe.
	Enforce bool `mapstructure:"enforce"`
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
	Enforce bool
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
	Scope          string
	RefreshMargin  time.Duration

	// Rules maps an inbound gRPC full method to its allowlist.
	Rules map[string]ServiceRule

	// ExternalEnabled reports whether inbound API-key verification is configured.
	ExternalEnabled bool
	// ExternalKeys maps an API key value to its external client name.
	ExternalKeys map[string]string
}

// Enabled reports whether service-side verification is on (mode != off).
func (r Resolved) Enabled() bool {
	return !r.Mode.IsZero()
}

// Resolve applies defaults and parses duration strings.
func Resolve(o Options) Resolved {
	return Resolved{
		Mode:            o.Mode,
		JWTEnabled:      o.JWT.Issuer != "" && o.JWT.JWKSURL != "",
		Issuer:          o.JWT.Issuer,
		Audience:        o.JWT.Audience,
		JWKSURL:         o.JWT.JWKSURL,
		JWKSRefresh:     durationOr(o.JWT.JWKSRefresh, 15*time.Minute),
		ClockSkew:       durationOr(o.JWT.ClockSkew, 30*time.Second),
		ServiceEnabled:  o.Service.ClientID != "" && o.Service.TokenURL != "",
		TokenURL:        o.Service.TokenURL,
		ClientID:        o.Service.ClientID,
		ClientSecret:    o.Service.ClientSecret,
		Scope:           defaultStr(o.Service.Scope, InternalScope),
		RefreshMargin:   durationOr(o.Service.RefreshMargin, 30*time.Second),
		Rules:           rulesMap(o.RPCAllowlist),
		ExternalEnabled: len(o.External.Keys) > 0,
		ExternalKeys:    externalKeysMap(o.External.Keys),
	}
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
		m[e.Method] = ServiceRule{Callers: e.Callers, Enforce: e.Enforce}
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

func defaultStr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
