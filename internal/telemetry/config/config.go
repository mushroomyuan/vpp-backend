package config

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/telemetry/options"
	"golang.org/x/time/rate"
)

// Config is the application-level configuration for the telemetry service.
// Infrastructure connection details (TimescaleDB, Redis, Kafka) are assembled
// in the composition root (server.go) and never leak into this type.
type Config struct {
	GRPCAddr          string
	HTTPAddr          string
	MetricsAddr       string
	TelemetryEndpoint string
	TelemetryInsecure bool
	ServiceName       string
	ConsulAddr        string

	TrustProxyHeaders bool
	// Authn wires service-side user JWT verification and the east-west
	// caller allowlist; resolved from the shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz (C10c); resolved from the shared options
	// shape by authz.Resolve.
	Authz authz.Resolved

	RateLimit RateLimitConfig

	// MetricStaleAge is how long a sample may age before the next ingest
	// publishes it as stale. Zero is replaced with the domain default.
	MetricStaleAge time.Duration
}

// RateLimitConfig holds ready-to-use limiters resolved from
// options.RateLimitOptions. A nil limiter means "disabled" for that RPC
// (see platform/decorator.WithRateLimiter).
type RateLimitConfig struct {
	Ingest           *rate.Limiter
	QueryAggregation *rate.Limiter
	GetFleetSnapshot *rate.Limiter
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Telemetry.Auth

	authnResolved := authn.Resolve(authn.Options{
		Mode:         opts.Telemetry.Auth.Mode,
		JWT:          opts.Telemetry.Auth.JWT,
		RPCAllowlist: opts.Telemetry.Auth.RPCAllowlist,
	})
	authEnabled := opts.Telemetry.Auth.TrustProxyHeaders || authnResolved.Enabled()

	return &Config{
		GRPCAddr:          opts.Telemetry.GRPCAddr,
		HTTPAddr:          opts.Telemetry.HTTPAddr,
		MetricsAddr:       opts.Telemetry.MetricsAddr,
		TelemetryEndpoint: opts.Tracing.Endpoint,
		TelemetryInsecure: opts.Tracing.Insecure,
		ServiceName:       opts.Telemetry.ServiceName,
		ConsulAddr:        opts.Telemetry.ConsulAddr,
		TrustProxyHeaders: a.TrustProxyHeaders,
		Authn:             authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			TrustProxyHeaders:   authEnabled,
			ServiceName:         opts.Telemetry.ServiceName,
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
		}),
		RateLimit: RateLimitConfig{
			Ingest:           newLimiter(opts.Telemetry.RateLimit.Ingest),
			QueryAggregation: newLimiter(opts.Telemetry.RateLimit.QueryAggregation),
			GetFleetSnapshot: newLimiter(opts.Telemetry.RateLimit.GetFleetSnapshot),
		},
		MetricStaleAge: parseDuration(opts.Telemetry.MetricStaleAge, 90*time.Second),
	}
}

// newLimiter builds a token-bucket limiter from a rule, or returns nil
// (disabled) when the rule is not enabled.
func newLimiter(rule options.RateLimitRule) *rate.Limiter {
	if !rule.Enabled {
		return nil
	}
	return rate.NewLimiter(rate.Limit(rule.RPS), rule.Burst)
}

func parseDuration(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return def
	}
	return d
}
