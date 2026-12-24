package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type CommandOutbox struct {
	claimed    prometheus.Counter
	published  prometheus.Counter
	dropped    prometheus.Counter
	failed     prometheus.Counter
	pending    prometheus.Gauge
	oldestAge  prometheus.Gauge
	collectors []prometheus.Collector
}

func NewCommandOutbox(service string) *CommandOutbox {
	if service == "" {
		service = "unknown"
	}
	labels := prometheus.Labels{"service": service}
	m := &CommandOutbox{
		claimed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "app_outbox_claimed_total", Help: "Command outbox rows claimed by the relay.", ConstLabels: labels,
		}),
		published: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "app_outbox_published_total", Help: "Command outbox rows acknowledged and marked published.", ConstLabels: labels,
		}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "app_outbox_dropped_total", Help: "Command outbox rows permanently dropped.", ConstLabels: labels,
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "app_outbox_publish_failed_total", Help: "Command outbox rows rescheduled after publish failures.", ConstLabels: labels,
		}),
		pending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "app_outbox_pending_rows", Help: "Command outbox rows pending or publishing.", ConstLabels: labels,
		}),
		oldestAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "app_outbox_oldest_pending_age_seconds", Help: "Age of the oldest undelivered command outbox row.", ConstLabels: labels,
		}),
	}
	m.collectors = []prometheus.Collector{m.claimed, m.published, m.dropped, m.failed, m.pending, m.oldestAge}
	return m
}

func (m *CommandOutbox) Collector() prometheus.Collector {
	if m == nil {
		return nil
	}
	return collectorGroup(m.collectors)
}

func (m *CommandOutbox) Claimed(n int) {
	if m != nil {
		addCounter(m.claimed, n)
	}
}
func (m *CommandOutbox) Published(n int) {
	if m != nil {
		addCounter(m.published, n)
	}
}
func (m *CommandOutbox) Dropped(n int) {
	if m != nil {
		addCounter(m.dropped, n)
	}
}
func (m *CommandOutbox) Failed(n int) {
	if m != nil {
		addCounter(m.failed, n)
	}
}
func (m *CommandOutbox) SetBacklog(pending int64, oldestAge time.Duration) {
	if m == nil {
		return
	}
	m.pending.Set(float64(pending))
	m.oldestAge.Set(oldestAge.Seconds())
}
