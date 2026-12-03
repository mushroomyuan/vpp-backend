package config

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/alarm/domain/model"
	"github.com/mushroomyuan/vpp-backend/alarm/domain/service"
	"github.com/mushroomyuan/vpp-backend/alarm/options"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
)

// Config is the application-level configuration passed through the wiring layer.
type Config struct {
	HTTPAddr    string
	MetricsAddr string
	ServiceName string

	TelemetryEndpoint string
	TelemetryInsecure bool

	Kafka KafkaConfig
	Rules service.Rules

	TrustProxyHeaders bool
	// Authn wires service-side user JWT verification; resolved from the
	// shared options shape by authn.Resolve. Alarm has no gRPC ingress
	// (events arrive via Kafka), so there is no east-west allowlist.
	Authn authn.Resolved
	// Authz wires platform/authz; resolved from the shared options shape by
	// authz.Resolve.
	Authz authz.Resolved
}

type KafkaConfig struct {
	Brokers         []string
	DispatchTopic   string
	SOETopic        string
	DispatchGroupID string
	SOEGroupID      string
}

func CreateFromOptions(opts *options.Options) (*Config, error) {
	a := opts.Alarm.Auth

	rules := rulesFromOptions(opts.Alarm.Rules)
	if err := rules.Validate(); err != nil {
		return nil, err
	}

	authnResolved := authn.Resolve(authn.Options{
		Mode: a.Mode,
		JWT:  a.JWT,
	})
	authEnabled := a.TrustProxyHeaders || authnResolved.Enabled()

	return &Config{
		HTTPAddr:          opts.Alarm.HTTPAddr,
		MetricsAddr:       opts.Alarm.MetricsAddr,
		ServiceName:       opts.Alarm.ServiceName,
		TelemetryEndpoint: opts.Tracing.Endpoint,
		TelemetryInsecure: opts.Tracing.Insecure,
		Kafka: KafkaConfig{
			Brokers:         opts.Kafka.Brokers,
			DispatchTopic:   opts.Kafka.DispatchTopic,
			SOETopic:        opts.Kafka.SOETopic,
			DispatchGroupID: opts.Kafka.DispatchGroupID,
			SOEGroupID:      opts.Kafka.SOEGroupID,
		},
		Rules:             rules,
		TrustProxyHeaders: a.TrustProxyHeaders,
		Authn:             authnResolved,
		Authz: authz.Resolve(a.Authz, authz.ResolveParams{
			TrustProxyHeaders:   authEnabled,
			ServiceName:         opts.Alarm.ServiceName,
			DefaultHealthyAfter: 5 * time.Minute,
			DefaultStaleAfter:   30 * time.Minute,
		}),
	}, nil
}

func rulesFromOptions(o options.RulesOptions) service.Rules {
	r := service.DefaultRules()
	r.DispatchTaskFailed.Enabled = o.DispatchTaskFailed.Enabled
	if sev, err := model.ParseSeverity(o.DispatchTaskFailed.Severity); err == nil {
		r.DispatchTaskFailed.Severity = sev
	}
	r.SOEDiscreteChange = applySOERule(r.SOEDiscreteChange, o.SOEDiscreteChange)
	r.SOEQualityBad = applySOERule(r.SOEQualityBad, o.SOEQualityBad)
	r.SOEQualityUncertain = applySOERule(r.SOEQualityUncertain, o.SOEQualityUncertain)
	r.SOEMetricStale = applySOERule(r.SOEMetricStale, o.SOEMetricStale)
	r.SOERecovery = applySOERule(r.SOERecovery, o.SOERecovery)
	return r
}

func applySOERule(base service.SOERule, o options.SOERuleOptions) service.SOERule {
	base.Enabled = o.Enabled
	if sev, err := model.ParseSeverity(o.Severity); err == nil {
		base.Severity = sev
	}
	base.MetricIDs = o.MetricIDs
	return base
}
