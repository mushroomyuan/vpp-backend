package config

import (
	"time"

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
	// TrustProxyHeaders enables Resource HTTP auth (X-Userinfo + tenant + RBAC).
	TrustProxyHeaders bool
	// Authz wires platform/authz for the resource service (C7); resolved from
	// the shared options shape by authz.Resolve.
	Authz authz.Resolved
}

// KafkaConfig holds connection parameters for the resource event publisher.
// Brokers empty means Kafka is not configured; events will be dropped (no-op).
type KafkaConfig struct {
	Brokers []string
	Topic   string
}

func CreateFromOptions(opts *options.Options) *Config {
	a := opts.Resource.Auth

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
			Brokers: opts.Kafka.Brokers,
			Topic:   opts.Kafka.Topic,
		},
		TrustProxyHeaders: a.TrustProxyHeaders,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			TrustProxyHeaders:   a.TrustProxyHeaders,
			ServiceName:         opts.Resource.ServiceName,
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
		}),
	}
}
