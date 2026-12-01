package authz

import "time"

// Default Casdoor admin-API coordinates shared by all services (dev defaults).
const (
	DefaultCasdoorURL      = "http://127.0.0.1:8000"
	DefaultCasdoorOrg      = "built-in"
	DefaultCasdoorApp      = "app-built-in"
	DefaultCasdoorUsername = "admin"
	DefaultCasdoorPassword = "123"
)

// Options is the shared YAML shape of the `authz` section in every service's
// config file. This is the public config contract: mapstructure keys must
// stay stable because config/*.yaml across all services rely on them.
type Options struct {
	// Disabled skips the Checker entirely (only valid with trust-proxy-headers: false).
	Disabled bool `mapstructure:"disabled"`

	CasdoorURL      string `mapstructure:"casdoor-url"`
	CasdoorOrg      string `mapstructure:"casdoor-organization"`
	CasdoorApp      string `mapstructure:"casdoor-application"`
	CasdoorUsername string `mapstructure:"casdoor-username"`
	CasdoorPassword string `mapstructure:"casdoor-password"`

	Owner        string `mapstructure:"owner"`
	ModelFilter  string `mapstructure:"model-filter"`
	SnapshotPath string `mapstructure:"snapshot-path"`

	SyncInterval         string `mapstructure:"sync-interval"`
	HealthyAfter         string `mapstructure:"healthy-after"`
	StaleAfter           string `mapstructure:"stale-after"`
	AllowReadWhenInvalid bool   `mapstructure:"allow-read-when-invalid"`
	// DenyWritesWhenStale is a pointer so "key omitted" (use the service
	// default) is distinguishable from an explicit false.
	DenyWritesWhenStale *bool `mapstructure:"deny-writes-when-stale"`

	// DisableRegisterCatalog skips the C9 catalog upsert at startup
	// (default: register when authz is enabled).
	DisableRegisterCatalog bool `mapstructure:"disable-register-catalog"`
}

// ResolveParams carries per-service differences into Resolve: whether the
// service runs behind APISIX, and its own default tuning (management-class
// services use 5m/30m tiers; control-class services such as dispatch use
// tighter tiers and deny writes when stale).
type ResolveParams struct {
	TrustProxyHeaders bool
	ServiceName       string

	DefaultHealthyAfter        time.Duration
	DefaultStaleAfter          time.Duration
	DefaultDenyWritesWhenStale bool
	DefaultSnapshotPath        string
}

// Resolved is the application-level authz configuration after defaults.
// The runtime Config is embedded so existing field paths keep working
// (e.g. cfg.Authz.Enabled, cfg.Authz.DenyWritesWhenStale).
type Resolved struct {
	// Enabled builds a local PermissionChecker (true when TrustProxyHeaders
	// is set and authz is not explicitly disabled).
	Enabled bool
	// Sync starts the Casdoor policy syncer (B1 pull whenever the PDP is on).
	Sync bool
	// RegisterCatalog upserts the service permission inventory to Casdoor (C9).
	RegisterCatalog bool

	// Client is the Casdoor admin-API access used by sync and catalog upsert.
	Client CasdoorClientConfig

	Config
}

// Resolve applies the shared defaults and per-service params to raw options.
func Resolve(o Options, p ResolveParams) Resolved {
	enabled := p.TrustProxyHeaders && !o.Disabled

	denyWrites := p.DefaultDenyWritesWhenStale
	if o.DenyWritesWhenStale != nil {
		denyWrites = *o.DenyWritesWhenStale
	}

	d := DefaultConfig()
	healthyDefault := p.DefaultHealthyAfter
	if healthyDefault <= 0 {
		healthyDefault = d.HealthyAfter
	}
	staleDefault := p.DefaultStaleAfter
	if staleDefault <= 0 {
		staleDefault = d.StaleAfter
	}

	return Resolved{
		Enabled:         enabled,
		Sync:            enabled,
		RegisterCatalog: enabled && !o.DisableRegisterCatalog,
		Client: CasdoorClientConfig{
			BaseURL:      defaultStr(o.CasdoorURL, DefaultCasdoorURL),
			Organization: defaultStr(o.CasdoorOrg, DefaultCasdoorOrg),
			Application:  defaultStr(o.CasdoorApp, DefaultCasdoorApp),
			Username:     defaultStr(o.CasdoorUsername, DefaultCasdoorUsername),
			Password:     defaultStr(o.CasdoorPassword, DefaultCasdoorPassword),
		},
		Config: Config{
			HealthyAfter:         durationOr(o.HealthyAfter, healthyDefault),
			StaleAfter:           durationOr(o.StaleAfter, staleDefault),
			AllowReadWhenInvalid: o.AllowReadWhenInvalid,
			DenyWritesWhenStale:  denyWrites,
			SnapshotPath:         defaultStr(o.SnapshotPath, p.DefaultSnapshotPath),
			SyncInterval:         durationOr(o.SyncInterval, d.SyncInterval),
			Owner:                defaultStr(o.Owner, d.Owner),
			ModelFilter:          defaultStr(o.ModelFilter, d.ModelFilter),
		},
	}
}

func defaultStr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// durationOr parses a YAML duration string, falling back to def when the
// value is empty, unparsable, or non-positive.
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
