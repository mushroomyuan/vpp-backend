package options

import (
	"fmt"
	"os"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	telEvent "github.com/mushroomyuan/vpp-backend/platform/event/telemetry"
)

// Options holds all configurable parameters for the telemetry service.
// Fields are populated by viper.Unmarshal via mapstructure tags, mapping
// the YAML hierarchy (e.g. telemetry.grpc-addr) to nested structs.
type Options struct {
	Telemetry   TelemetryOptions   `mapstructure:"telemetry"`
	Tracing     TracingOptions     `mapstructure:"tracing"`
	TimescaleDB TimescaleDBOptions `mapstructure:"timescaledb"`
	Redis       RedisOptions       `mapstructure:"redis"`
	Kafka       KafkaOptions       `mapstructure:"kafka"`
}

type TelemetryOptions struct {
	GRPCAddr    string `mapstructure:"grpc-addr"`
	HTTPAddr    string `mapstructure:"http-addr"`
	MetricsAddr string `mapstructure:"metrics-addr"`
	ServiceName string `mapstructure:"service-name"`
	ConsulAddr  string `mapstructure:"consul-addr"`

	// Auth configures HTTP user-JWT verification and gRPC service-token allowlists.
	Auth AuthOptions `mapstructure:"auth"`

	// RateLimit configures per-RPC token-bucket rate limiting (see
	// platform/decorator.WithRateLimit). Every rule defaults to disabled;
	// this section is purely additive.
	RateLimit RateLimitOptions `mapstructure:"rate-limit"`

	// MetricStaleAge is the gap after which the previous sample of a metric
	// is published as stale instead of being treated as current health.
	MetricStaleAge string `mapstructure:"metric-stale-age"`
}

// RateLimitOptions configures rate limiting for individual telemetry RPCs.
// Each field is independent and disabled unless explicitly enabled.
type RateLimitOptions struct {
	Ingest           RateLimitRule `mapstructure:"ingest"`
	QueryAggregation RateLimitRule `mapstructure:"query-aggregation"`
	GetFleetSnapshot RateLimitRule `mapstructure:"get-fleet-snapshot"`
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
// allowlist for telemetry.
type AuthOptions struct {
	// Mode is enforce|off. off disables authentication and authorization
	// and is only valid in dev/test.
	Mode authn.Mode `mapstructure:"mode"`
	// IDP is the shared identity-provider trust root used to verify tokens.
	IDP authn.IDPConfig `mapstructure:"idp"`
	// User constrains northbound user tokens.
	User authn.UserConfig `mapstructure:"user"`
	// Service is the east-west service surface. Telemetry does not call out,
	// so only the inbound allowlist is configured.
	Service authn.ServiceConfig `mapstructure:"service"`
	// Authz configures local Casbin PDP + Casdoor policy sync.
	// The shared YAML shape lives in platform/authz.Options.
	Authz authz.Options `mapstructure:"authz"`
}

type TracingOptions struct {
	Endpoint string `mapstructure:"endpoint"`
	Insecure bool   `mapstructure:"insecure"`
}

// TimescaleDBOptions mirrors timescaledb.Config. Using structured fields
// (not a raw DSN) is the default; DSN overrides all structured fields when set.
type TimescaleDBOptions struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	DBName   string `mapstructure:"dbname"`
	SSLMode  string `mapstructure:"sslmode"`

	// DSN overrides all structured fields above when non-empty.
	DSN string `mapstructure:"dsn"`

	MaxConns int32 `mapstructure:"max-conns"`
	MinConns int32 `mapstructure:"min-conns"`

	// RetentionDays configures TimescaleDB add_retention_policy on telemetry_records.
	// 0 disables automatic chunk retention.
	RetentionDays int `mapstructure:"retention-days"`
}

type RedisOptions struct {
	Addr                string `mapstructure:"addr"`
	Password            string `mapstructure:"password"`
	DB                  int    `mapstructure:"db"`
	PoolSize            int    `mapstructure:"pool-size"`
	MinIdleConns        int    `mapstructure:"min-idle-conns"`
	DialTimeoutSeconds  int    `mapstructure:"dial-timeout-seconds"`
	ReadTimeoutSeconds  int    `mapstructure:"read-timeout-seconds"`
	WriteTimeoutSeconds int    `mapstructure:"write-timeout-seconds"`
	PingTimeoutSeconds  int    `mapstructure:"ping-timeout-seconds"`
}

// KafkaOptions configures the SOE event publisher.
type KafkaOptions struct {
	Brokers []string `mapstructure:"brokers"`
	Topic   string   `mapstructure:"topic"`

	// AllowAutoTopicCreation lets the broker create the SOE topic on first
	// produce. Off unless an environment opts in.
	AllowAutoTopicCreation bool `mapstructure:"allow-auto-topic-creation"`
}

func NewOptions() *Options {
	return &Options{
		Telemetry: TelemetryOptions{
			Auth:           AuthOptions{Mode: authn.ModeEnforce},
			GRPCAddr:       ":5003",
			HTTPAddr:       ":8090",
			MetricsAddr:    ":9103",
			ServiceName:    "vpp-telemetry",
			MetricStaleAge: "90s",
		},
		TimescaleDB: TimescaleDBOptions{
			Host:          "127.0.0.1",
			Port:          5432,
			User:          "postgres",
			DBName:        "telemetry",
			SSLMode:       "disable",
			MaxConns:      20,
			MinConns:      2,
			RetentionDays: 90,
		},
		Redis: RedisOptions{
			Addr:                "127.0.0.1:6379",
			DB:                  1,
			PoolSize:            10,
			MinIdleConns:        2,
			DialTimeoutSeconds:  5,
			ReadTimeoutSeconds:  3,
			WriteTimeoutSeconds: 3,
			PingTimeoutSeconds:  3,
		},
		Kafka: KafkaOptions{
			Topic: telEvent.TopicSOEEvents,
		},
	}
}

func (o *Options) Validate() []error {
	var errs []error
	if o.Telemetry.GRPCAddr == "" {
		errs = append(errs, fmt.Errorf("telemetry.grpc-addr must not be empty"))
	}
	if o.Telemetry.HTTPAddr == "" {
		errs = append(errs, fmt.Errorf("telemetry.http-addr must not be empty"))
	}
	if o.Telemetry.ServiceName == "" {
		errs = append(errs, fmt.Errorf("telemetry.service-name must not be empty"))
	}
	if o.Redis.Addr == "" {
		errs = append(errs, fmt.Errorf("redis.addr must not be empty"))
	}
	if o.Telemetry.MetricStaleAge != "" {
		d, err := time.ParseDuration(o.Telemetry.MetricStaleAge)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("telemetry.metric-stale-age must be a positive duration"))
		}
	}
	if o.TimescaleDB.DSN == "" {
		if o.TimescaleDB.Host == "" {
			errs = append(errs, fmt.Errorf("timescaledb.host must not be empty (or set timescaledb.dsn)"))
		}
		if o.TimescaleDB.User == "" {
			errs = append(errs, fmt.Errorf("timescaledb.user must not be empty (or set timescaledb.dsn)"))
		}
		if o.TimescaleDB.DBName == "" {
			errs = append(errs, fmt.Errorf("timescaledb.dbname must not be empty (or set timescaledb.dsn)"))
		}
	}
	if o.TimescaleDB.RetentionDays < 0 {
		errs = append(errs, fmt.Errorf("timescaledb.retention-days must not be negative (got %d)", o.TimescaleDB.RetentionDays))
	}
	if err := authn.ValidateMode(o.Telemetry.Auth.Mode, os.Getenv("APP_ENV")); err != nil {
		errs = append(errs, err)
	}
	if err := o.Telemetry.Auth.IDP.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Telemetry.Auth.Authz.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Telemetry.Auth.Authz.ValidatePolicy(); err != nil {
		errs = append(errs, err)
	}
	if len(o.Kafka.Brokers) == 0 && !authn.IsInsecureEnv(os.Getenv("APP_ENV")) {
		errs = append(errs, fmt.Errorf("kafka.brokers must not be empty outside dev|local|test|ci (APP_ENV=%q)", os.Getenv("APP_ENV")))
	}
	return errs
}
