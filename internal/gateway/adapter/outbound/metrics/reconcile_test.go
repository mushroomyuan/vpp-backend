package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestReconcileCollectorExposesMetrics(t *testing.T) {
	m := NewReconcile("vpp-gateway")
	m.Checked(3)
	m.Drift(2)
	m.Skipped(1)
	m.ObserveDuration(250 * time.Millisecond)
	m.MarkSuccess(time.Unix(1_700_000_000, 0))

	reg := prometheus.NewRegistry()
	if err := reg.Register(m.Collector()); err != nil {
		t.Fatalf("register: %v", err)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}

	got := map[string]float64{}
	for _, family := range families {
		switch family.GetName() {
		case "app_mapping_reconcile_checked_total":
			got["checked"] = family.GetMetric()[0].GetCounter().GetValue()
		case "app_mapping_reconcile_drift_total":
			got["drift"] = family.GetMetric()[0].GetCounter().GetValue()
		case "app_mapping_reconcile_skipped_total":
			got["skipped"] = family.GetMetric()[0].GetCounter().GetValue()
		case "app_mapping_reconcile_last_success_timestamp_seconds":
			got["last_ok"] = family.GetMetric()[0].GetGauge().GetValue()
		}
	}

	if got["checked"] != 3 || got["drift"] != 2 || got["skipped"] != 1 {
		t.Fatalf("counters = %v", got)
	}
	if got["last_ok"] != 1_700_000_000 {
		t.Fatalf("last success = %v", got["last_ok"])
	}
}

func TestNilReconcileMetricsIsSafe(t *testing.T) {
	var m *Reconcile

	m.Checked(1)
	m.Drift(1)
	m.Skipped(1)
	m.ObserveDuration(time.Second)
	m.MarkSuccess(time.Now())

	if m.Collector() != nil {
		t.Fatal("nil metrics must not expose a collector")
	}
}
