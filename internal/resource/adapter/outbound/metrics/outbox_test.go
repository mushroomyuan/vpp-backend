package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestCollectorExposesOutboxMetrics(t *testing.T) {
	m := New("vpp-resource")
	m.Claimed(3)
	m.Published(2)
	m.Dropped(1)
	m.Failed(4)
	m.SetBacklog(7, 90*time.Second)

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
		for _, metric := range family.GetMetric() {
			switch family.GetName() {
			case "app_outbox_claimed_total":
				got["claimed"] = metric.GetCounter().GetValue()
			case "app_outbox_published_total":
				got["published"] = metric.GetCounter().GetValue()
			case "app_outbox_dropped_total":
				got["dropped"] = metric.GetCounter().GetValue()
			case "app_outbox_publish_failed_total":
				got["failed"] = metric.GetCounter().GetValue()
			case "app_outbox_pending_rows":
				got["pending"] = metric.GetGauge().GetValue()
			case "app_outbox_oldest_pending_age_seconds":
				got["age"] = metric.GetGauge().GetValue()
			}
		}
	}

	want := map[string]float64{
		"claimed": 3, "published": 2, "dropped": 1, "failed": 4,
		"pending": 7, "age": 90,
	}
	for name, value := range want {
		if got[name] != value {
			t.Fatalf("%s=%v, want %v (all: %v)", name, got[name], value, got)
		}
	}

	// Every family carries the owning service label.
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "app_outbox_") {
			continue
		}
		metric := family.GetMetric()[0]
		found := false
		for _, label := range metric.GetLabel() {
			if label.GetName() == "service" && label.GetValue() == "vpp-resource" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s is missing the service label", family.GetName())
		}
	}
}

func TestNilMetricsIsSafe(t *testing.T) {
	var m *Metrics

	m.Claimed(1)
	m.Published(1)
	m.Dropped(1)
	m.Failed(1)
	m.SetBacklog(1, time.Second)

	if m.Collector() != nil {
		t.Fatal("nil metrics must not expose a collector")
	}
}
