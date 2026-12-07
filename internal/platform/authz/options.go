package authz

import (
	"strings"
	"time"
)

// Default Casdoor admin-API coordinates shared by all services (dev defaults).
const (
	DefaultCasdoorURL      = "http://127.0.0.1:8000"
	DefaultCasdoorOrg      = "built-in"
	DefaultCasdoorApp      = "app-built-in"
	DefaultCasdoorUsername = "admin"
	DefaultCasdoorPassword = "123"

	// DefaultPolicyModel is the Casdoor model name under the platform policy
	// organization (default "vpp-rbac").
	DefaultPolicyModel = "vpp-rbac"
)

// Options is the shared YAML shape of the `authz` section in every service's
// config file. This is the public config contract. The Casdoor connection is
// one `casdoor` block (url + login credentials); the old flat `casdoor-*`
// keys are no longer read.
type Options struct {
	Casdoor CasdoorOptions `mapstructure:"casdoor"`
	// Policy is the platform policy source: the Casdoor organization that owns
	// the role/permission definitions and the model that qualifies them. It is
	// not a tenant selector; tenants only bind users to these role names.
	Policy PolicyOptions `mapstructure:"policy"`

	SnapshotPath string `mapstructure:"snapshot-path"`

	SyncInterval         string `mapstructure:"sync-interval"`
	HealthyAfter         string `mapstructure:"healthy-after"`
	StaleAfter           string `mapstructure:"stale-after"`
	AllowReadWhenInvalid bool   `mapstructure:"allow-read-when-invalid"`
	// DenyWritesWhenStale is a pointer so "key omitted" (use the service
	// default) is distinguishable from an explicit false.
	DenyWritesWhenStale *bool `mapstructure:"deny-writes-when-stale"`

	// RegisterCatalog controls the C9 catalog upsert at startup. Nil means
	// true when authz is enabled; set false to skip registration (for example
	// when a one-shot Job owns it).
	RegisterCatalog *bool `mapstructure:"register-catalog"`
}

// CasdoorOptions is the Casdoor admin-API connection. The login fields are
// one credential unit: organization/application select the login tenant and
// app, while username/password select the syncer account.
type CasdoorOptions struct {
	URL          string `mapstructure:"url"`
	Organization string `mapstructure:"organization"`
	Application  string `mapstructure:"application"`
	Username     string `mapstructure:"username"`
	Password     string `mapstructure:"password"`
}

// PolicyOptions is the platform policy source. Owner is a Casdoor organization
// (permission.owner); Model is a bare Casdoor model name. Resolve composes them
// into the "<owner>/<model>" id stored in Casdoor permission.model.
type PolicyOptions struct {
	Owner string `mapstructure:"owner"`
	Model string `mapstructure:"model"`
}

// ResolveParams carries per-service differences into Resolve: whether
// service-side authentication is enabled, and its own default tuning
// (management-class services use 5m/30m tiers; control-class services such as
// dispatch use tighter tiers and deny writes when stale).
type ResolveParams struct {
	AuthEnabled bool

	DefaultHealthyAfter        time.Duration
	DefaultStaleAfter          time.Duration
	DefaultDenyWritesWhenStale bool
	DefaultSnapshotPath        string
}

// Resolved is the application-level authz configuration after defaults.
// The runtime Config is embedded so existing field paths keep working
// (e.g. cfg.Authz.Enabled, cfg.Authz.DenyWritesWhenStale).
type Resolved struct {
	// Enabled builds a local PermissionChecker and starts the Casdoor policy
	// syncer (B1 pull). Both are on exactly when auth.mode=enforce.
	Enabled bool
	// RegisterCatalog upserts the service permission inventory to Casdoor (C9).
	RegisterCatalog bool

	// Client is the Casdoor admin-API access used by sync and catalog upsert.
	Client CasdoorClientConfig

	Config
}

// Resolve applies the shared defaults and per-service params to raw options.
func Resolve(o Options, p ResolveParams) Resolved {
	enabled := p.AuthEnabled
	registerCatalog := true
	if o.RegisterCatalog != nil {
		registerCatalog = *o.RegisterCatalog
	}

	denyWrites := p.DefaultDenyWritesWhenStale
	if o.DenyWritesWhenStale != nil {
		denyWrites = *o.DenyWritesWhenStale
	}

	d := DefaultConfig()
	policyOwner := defaultStr(strings.TrimSpace(o.Policy.Owner), d.PolicyOwner)
	policyModel := defaultStr(strings.TrimSpace(o.Policy.Model), DefaultPolicyModel)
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
		RegisterCatalog: enabled && registerCatalog,
		Client: CasdoorClientConfig{
			BaseURL:      defaultStr(o.Casdoor.URL, DefaultCasdoorURL),
			Organization: defaultStr(o.Casdoor.Organization, DefaultCasdoorOrg),
			Application:  defaultStr(o.Casdoor.Application, DefaultCasdoorApp),
			Username:     defaultStr(o.Casdoor.Username, DefaultCasdoorUsername),
			Password:     defaultStr(o.Casdoor.Password, DefaultCasdoorPassword),
		},
		Config: Config{
			HealthyAfter:         durationOr(o.HealthyAfter, healthyDefault),
			StaleAfter:           durationOr(o.StaleAfter, staleDefault),
			AllowReadWhenInvalid: o.AllowReadWhenInvalid,
			DenyWritesWhenStale:  denyWrites,
			SnapshotPath:         defaultStr(o.SnapshotPath, p.DefaultSnapshotPath),
			SyncInterval:         durationOr(o.SyncInterval, d.SyncInterval),
			PolicyOwner:          policyOwner,
			ModelID:              PolicyModelID(policyOwner, policyModel),
		},
	}
}

// PolicyModelID composes Casdoor's "<owner>/<model>" model id from the platform
// policy organization and the bare model name.
func PolicyModelID(owner, model string) string {
	owner = strings.TrimSpace(owner)
	model = strings.TrimSpace(model)
	if owner == "" || model == "" {
		return ""
	}
	return owner + "/" + model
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
