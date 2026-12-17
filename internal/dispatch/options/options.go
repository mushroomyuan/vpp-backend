package options

import (
	"fmt"
	"os"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	dispEvent "github.com/mushroomyuan/vpp-backend/platform/event/dispatch"
	gwEvent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

// Options holds all configurable parameters for the dispatch service.
type Options struct {
	Dispatch DispatchOptions `mapstructure:"dispatch"`
	Tracing  TracingOptions  `mapstructure:"tracing"`
	Database DatabaseOptions `mapstructure:"database"`
	Gateway  GatewayOptions  `mapstructure:"gateway"`
	Kafka    KafkaOptions    `mapstructure:"kafka"`
}

type DispatchOptions struct {
	GRPCAddr              string        `mapstructure:"grpc-addr"`
	HTTPAddr              string        `mapstructure:"http-addr"`
	MetricsAddr           string        `mapstructure:"metrics-addr"`
	ServiceName           string        `mapstructure:"service-name"`
	ConsulAddr            string        `mapstructure:"consul-addr"`
	TimeoutScanInterval   time.Duration `mapstructure:"timeout-scan-interval"`
	DefaultCommandTimeout time.Duration `mapstructure:"default-command-timeout"`
	DefaultMaxRetries     int           `mapstructure:"default-max-retries"`
	// ExecutionWaitLimit is the observation threshold for an accepted command
	// that has not reached a terminal state. Exceeding it only logs/metrics and
	// keeps querying: it never fails or re-dispatches the command. 0 disables.
	ExecutionWaitLimit time.Duration `mapstructure:"execution-wait-limit"`

	// Auth configures gRPC identity middleware (x-userinfo metadata / Casdoor).
	Auth AuthOptions `mapstructure:"auth"`

	// RateLimit configures per-RPC token-bucket rate limiting (see
	// platform/decorator.WithRateLimit). Every rule defaults to disabled;
	// this section is purely additive.
	RateLimit RateLimitOptions `mapstructure:"rate-limit"`
}

// RateLimitOptions configures rate limiting for individual dispatch RPCs.
// Each field is independent and disabled unless explicitly enabled.
type RateLimitOptions struct {
	SubmitTask RateLimitRule `mapstructure:"submit-task"`
	CancelTask RateLimitRule `mapstructure:"cancel-task"`
}

// RateLimitRule is a single token-bucket configuration: Burst tokens
// refilled at RPS tokens/sec. Disabled (Enabled=false) is the default and
// means "no rate limiting" regardless of RPS/Burst values.
type RateLimitRule struct {
	Enabled bool    `mapstructure:"enabled"`
	RPS     float64 `mapstructure:"rps"`
	Burst   int     `mapstructure:"burst"`
}

// AuthOptions configures HTTP user-JWT verification and the east-west caller
// allowlist for dispatch.
type AuthOptions struct {
	// Mode is enforce|off. off disables authentication and authorization
	// and is only valid in dev/test.
	Mode authn.Mode `mapstructure:"mode"`
	// IDP is the shared identity-provider trust root used to verify tokens.
	IDP authn.IDPConfig `mapstructure:"idp"`
	// User constrains northbound user tokens.
	User authn.UserConfig `mapstructure:"user"`
	// Service is the east-west service surface: outbound client_credentials
	// source (gateway ExecuteCommand) plus inbound gRPC caller allowlist.
	Service authn.ServiceConfig `mapstructure:"service"`
	// Authz configures local Casbin PDP + Casdoor policy sync (C10a).
	// The shared YAML shape lives in platform/authz.Options (dispatch adds
	// service defaults via config.ResolveParams).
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

type GatewayOptions struct {
	GRPCAddr string `mapstructure:"grpc-addr"`

	// Timeout bounds outbound ExecuteCommand calls that don't already carry
	// a context deadline. This is a prerequisite for the circuit breaker
	// below to work correctly (an unbounded call never registers a failure).
	Timeout time.Duration `mapstructure:"timeout"`

	// CircuitBreaker configures transport-level circuit breaking for the
	// dispatch->gateway ExecuteCommand call (see platform/resilience).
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

// KafkaOptions configures command-result consumer and task-event publisher.
// Brokers empty → consumers/publishers degrade to no-op.
type KafkaOptions struct {
	Brokers       []string `mapstructure:"brokers"`
	CommandTopic  string   `mapstructure:"command-topic"`
	DispatchTopic string   `mapstructure:"dispatch-topic"`
	GroupID       string   `mapstructure:"group-id"`

	// AllowAutoTopicCreation lets the broker create the dispatch topic on first
	// produce. Off unless an environment opts in.
	AllowAutoTopicCreation bool `mapstructure:"allow-auto-topic-creation"`

	// RetryBackoff is the wait before a consumer retries the same message or
	// a failed fetch. Defaults to the platform value (2s) and must be positive.
	RetryBackoff time.Duration `mapstructure:"retry-backoff"`
}

func NewOptions() *Options {
	return &Options{
		Dispatch: DispatchOptions{
			Auth:                  AuthOptions{Mode: authn.ModeEnforce},
			GRPCAddr:              ":5006",
			HTTPAddr:              ":8089",
			MetricsAddr:           ":9105",
			ServiceName:           "vpp-dispatch",
			TimeoutScanInterval:   10 * time.Second,
			DefaultCommandTimeout: 30 * time.Second,
			DefaultMaxRetries:     3,
			ExecutionWaitLimit:    10 * time.Minute,
		},
		Database: DatabaseOptions{
			Driver: "postgres",
			Host:   "127.0.0.1",
			Port:   5432,
			User:   "postgres",
			DBName: "dispatch",
			Params: map[string]string{
				"sslmode":  "disable",
				"TimeZone": "Asia/Shanghai",
			},
			MaxOpenConns:           20,
			MaxIdleConns:           5,
			ConnMaxLifetimeSeconds: 1800,
			ConnMaxIdleTimeSeconds: 300,
		},
		Gateway: GatewayOptions{
			GRPCAddr: "127.0.0.1:5005",
			Timeout:  5 * time.Second,
		},
		Kafka: KafkaOptions{
			CommandTopic:  gwEvent.TopicCommandEvents,
			DispatchTopic: dispEvent.TopicDispatchEvents,
			GroupID:       "vpp-dispatch-command-events",
			RetryBackoff:  platkafka.DefaultRetryBackoff,
		},
	}
}

func (o *Options) Validate() []error {
	var errs []error
	if o.Dispatch.GRPCAddr == "" {
		errs = append(errs, fmt.Errorf("dispatch.grpc-addr must not be empty"))
	}
	if o.Dispatch.HTTPAddr == "" {
		errs = append(errs, fmt.Errorf("dispatch.http-addr must not be empty"))
	}
	if o.Dispatch.ServiceName == "" {
		errs = append(errs, fmt.Errorf("dispatch.service-name must not be empty"))
	}
	if o.Gateway.GRPCAddr == "" {
		errs = append(errs, fmt.Errorf("gateway.grpc-addr must not be empty"))
	}
	if o.Database.DSN == "" && o.Database.Host == "" {
		errs = append(errs, fmt.Errorf("database.host or database.dsn must be set"))
	}
	if err := authn.ValidateMode(o.Dispatch.Auth.Mode, os.Getenv("APP_ENV")); err != nil {
		errs = append(errs, err)
	}
	if err := o.Dispatch.Auth.IDP.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Dispatch.Auth.Service.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Dispatch.Auth.Authz.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Dispatch.Auth.Authz.ValidatePolicy(); err != nil {
		errs = append(errs, err)
	}
	if o.Kafka.RetryBackoff <= 0 {
		errs = append(errs, fmt.Errorf("kafka.retry-backoff must be positive"))
	}
	if o.Dispatch.ExecutionWaitLimit < 0 {
		errs = append(errs, fmt.Errorf("dispatch.execution-wait-limit must be >= 0"))
	}
	return errs
}
