package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestCommandOutboxCollector(t *testing.T) {
	metrics := NewCommandOutbox("gateway")
	metrics.Claimed(3)
	metrics.Published(2)
	metrics.Dropped(1)
	metrics.Failed(4)
	metrics.SetBacklog(7, 90*time.Second)
	registry := prometheus.NewRegistry()
	if err := registry.Register(metrics.Collector()); err != nil {
		t.Fatal(err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 6 {
		t.Fatalf("metric families=%d, want 6", len(families))
	}
	for _, family := range families {
		metric := family.GetMetric()[0]
		labels := metric.GetLabel()
		if len(labels) != 1 || labels[0].GetName() != "service" || labels[0].GetValue() != "gateway" {
			t.Fatalf("%s labels=%v", family.GetName(), labels)
		}
	}
}

func TestNilCommandOutboxMetrics(t *testing.T) {
	var metrics *CommandOutbox
	metrics.Claimed(1)
	metrics.Published(1)
	metrics.Dropped(1)
	metrics.Failed(1)
	metrics.SetBacklog(1, time.Second)
	if metrics.Collector() != nil {
		t.Fatal("nil metrics exposed a collector")
	}
}
