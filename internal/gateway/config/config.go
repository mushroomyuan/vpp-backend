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
	// MappingReconcile converges DeviceMapping state with the resource catalog.
	MappingReconcile MappingReconcileConfig
	CommandOutbox    CommandOutboxConfig
	CommandExecution CommandExecutionConfig

	// Authn wires service-side JWT verification + east-west service tokens;
	// resolved from the shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz; resolved from the shared options
	// shape by authz.Resolve.
	Authz authz.Resolved
}

// MappingReconcileConfig configures the periodic mapping reconciler.
type MappingReconcileConfig struct {
	Interval  time.Duration
	BatchSize int
	DryRun    bool
}

type CommandOutboxConfig struct {
	PollInterval time.Duration
	BatchSize    int
}

type CommandExecutionConfig struct {
	PollInterval   time.Duration
	BatchSize      int
	Lease          time.Duration
	AttemptTimeout time.Duration
	RetryMin       time.Duration
	RetryMax       time.Duration
}

// KafkaConfig holds connection parameters for the resource event consumer
// and the command-completed event producer.
// Brokers empty → consumer/publisher do not start (no-op).
type KafkaConfig struct {
	Brokers      []string
	Topic        string // resource lifecycle consume
	GroupID      string
	CommandTopic string // command completed produce
	// AllowAutoTopicCreation applies to the command-event producer.
	AllowAutoTopicCreation bool
	// RetryBackoff is the wait before the consumer retries the same message or
	// a failed fetch.
	RetryBackoff    time.Duration
	MaxMessageBytes int
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Gateway.Auth
	authnResolved := authn.Resolve(authn.Options{
		Mode:     a.Mode,
		IDP:      a.IDP,
		User:     a.User,
		Service:  a.Service,
		External: a.External,
	})
	return &Config{
		GRPCAddr:          opts.Gateway.GRPCAddr,
		HTTPAddr:          opts.Gateway.HTTPAddr,
		MetricsAddr:       opts.Gateway.MetricsAddr,
		TelemetryEndpoint: opts.Tracing.Endpoint,
		TelemetryInsecure: opts.Tracing.Insecure,
		ServiceName:       opts.Gateway.ServiceName,
		ConsulAddr:        opts.Gateway.ConsulAddr,
		Kafka: KafkaConfig{
			Brokers:                opts.Kafka.Brokers,
			Topic:                  opts.Kafka.Topic,
			GroupID:                opts.Kafka.GroupID,
			CommandTopic:           opts.Kafka.CommandTopic,
			AllowAutoTopicCreation: opts.Kafka.AllowAutoTopicCreation,
			RetryBackoff:           opts.Kafka.RetryBackoff,
			MaxMessageBytes:        opts.Kafka.MaxMessageBytes,
		},
		BindingCacheTTL:    opts.BindingCache.TTL,
		BindingCacheMaxAge: opts.BindingCache.MaxAge,
		MappingReconcile: MappingReconcileConfig{
			Interval:  opts.MappingReconcile.Interval,
			BatchSize: opts.MappingReconcile.BatchSize,
			DryRun:    opts.MappingReconcile.DryRun,
		},
		CommandOutbox: CommandOutboxConfig{
			PollInterval: opts.Gateway.OutboxPollInterval,
			BatchSize:    opts.Gateway.OutboxBatchSize,
		},
		CommandExecution: CommandExecutionConfig{
			PollInterval:   opts.Gateway.CommandExecution.PollInterval,
			BatchSize:      opts.Gateway.CommandExecution.BatchSize,
			Lease:          opts.Gateway.CommandExecution.Lease,
			AttemptTimeout: opts.Gateway.CommandExecution.AttemptTimeout,
			RetryMin:       opts.Gateway.CommandExecution.RetryMin,
			RetryMax:       opts.Gateway.CommandExecution.RetryMax,
		},
		Authn: authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			AuthEnabled:         authnResolved.Enabled(),
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
			DefaultSnapshotPath: "./data/gateway-authz-snapshot.json",
		}),
	}
}
