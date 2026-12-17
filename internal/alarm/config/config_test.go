package config

import (
	"testing"

	"github.com/mushroomyuan/vpp-backend/alarm/domain/model"
	"github.com/mushroomyuan/vpp-backend/alarm/options"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

func TestCreateFromOptions_Defaults(t *testing.T) {
	t.Parallel()
	opts := options.NewOptions()
	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("%v", errs)
	}
	cfg, err := CreateFromOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":8087" || cfg.MetricsAddr != ":9107" {
		t.Fatalf("addrs %+v", cfg)
	}
	if cfg.Authn.Mode != "enforce" || !cfg.Authz.Enabled {
		t.Fatalf("auth should default to enforce, mode=%q authz=%v", cfg.Authn.Mode, cfg.Authz.Enabled)
	}
	if cfg.Rules.DispatchTaskFailed.Severity != model.SeverityCritical {
		t.Fatalf("rules %+v", cfg.Rules)
	}
	if cfg.Kafka.DispatchGroupID != "vpp-alarm-dispatch-events" {
		t.Fatalf("kafka %+v", cfg.Kafka)
	}
	if cfg.Kafka.RetryBackoff != opts.Kafka.RetryBackoff || cfg.Kafka.RetryBackoff != platkafka.DefaultRetryBackoff {
		t.Fatalf("kafka retry-backoff %v", cfg.Kafka.RetryBackoff)
	}
}

func TestCreateFromOptions_SOEWhitelist(t *testing.T) {
	t.Parallel()
	opts := options.NewOptions()
	opts.Alarm.Rules.SOEDiscreteChange.MetricIDs = []string{"electrical.active_power.v1"}
	opts.Alarm.Rules.SOEDiscreteChange.Severity = "info"
	cfg, err := CreateFromOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.SOEDiscreteChange.Severity != model.SeverityInfo {
		t.Fatalf("%+v", cfg.Rules.SOEDiscreteChange)
	}
	if len(cfg.Rules.SOEDiscreteChange.MetricIDs) != 1 {
		t.Fatal(cfg.Rules.SOEDiscreteChange.MetricIDs)
	}
	if cfg.Rules.SOEQualityBad.Severity != model.SeverityCritical || !cfg.Rules.SOERecovery.Enabled {
		t.Fatalf("seed rules %+v", cfg.Rules)
	}
}

func TestCreateFromOptions_RejectsVendorMetricID(t *testing.T) {
	t.Parallel()
	opts := options.NewOptions()
	opts.Alarm.Rules.SOEDiscreteChange.MetricIDs = []string{"switch_pos"}
	if _, err := CreateFromOptions(opts); err == nil {
		t.Fatal("vendor point name must fail rule validation")
	}
}
