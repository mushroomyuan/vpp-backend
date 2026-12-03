package config

import (
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/mushroomyuan/vpp-backend/decision/options"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/resilience"
)

// Config is the application-level configuration passed through the wiring
// layer (server.go / run.go). CreateFromOptions is the production path
// (cmd → cobra/viper → options → here).
type Config struct {
	HTTPAddr    string
	MetricsAddr string
	ServiceName string

	TelemetryEndpoint string
	TelemetryInsecure bool

	// DecisionInterval must stay strictly greater than Telemetry's
	// collection cycle (Simulator default 30s).
	DecisionInterval time.Duration
	// DefaultCooldown is 2× DecisionInterval when the options value is zero.
	DefaultCooldown time.Duration
	// ScopeCacheTTL is the fresh lifetime of a ResolveScope result.
	ScopeCacheTTL time.Duration
	// ScopeCacheMaxAge is the oldest last-known-good scope used when Resource fails.
	ScopeCacheMaxAge time.Duration
	// TelemetryStaleAge rejects samples older than this relative to the tick.
	TelemetryStaleAge time.Duration
	// ExecutionLease is how long one worker may hold a plan step.
	ExecutionLease time.Duration
	// ExecutionRetryAfter is the delay before an uncertain Dispatch call is retried.
	ExecutionRetryAfter time.Duration
	// ExecutionPollInterval is how often due outbox rows are claimed.
	ExecutionPollInterval time.Duration

	Database DatabaseConfig

	Telemetry ClientConfig
	Resource  ClientConfig
	Dispatch  ClientConfig

	// TrustProxyHeaders requires X-Userinfo and a permission check.
	// False bypasses the PEP for local debugging.
	TrustProxyHeaders bool
	// Authn wires service-side user JWT verification; resolved from the
	// shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz; resolved from the shared options shape by
	// authz.Resolve with control-class defaults (tight tiers, deny writes
	// when stale).
	Authz authz.Resolved
}

// DatabaseConfig is opened at startup for policy storage.
type DatabaseConfig struct {
	Driver                 string
	Host                   string
	Port                   int
	User                   string
	Password               string
	DBName                 string
	Params                 map[string]string
	DSN                    string
	MaxOpenConns           int
	MaxIdleConns           int
	ConnMaxLifetimeSeconds int
	ConnMaxIdleTimeSeconds int
}

// ClientConfig is the outbound gRPC dial shape shared by the three
// upstreams. A nil Breaker means no breaking. Clients are not dialed yet.
type ClientConfig struct {
	Addr    string
	Timeout time.Duration
	Breaker *gobreaker.CircuitBreaker[any]
}

// Default returns process defaults (no YAML). Equivalent to
// CreateFromOptions(options.NewOptions()).
func Default() *Config {
	return CreateFromOptions(options.NewOptions())
}

// CreateFromOptions maps the YAML/options layer onto ready-to-use values
// (durations already parsed, circuit breakers constructed).
func CreateFromOptions(opts *options.Options) *Config {
	interval := opts.Decision.DecisionInterval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	cooldown := opts.Decision.DefaultCooldown
	if cooldown <= 0 {
		cooldown = 2 * interval
	}
	scopeTTL := opts.Decision.ScopeCacheTTL
	if scopeTTL <= 0 {
		scopeTTL = 30 * time.Second
	}
	scopeMaxAge := opts.Decision.ScopeCacheMaxAge
	if scopeMaxAge <= 0 {
		scopeMaxAge = 5 * time.Minute
	}
	if scopeMaxAge < scopeTTL {
		scopeMaxAge = scopeTTL
	}
	staleAge := opts.Decision.TelemetryStaleAge
	if staleAge <= 0 {
		staleAge = 90 * time.Second
	}
	lease := opts.Decision.ExecutionLease
	if lease <= 0 {
		lease = 30 * time.Second
	}
	retryAfter := opts.Decision.ExecutionRetryAfter
	if retryAfter <= 0 {
		retryAfter = 5 * time.Second
	}
	poll := opts.Decision.ExecutionPollInterval
	if poll <= 0 {
		poll = time.Second
	}

	authnResolved := authn.Resolve(authn.Options{
		Mode:    opts.Auth.Mode,
		JWT:     opts.Auth.JWT,
		Service: opts.Auth.Service,
	})
	authEnabled := opts.Auth.TrustProxyHeaders || authnResolved.Enabled()

	return &Config{
		HTTPAddr:              opts.Decision.HTTPAddr,
		MetricsAddr:           opts.Decision.MetricsAddr,
		ServiceName:           opts.Decision.ServiceName,
		TelemetryEndpoint:     opts.Tracing.Endpoint,
		TelemetryInsecure:     opts.Tracing.Insecure,
		DecisionInterval:      interval,
		DefaultCooldown:       cooldown,
		ScopeCacheTTL:         scopeTTL,
		ScopeCacheMaxAge:      scopeMaxAge,
		TelemetryStaleAge:     staleAge,
		ExecutionLease:        lease,
		ExecutionRetryAfter:   retryAfter,
		ExecutionPollInterval: poll,
		Database:              databaseFromOptions(opts.Database),
		Telemetry: ClientConfig{
			Addr:    opts.Telemetry.GRPCAddr,
			Timeout: opts.Telemetry.Timeout,
			Breaker: newBreaker("decision->telemetry", opts.Telemetry.CircuitBreaker),
		},
		Resource: ClientConfig{
			Addr:    opts.Resource.GRPCAddr,
			Timeout: opts.Resource.Timeout,
			Breaker: newBreaker("decision->resource", opts.Resource.CircuitBreaker),
		},
		Dispatch: ClientConfig{
			Addr:    opts.Dispatch.GRPCAddr,
			Timeout: opts.Dispatch.Timeout,
			Breaker: newBreaker("decision->dispatch", opts.Dispatch.CircuitBreaker),
		},
		TrustProxyHeaders: opts.Auth.TrustProxyHeaders,
		Authn:             authnResolved,
		Authz: authz.Resolve(opts.Auth.Authz, authz.ResolveParams{
			TrustProxyHeaders:          authEnabled,
			ServiceName:                opts.Decision.ServiceName,
			DefaultHealthyAfter:        time.Minute,
			DefaultStaleAfter:          5 * time.Minute,
			DefaultDenyWritesWhenStale: true,
			DefaultSnapshotPath:        "./data/decision-authz-snapshot.json",
		}),
	}
}

func databaseFromOptions(o options.DatabaseOptions) DatabaseConfig {
	params := make(map[string]string, len(o.Params))
	for k, v := range o.Params {
		params[k] = v
	}
	return DatabaseConfig{
		Driver:                 o.Driver,
		Host:                   o.Host,
		Port:                   o.Port,
		User:                   o.User,
		Password:               o.Password,
		DBName:                 o.DBName,
		Params:                 params,
		DSN:                    o.DSN,
		MaxOpenConns:           o.MaxOpenConns,
		MaxIdleConns:           o.MaxIdleConns,
		ConnMaxLifetimeSeconds: o.ConnMaxLifetimeSeconds,
		ConnMaxIdleTimeSeconds: o.ConnMaxIdleTimeSeconds,
	}
}

// newBreaker builds a circuit breaker for one outbound gRPC dependency, or
// returns nil when the rule is not enabled. name identifies the dependency
// in logs (e.g. "decision->telemetry").
func newBreaker(name string, o options.CircuitBreakerOptions) *gobreaker.CircuitBreaker[any] {
	return resilience.NewBreaker[any](resilience.BreakerConfig{
		Enabled:             o.Enabled,
		Name:                name,
		ConsecutiveFailures: o.ConsecutiveFailures,
		MinRequests:         o.MinRequests,
		FailureRatio:        o.FailureRatio,
		OpenTimeout:         o.OpenTimeout,
		IsSuccessful:        resilience.GRPCIsSuccessful,
	})
}
