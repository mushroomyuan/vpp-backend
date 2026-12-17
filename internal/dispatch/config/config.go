package config

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/options"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/resilience"
	"github.com/sony/gobreaker/v2"
	"golang.org/x/time/rate"
)

// Config is the application-level configuration passed through the wiring layer.
type Config struct {
	GRPCAddr    string
	HTTPAddr    string
	MetricsAddr string
	ServiceName string
	ConsulAddr  string

	TelemetryEndpoint string
	TelemetryInsecure bool

	GatewayGRPCAddr string
	// GatewayTimeout/GatewayBreaker configure resilience for the outbound
	// dispatch->gateway ExecuteCommand call (see platform/resilience).
	GatewayTimeout time.Duration
	GatewayBreaker *gobreaker.CircuitBreaker[any]

	Kafka KafkaConfig

	TimeoutScanInterval time.Duration
	// DefaultCommandTimeout is the acceptance-wait budget of one dispatch
	// attempt; DefaultMaxRetries counts retries allowed only after gateway
	// definitively reports NOT_FOUND.
	DefaultCommandTimeout time.Duration
	DefaultMaxRetries     int
	// ExecutionWaitLimit only drives an alert (log + metric) when an accepted
	// command waits longer than this; it never fails/retries it. 0 disables.
	ExecutionWaitLimit time.Duration

	// Authn wires service-side user JWT verification and the east-west
	// caller allowlist; resolved from the shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz (C10a); resolved from the shared options
	// shape by authz.Resolve with control-class defaults (tight tiers, deny
	// writes when stale).
	Authz authz.Resolved

	RateLimit RateLimitConfig
}

type KafkaConfig struct {
	Brokers       []string
	CommandTopic  string
	DispatchTopic string
	GroupID       string
	// AllowAutoTopicCreation applies to the task-event producer.
	AllowAutoTopicCreation bool
	// RetryBackoff is the wait before the consumer retries the same message or
	// a failed fetch.
	RetryBackoff time.Duration
}

// RateLimitConfig holds ready-to-use limiters resolved from
// options.RateLimitOptions. A nil limiter means "disabled" for that RPC
// (see platform/decorator.WithRateLimiter).
type RateLimitConfig struct {
	SubmitTask *rate.Limiter
	CancelTask *rate.Limiter
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Dispatch.Auth

	authnResolved := authn.Resolve(authn.Options{
		Mode:    a.Mode,
		IDP:     a.IDP,
		User:    a.User,
		Service: a.Service,
	})

	return &Config{
		GRPCAddr:              opts.Dispatch.GRPCAddr,
		HTTPAddr:              opts.Dispatch.HTTPAddr,
		MetricsAddr:           opts.Dispatch.MetricsAddr,
		ServiceName:           opts.Dispatch.ServiceName,
		ConsulAddr:            opts.Dispatch.ConsulAddr,
		TelemetryEndpoint:     opts.Tracing.Endpoint,
		TelemetryInsecure:     opts.Tracing.Insecure,
		GatewayGRPCAddr:       opts.Gateway.GRPCAddr,
		GatewayTimeout:        opts.Gateway.Timeout,
		GatewayBreaker:        newBreaker("dispatch->gateway", opts.Gateway.CircuitBreaker),
		TimeoutScanInterval:   opts.Dispatch.TimeoutScanInterval,
		DefaultCommandTimeout: opts.Dispatch.DefaultCommandTimeout,
		DefaultMaxRetries:     opts.Dispatch.DefaultMaxRetries,
		ExecutionWaitLimit:    opts.Dispatch.ExecutionWaitLimit,
		Kafka: KafkaConfig{
			Brokers:                opts.Kafka.Brokers,
			CommandTopic:           opts.Kafka.CommandTopic,
			DispatchTopic:          opts.Kafka.DispatchTopic,
			GroupID:                opts.Kafka.GroupID,
			AllowAutoTopicCreation: opts.Kafka.AllowAutoTopicCreation,
			RetryBackoff:           opts.Kafka.RetryBackoff,
		},
		Authn: authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			AuthEnabled:                authnResolved.Enabled(),
			DefaultHealthyAfter:        time.Minute,
			DefaultStaleAfter:          5 * time.Minute,
			DefaultDenyWritesWhenStale: true,
			DefaultSnapshotPath:        "./data/dispatch-authz-snapshot.json",
		}),
		RateLimit: RateLimitConfig{
			SubmitTask: newLimiter(opts.Dispatch.RateLimit.SubmitTask),
			CancelTask: newLimiter(opts.Dispatch.RateLimit.CancelTask),
		},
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

// newBreaker builds a circuit breaker for one outbound gRPC dependency from
// a CircuitBreakerOptions rule, or returns nil (disabled) when the rule is
// not enabled. name identifies the dependency in logs (e.g. "dispatch->gateway").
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
