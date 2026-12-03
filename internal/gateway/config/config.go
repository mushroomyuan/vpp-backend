package config

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/options"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
)

// Config is the application-level configuration passed through the wiring layer.
// Database and telemetry gRPC connection details are infrastructure concerns
// assembled separately in the composition root (server.go).
type Config struct {
	GRPCAddr           string
	HTTPAddr           string
	MetricsAddr        string
	TelemetryEndpoint  string
	TelemetryInsecure  bool
	ServiceName        string
	ConsulAddr         string
	Kafka              KafkaConfig
	BindingCacheTTL    time.Duration
	BindingCacheMaxAge time.Duration

	TrustProxyHeaders bool
	// Authn wires service-side JWT verification + east-west service tokens;
	// resolved from the shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz; resolved from the shared options
	// shape by authz.Resolve.
	Authz authz.Resolved
}

// KafkaConfig holds connection parameters for the resource event consumer
// and the command-completed event producer.
// Brokers empty → consumer/publisher do not start (no-op).
type KafkaConfig struct {
	Brokers      []string
	Topic        string // resource lifecycle consume
	GroupID      string
	CommandTopic string // command completed produce
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Gateway.Auth
	authnResolved := authn.Resolve(authn.Options{
		Mode:         a.Mode,
		JWT:          a.JWT,
		Service:      a.Service,
		RPCAllowlist: a.RPCAllowlist,
		External:     a.External,
	})
	// Authz PDP is on whenever the legacy PEP or the new verifier is on.
	authEnabled := a.TrustProxyHeaders || authnResolved.Enabled()

	return &Config{
		GRPCAddr:          opts.Gateway.GRPCAddr,
		HTTPAddr:          opts.Gateway.HTTPAddr,
		MetricsAddr:       opts.Gateway.MetricsAddr,
		TelemetryEndpoint: opts.Tracing.Endpoint,
		TelemetryInsecure: opts.Tracing.Insecure,
		ServiceName:       opts.Gateway.ServiceName,
		ConsulAddr:        opts.Gateway.ConsulAddr,
		Kafka: KafkaConfig{
			Brokers:      opts.Kafka.Brokers,
			Topic:        opts.Kafka.Topic,
			GroupID:      opts.Kafka.GroupID,
			CommandTopic: opts.Kafka.CommandTopic,
		},
		BindingCacheTTL:    opts.BindingCache.TTL,
		BindingCacheMaxAge: opts.BindingCache.MaxAge,
		TrustProxyHeaders:  a.TrustProxyHeaders,
		Authn:              authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			TrustProxyHeaders:   authEnabled,
			ServiceName:         opts.Gateway.ServiceName,
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
		}),
	}
}
