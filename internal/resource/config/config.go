package config

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/resource/application/worker"
	"github.com/mushroomyuan/vpp-backend/resource/options"
)

// Config is the application-level configuration passed through the wiring
// layer. It contains only concerns the application cares about:
// network addresses, telemetry, and worker tuning.
// Database connection details are an infrastructure concern and live in the
// infrastructure package itself (postgres.Config), assembled in the
// composition root (server.go).
type Config struct {
	GRPCAddr          string
	HTTPAddr          string
	MetricsAddr       string
	TelemetryEndpoint string
	TelemetryInsecure bool
	ServiceName       string
	ConsulAddr        string
	OutboxRelayConfig worker.OutboxRelayConfig
	Kafka             KafkaConfig
	// Authn wires service-side JWT verification + east-west service tokens;
	// resolved from the shared options shape by authn.Resolve.
	Authn authn.Resolved
	// Authz wires platform/authz for the resource service; resolved from
	// the shared options shape by authz.Resolve.
	Authz authz.Resolved
}

// KafkaConfig holds connection parameters for the resource event publisher.
// Brokers empty means Kafka is not configured; events will be dropped (no-op).
type KafkaConfig struct {
	Brokers []string
	Topic   string
	// AllowAutoTopicCreation lets the broker create the topic on first produce.
	AllowAutoTopicCreation bool
	// MaxMessageBytes caps one event; zero keeps the shared default.
	MaxMessageBytes int
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Resource.Auth
	authnResolved := authn.Resolve(authn.Options{
		Mode:    a.Mode,
		IDP:     a.IDP,
		User:    a.User,
		Service: a.Service,
	})
	return &Config{
		GRPCAddr:          opts.Resource.GRPCAddr,
		HTTPAddr:          opts.Resource.HTTPAddr,
		MetricsAddr:       opts.Resource.MetricsAddr,
		TelemetryEndpoint: opts.Tracing.Endpoint,
		TelemetryInsecure: opts.Tracing.Insecure,
		ServiceName:       opts.Resource.ServiceName,
		ConsulAddr:        opts.Resource.ConsulAddr,
		OutboxRelayConfig: worker.OutboxRelayConfig{
			PollInterval: opts.Resource.OutboxPollInterval,
			BatchSize:    opts.Resource.OutboxBatchSize,
		},
		Kafka: KafkaConfig{
			Brokers:                opts.Kafka.Brokers,
			Topic:                  opts.Kafka.Topic,
			AllowAutoTopicCreation: opts.Kafka.AllowAutoTopicCreation,
			MaxMessageBytes:        opts.Kafka.MaxMessageBytes,
		},
		Authn: authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			AuthEnabled:         authnResolved.Enabled(),
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
			DefaultSnapshotPath: "./data/resource-authz-snapshot.json",
		}),
	}
}
