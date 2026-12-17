package options

import (
	"fmt"
	"os"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

// Options holds all configurable parameters for the alarm service.
type Options struct {
	Alarm    AlarmOptions    `mapstructure:"alarm"`
	Tracing  TracingOptions  `mapstructure:"tracing"`
	Database DatabaseOptions `mapstructure:"database"`
	Kafka    KafkaOptions    `mapstructure:"kafka"`
}

type AlarmOptions struct {
	HTTPAddr    string `mapstructure:"http-addr"`
	MetricsAddr string `mapstructure:"metrics-addr"`
	ServiceName string `mapstructure:"service-name"`

	Auth  AuthOptions  `mapstructure:"auth"`
	Rules RulesOptions `mapstructure:"rules"`
}

type AuthOptions struct {
	// Mode is enforce|off. off disables authentication and authorization
	// and is only valid in dev/test.
	Mode authn.Mode `mapstructure:"mode"`
	// IDP is the shared identity-provider trust root used to verify tokens.
	IDP authn.IDPConfig `mapstructure:"idp"`
	// User constrains northbound user tokens.
	User authn.UserConfig `mapstructure:"user"`
	// The shared YAML shape lives in platform/authz.Options.
	Authz authz.Options `mapstructure:"authz"`
}

type RulesOptions struct {
	DispatchTaskFailed  RuleOptions    `mapstructure:"dispatch-task-failed"`
	SOEDiscreteChange   SOERuleOptions `mapstructure:"soe-discrete-change"`
	SOEQualityBad       SOERuleOptions `mapstructure:"soe-quality-bad"`
	SOEQualityUncertain SOERuleOptions `mapstructure:"soe-quality-uncertain"`
	SOEMetricStale      SOERuleOptions `mapstructure:"soe-metric-stale"`
	SOERecovery         SOERuleOptions `mapstructure:"soe-recovery"`
}

type RuleOptions struct {
	Enabled  bool   `mapstructure:"enabled"`
	Severity string `mapstructure:"severity"`
}

type SOERuleOptions struct {
	Enabled   bool     `mapstructure:"enabled"`
	Severity  string   `mapstructure:"severity"`
	MetricIDs []string `mapstructure:"metric-ids"`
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

// KafkaOptions: brokers empty → consumers are no-op.
type KafkaOptions struct {
	Brokers         []string `mapstructure:"brokers"`
	DispatchTopic   string   `mapstructure:"dispatch-topic"`
	SOETopic        string   `mapstructure:"soe-topic"`
	DispatchGroupID string   `mapstructure:"dispatch-group-id"`
	SOEGroupID      string   `mapstructure:"soe-group-id"`
	// RetryBackoff is the wait before a consumer retries the same message or a
	// failed fetch. Defaults to the platform value (2s) and must be positive.
	RetryBackoff time.Duration `mapstructure:"retry-backoff"`
}

func NewOptions() *Options {
	return &Options{
		Alarm: AlarmOptions{
			Auth:        AuthOptions{Mode: authn.ModeEnforce},
			HTTPAddr:    ":8087",
			MetricsAddr: ":9107",
			ServiceName: "alarm",
			Rules: RulesOptions{
				DispatchTaskFailed:  RuleOptions{Enabled: true, Severity: "critical"},
				SOEDiscreteChange:   SOERuleOptions{Enabled: true, Severity: "warning"},
				SOEQualityBad:       SOERuleOptions{Enabled: true, Severity: "critical"},
				SOEQualityUncertain: SOERuleOptions{Enabled: true, Severity: "warning"},
				SOEMetricStale:      SOERuleOptions{Enabled: true, Severity: "warning"},
				SOERecovery:         SOERuleOptions{Enabled: true, Severity: "info"},
			},
		},
		Database: DatabaseOptions{
			Driver: "postgres",
			Host:   "127.0.0.1",
			Port:   5432,
			User:   "postgres",
			DBName: "alarm",
			Params: map[string]string{
				"sslmode":  "disable",
				"TimeZone": "Asia/Shanghai",
			},
			MaxOpenConns:           20,
			MaxIdleConns:           5,
			ConnMaxLifetimeSeconds: 1800,
			ConnMaxIdleTimeSeconds: 300,
		},
		Kafka: KafkaOptions{
			DispatchTopic:   "vpp.dispatch.events",
			SOETopic:        "vpp.soe.events",
			DispatchGroupID: "vpp-alarm-dispatch-events",
			SOEGroupID:      "vpp-alarm-soe-events",
			RetryBackoff:    platkafka.DefaultRetryBackoff,
		},
	}
}

func (o *Options) Validate() []error {
	var errs []error
	if o.Alarm.HTTPAddr == "" {
		errs = append(errs, fmt.Errorf("alarm.http-addr must not be empty"))
	}
	if o.Alarm.ServiceName == "" {
		errs = append(errs, fmt.Errorf("alarm.service-name must not be empty"))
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
	if err := authn.ValidateMode(o.Alarm.Auth.Mode, os.Getenv("APP_ENV")); err != nil {
		errs = append(errs, err)
	}
	if err := o.Alarm.Auth.IDP.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Alarm.Auth.Authz.ValidateDurations(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Alarm.Auth.Authz.ValidatePolicy(); err != nil {
		errs = append(errs, err)
	}
	if o.Kafka.RetryBackoff <= 0 {
		errs = append(errs, fmt.Errorf("kafka.retry-backoff must be positive"))
	}
	return errs
}
