package options

import (
	"fmt"
	"os"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
)

// Options holds all configurable parameters for the resource service.
// Fields are populated by viper.Unmarshal via mapstructure tags, mapping
// the YAML hierarchy (e.g. resource.grpc-addr) to nested structs.
type Options struct {
	Resource ResourceOptions `mapstructure:"resource"`
	Tracing  TracingOptions  `mapstructure:"tracing"`
	Database DatabaseOptions `mapstructure:"database"`
	Kafka    KafkaOptions    `mapstructure:"kafka"`
}

type ResourceOptions struct {
	GRPCAddr    string `mapstructure:"grpc-addr"`
	HTTPAddr    string `mapstructure:"http-addr"`
	MetricsAddr string `mapstructure:"metrics-addr"`
	ServiceName string `mapstructure:"service-name"`
	ConsulAddr  string `mapstructure:"consul-addr"`
	// OutboxPollInterval / OutboxBatchSize tune the transactional-outbox relay.
	OutboxPollInterval time.Duration `mapstructure:"outbox-poll-interval"`
	OutboxBatchSize    int           `mapstructure:"outbox-batch-size"`
	Auth               AuthOptions   `mapstructure:"auth"`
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
	// Service is the east-west service surface. Resource does not call out,
	// so only the inbound allowlist is configured.
	Service authn.ServiceConfig `mapstructure:"service"`
	// Authz configures local Casbin PDP + Casdoor policy sync.
	// Enabled automatically when auth.mode is on.
	// The shared YAML shape lives in platform/authz.Options.
	Authz authz.Options `mapstructure:"authz"`
}

type TracingOptions struct {
	Endpoint string `mapstructure:"endpoint"`
	Insecure bool   `mapstructure:"insecure"`
}

// DatabaseOptions holds driver-agnostic database configuration.
//
// Common relational-database fields (Host, Port, User, Password, DBName) are
// explicit for readability and validation. Driver-specific connection
// parameters (e.g. sslmode/TimeZone for Postgres, charset/parseTime for MySQL)
// are placed under Params and interpreted by each concrete infra package.
//
// DSN is an optional escape hatch: if set in the config file, all structured
// fields are ignored and DSN is forwarded to the infrastructure layer as-is.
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

// KafkaOptions configures the resource event publisher.
type KafkaOptions struct {
	Brokers []string `mapstructure:"brokers"`
	Topic   string   `mapstructure:"topic"`

	// AllowAutoTopicCreation lets the broker create the topic on first produce.
	// It stays false unless an environment opts in, so a mistyped topic name
	// fails loudly instead of silently creating a topic nobody consumes.
	AllowAutoTopicCreation bool `mapstructure:"allow-auto-topic-creation"`

	// MaxMessageBytes is the largest single event the producer accepts. Zero
	// means one batch minus framing headroom (~1 MiB - 64 KiB). An event above
	// this limit is a permanent failure: the relay marks it "dropped" and it
	// must be replayed by hand, so keep it no larger than the broker
	// message.max.bytes.
	MaxMessageBytes int `mapstructure:"max-message-bytes"`
}

func NewOptions() *Options {
	return &Options{
		Resource: ResourceOptions{
			Auth:               AuthOptions{Mode: authn.ModeEnforce},
			GRPCAddr:           ":9090",
			HTTPAddr:           ":8080",
			MetricsAddr:        ":9091",
			ServiceName:        "vpp-resource",
			OutboxPollInterval: 1 * time.Second,
			OutboxBatchSize:    100,
		},
		Database: DatabaseOptions{
			Driver:                 "postgres",
			Host:                   "127.0.0.1",
			Port:                   5432,
			User:                   "postgres",
			DBName:                 "resource",
			Params:                 map[string]string{"sslmode": "disable", "TimeZone": "Asia/Shanghai"},
			MaxOpenConns:           50,
			MaxIdleConns:           10,
			ConnMaxLifetimeSeconds: 1800,
			ConnMaxIdleTimeSeconds: 300,
		},
		Kafka: KafkaOptions{
			Topic: resEvent.TopicResourceEvents,
		},
	}
}

func (o *Options) Validate() []error {
	var errs []error
	if o.Resource.GRPCAddr == "" {
		errs = append(errs, fmt.Errorf("resource.grpc-addr must not be empty"))
	}
	if o.Resource.HTTPAddr == "" {
		errs = append(errs, fmt.Errorf("resource.http-addr must not be empty"))
	}
	if o.Resource.ServiceName == "" {
		errs = append(errs, fmt.Errorf("resource.service-name must not be empty"))
	}
	if o.Database.Driver == "" {
		errs = append(errs, fmt.Errorf("database.driver must not be empty"))
	}
	// When DSN is explicitly set, structured fields are not required.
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
	if err := authn.ValidateMode(o.Resource.Auth.Mode, os.Getenv("APP_ENV")); err != nil {
		errs = append(errs, err)
	}
	if err := o.Resource.Auth.IDP.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Resource.Auth.Service.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Resource.Auth.Authz.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Resource.Auth.Authz.ValidatePolicy(); err != nil {
		errs = append(errs, err)
	}
	if o.Kafka.MaxMessageBytes < 0 {
		errs = append(errs, fmt.Errorf("kafka.max-message-bytes must not be negative (got %d)", o.Kafka.MaxMessageBytes))
	}
	// Events are the integration contract with downstream consumers (gateway
	// lifecycle sync). Outside dev|local|test|ci an unconfigured broker would leave
	// every event pending forever, so refuse to start instead of running a service
	// that silently accumulates an undeliverable outbox.
	if len(o.Kafka.Brokers) == 0 && !authn.IsInsecureEnv(os.Getenv("APP_ENV")) {
		errs = append(errs, fmt.Errorf("kafka.brokers must not be empty outside dev|local|test|ci (APP_ENV=%q)", os.Getenv("APP_ENV")))
	}
	return errs
}
