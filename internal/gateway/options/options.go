package options

import (
	"fmt"
	"os"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	gwEvent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

// Options holds all configurable parameters for the gateway service.
type Options struct {
	Gateway       GatewayOptions       `mapstructure:"gateway"`
	Tracing       TracingOptions       `mapstructure:"tracing"`
	Database      DatabaseOptions      `mapstructure:"database"`
	TelemetryGRPC TelemetryGRPCOptions `mapstructure:"telemetry-grpc"`
	ResourceGRPC  ResourceGRPCOptions  `mapstructure:"resource-grpc"`
	BindingCache  BindingCacheOptions  `mapstructure:"binding-cache"`
	Simulator     SimulatorOptions     `mapstructure:"simulator"`
	Kafka         KafkaOptions         `mapstructure:"kafka"`
	// MappingReconcile drives the periodic repair of DeviceMappings whose CU
	// disappeared or left the active lifecycle in the resource service.
	MappingReconcile MappingReconcileOptions `mapstructure:"mapping-reconcile"`
}

// MappingReconcileOptions configures the mapping reconciler.
// It is the convergence half of resource-event consumption: the Kafka path is
// the fast path, this loop is the one that repairs lost events.
type MappingReconcileOptions struct {
	// Interval between sweeps; defaults to 5m.
	Interval time.Duration `mapstructure:"interval"`
	// BatchSize caps mappings checked per tenant per sweep; defaults to 200.
	BatchSize int `mapstructure:"batch-size"`
	// DryRun reports drift without writing. Use it for the first rollout.
	DryRun bool `mapstructure:"dry-run"`
}

// CommandExecutionOptions configures gateway's durable command worker.
type CommandExecutionOptions struct {
	PollInterval   time.Duration `mapstructure:"poll-interval"`
	BatchSize      int           `mapstructure:"batch-size"`
	Lease          time.Duration `mapstructure:"lease"`
	AttemptTimeout time.Duration `mapstructure:"attempt-timeout"`
	RetryMin       time.Duration `mapstructure:"retry-min"`
	RetryMax       time.Duration `mapstructure:"retry-max"`
}

type GatewayOptions struct {
	GRPCAddr    string `mapstructure:"grpc-addr"`
	HTTPAddr    string `mapstructure:"http-addr"`
	MetricsAddr string `mapstructure:"metrics-addr"`
	ServiceName string `mapstructure:"service-name"`
	ConsulAddr  string `mapstructure:"consul-addr"`

	OutboxPollInterval time.Duration           `mapstructure:"outbox-poll-interval"`
	OutboxBatchSize    int                     `mapstructure:"outbox-batch-size"`
	CommandExecution   CommandExecutionOptions `mapstructure:"command-execution"`

	// Auth configures HTTP identity middleware for mappings plus
	// service-side JWT verification and east-west tokens.
	Auth AuthOptions `mapstructure:"auth"`
}

// AuthOptions configures HTTP user-JWT verification and east-west service
// tokens.
type AuthOptions struct {
	// Mode is enforce|off. off disables authentication and authorization
	// and is only valid in dev/test.
	Mode authn.Mode `mapstructure:"mode"`
	// IDP is the shared identity-provider trust root used to verify tokens.
	IDP authn.IDPConfig `mapstructure:"idp"`
	// User constrains northbound user tokens.
	User authn.UserConfig `mapstructure:"user"`
	// Service is the east-west service surface: outbound client_credentials
	// source plus inbound gRPC caller allowlist. Both halves are optional.
	Service authn.ServiceConfig `mapstructure:"service"`
	// External configures inbound API-key verification for the EMS ingest
	// endpoint. The shared YAML shape lives in platform/authn.ExternalConfig.
	External authn.ExternalConfig `mapstructure:"external"`
	// Authz configures local Casbin PDP + Casdoor policy sync.
	// The shared YAML shape lives in platform/authz.Options.
	Authz authz.Options `mapstructure:"authz"`
}

type TracingOptions struct {
	Endpoint string `mapstructure:"endpoint"`
	Insecure bool   `mapstructure:"insecure"`
}

type DatabaseOptions struct {
	Driver   string            `mapstructure:"driver"`
	Host     string            `mapstructure:"host"`
	Port     int               `mapstructure:"port"`
	User     string            `mapstructure:"user"`
	Password string            `mapstructure:"password"`
	DBName   string            `mapstructure:"dbname"`
	Params   map[string]string `mapstructure:"params"`
	DSN      string            `mapstructure:"dsn"`

	MaxOpenConns           int `mapstructure:"max-open-conns"`
	MaxIdleConns           int `mapstructure:"max-idle-conns"`
	ConnMaxLifetimeSeconds int `mapstructure:"conn-max-lifetime-seconds"`
	ConnMaxIdleTimeSeconds int `mapstructure:"conn-max-idle-time-seconds"`
}

type TelemetryGRPCOptions struct {
	Addr string `mapstructure:"addr"`

	// Timeout bounds outbound IngestTelemetry calls that don't already
	// carry a context deadline. Prerequisite for the circuit breaker below.
	Timeout time.Duration `mapstructure:"timeout"`

	// CircuitBreaker configures transport-level circuit breaking for the
	// gateway->telemetry IngestTelemetry call (see platform/resilience).
	// Disabled by default — purely additive.
	CircuitBreaker CircuitBreakerOptions `mapstructure:"circuit-breaker"`
}

// CircuitBreakerOptions configures a platform/resilience circuit breaker for
// one outbound dependency. Enabled=false (the default) means no breaking.
type CircuitBreakerOptions struct {
	Enabled             bool          `mapstructure:"enabled"`
	ConsecutiveFailures uint32        `mapstructure:"consecutive-failures"`
	MinRequests         uint32        `mapstructure:"min-requests"`
	FailureRatio        float64       `mapstructure:"failure-ratio"`
	OpenTimeout         time.Duration `mapstructure:"open-timeout"`
}

// ResourceGRPCOptions configures the read-only client that lists point bindings.
type ResourceGRPCOptions struct {
	Addr           string                `mapstructure:"addr"`
	Timeout        time.Duration         `mapstructure:"timeout"`
	CircuitBreaker CircuitBreakerOptions `mapstructure:"circuit-breaker"`
}

// BindingCacheOptions is how long a CU binding list is reused.
// TTL skips Resource. MaxAge is the last-known-good window after Resource fails.
type BindingCacheOptions struct {
	TTL    time.Duration `mapstructure:"ttl"`
	MaxAge time.Duration `mapstructure:"max-age"`
}

// SimulatorOptions configures the outbound HTTP client to vpp-simulator.
// Addr empty → commands for external_system=simulator fall through to ems_log.
type SimulatorOptions struct {
	Addr string `mapstructure:"addr"` // e.g. http://127.0.0.1:8084
}

// KafkaOptions configures the resource event consumer and command event producer.
// Brokers empty → consumer/publisher degrade to no-op.
type KafkaOptions struct {
	Brokers      []string `mapstructure:"brokers"`
	Topic        string   `mapstructure:"topic"`         // resource lifecycle consume; default: contract topic
	GroupID      string   `mapstructure:"group-id"`      // default: vpp-gateway-resource-events
	CommandTopic string   `mapstructure:"command-topic"` // command completed produce; default: contract topic

	// AllowAutoTopicCreation applies to the command-event producer only. It
	// stays false unless an environment opts in.
	AllowAutoTopicCreation bool `mapstructure:"allow-auto-topic-creation"`

	// RetryBackoff is the wait before a consumer retries the same message or
	// a failed fetch. Defaults to the platform value (2s) and must be positive.
	RetryBackoff time.Duration `mapstructure:"retry-backoff"`

	// MaxMessageBytes rejects permanently oversized command events before produce.
	// Zero uses the platform producer default.
	MaxMessageBytes int `mapstructure:"max-message-bytes"`
}

func NewOptions() *Options {
	return &Options{
		Gateway: GatewayOptions{
			Auth:               AuthOptions{Mode: authn.ModeEnforce},
			GRPCAddr:           ":5005",
			HTTPAddr:           ":8083",
			MetricsAddr:        ":9104",
			ServiceName:        "vpp-gateway",
			OutboxPollInterval: time.Second,
			OutboxBatchSize:    100,
			CommandExecution: CommandExecutionOptions{
				PollInterval:   time.Second,
				BatchSize:      100,
				Lease:          30 * time.Second,
				AttemptTimeout: 5 * time.Second,
				RetryMin:       time.Second,
				RetryMax:       5 * time.Minute,
			},
		},
		Database: DatabaseOptions{
			Driver: "postgres",
			Host:   "127.0.0.1",
			Port:   5432,
			User:   "postgres",
			DBName: "gateway",
			Params: map[string]string{
				"sslmode":  "disable",
				"TimeZone": "Asia/Shanghai",
			},
			MaxOpenConns:           20,
			MaxIdleConns:           5,
			ConnMaxLifetimeSeconds: 1800,
			ConnMaxIdleTimeSeconds: 300,
		},
		TelemetryGRPC: TelemetryGRPCOptions{
			Addr:    "127.0.0.1:5003",
			Timeout: 5 * time.Second,
		},
		ResourceGRPC: ResourceGRPCOptions{
			Addr:    "127.0.0.1:5002",
			Timeout: 5 * time.Second,
		},
		BindingCache: BindingCacheOptions{
			TTL:    30 * time.Second,
			MaxAge: 5 * time.Minute,
		},
		MappingReconcile: MappingReconcileOptions{
			Interval:  5 * time.Minute,
			BatchSize: 200,
			DryRun:    false,
		},
		Kafka: KafkaOptions{
			Topic:        resEvent.TopicResourceEvents,
			GroupID:      "vpp-gateway-resource-events",
			CommandTopic: gwEvent.TopicCommandEvents,
			RetryBackoff: platkafka.DefaultRetryBackoff,
		},
	}
}

func (o *Options) Validate() []error {
	var errs []error
	if o.Gateway.GRPCAddr == "" {
		errs = append(errs, fmt.Errorf("gateway.grpc-addr must not be empty"))
	}
	if o.Gateway.HTTPAddr == "" {
		errs = append(errs, fmt.Errorf("gateway.http-addr must not be empty"))
	}
	if o.Gateway.ServiceName == "" {
		errs = append(errs, fmt.Errorf("gateway.service-name must not be empty"))
	}
	if o.Gateway.OutboxPollInterval <= 0 {
		errs = append(errs, fmt.Errorf("gateway.outbox-poll-interval must be positive"))
	}
	if o.Gateway.OutboxBatchSize <= 0 {
		errs = append(errs, fmt.Errorf("gateway.outbox-batch-size must be positive"))
	}
	if o.TelemetryGRPC.Addr == "" {
		errs = append(errs, fmt.Errorf("telemetry-grpc.addr must not be empty"))
	}
	if o.ResourceGRPC.Addr == "" {
		errs = append(errs, fmt.Errorf("resource-grpc.addr must not be empty"))
	}
	if o.BindingCache.TTL <= 0 {
		errs = append(errs, fmt.Errorf("binding-cache.ttl must be positive"))
	}
	if o.BindingCache.MaxAge < o.BindingCache.TTL {
		errs = append(errs, fmt.Errorf("binding-cache.max-age must be at least ttl"))
	}
	if o.MappingReconcile.Interval <= 0 {
		errs = append(errs, fmt.Errorf("mapping-reconcile.interval must be positive"))
	}
	if o.MappingReconcile.BatchSize <= 0 {
		errs = append(errs, fmt.Errorf("mapping-reconcile.batch-size must be positive"))
	}
	if o.Gateway.CommandExecution.PollInterval <= 0 {
		errs = append(errs, fmt.Errorf("gateway.command-execution.poll-interval must be positive"))
	}
	if o.Gateway.CommandExecution.BatchSize <= 0 {
		errs = append(errs, fmt.Errorf("gateway.command-execution.batch-size must be positive"))
	}
	if o.Gateway.CommandExecution.Lease <= 0 || o.Gateway.CommandExecution.AttemptTimeout <= 0 ||
		o.Gateway.CommandExecution.Lease <= o.Gateway.CommandExecution.AttemptTimeout {
		errs = append(errs, fmt.Errorf("gateway.command-execution.lease must be greater than attempt-timeout"))
	}
	if o.Gateway.CommandExecution.RetryMin <= 0 || o.Gateway.CommandExecution.RetryMax < o.Gateway.CommandExecution.RetryMin {
		errs = append(errs, fmt.Errorf("gateway.command-execution.retry-min/max are invalid"))
	}
	if o.Database.Driver == "" {
		errs = append(errs, fmt.Errorf("database.driver must not be empty"))
	}
	if o.Database.DSN == "" {
		if o.Database.Host == "" {
			errs = append(errs, fmt.Errorf("database.host must not be empty (or set database.dsn)"))
		}
		if o.Database.User == "" {
			errs = append(errs, fmt.Errorf("database.user must not be empty (or set database.dsn)"))
		}
		if o.Database.DBName == "" {
			errs = append(errs, fmt.Errorf("database.dbname must not be empty (or set database.dsn)"))
		}
	}
	if err := authn.ValidateMode(o.Gateway.Auth.Mode, os.Getenv("APP_ENV")); err != nil {
		errs = append(errs, err)
	}
	if err := o.Gateway.Auth.IDP.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Gateway.Auth.Service.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Gateway.Auth.Authz.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Gateway.Auth.Authz.ValidatePolicy(); err != nil {
		errs = append(errs, err)
	}
	if o.Kafka.RetryBackoff <= 0 {
		errs = append(errs, fmt.Errorf("kafka.retry-backoff must be positive"))
	}
	if o.Kafka.MaxMessageBytes < 0 {
		errs = append(errs, fmt.Errorf("kafka.max-message-bytes must not be negative"))
	}
	return errs
}
