// Package metrics exposes the OutboxRelay's Prometheus instruments. It lives in
// the adapter layer so the application layer only depends on worker.Metrics.
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics is the Prometheus implementation of worker.Metrics. A nil receiver is
// safe, so a deployment without metrics never panics.
type Metrics struct {
	service    string
	claimed    prometheus.Counter
	published  prometheus.Counter
	dropped    prometheus.Counter
	failed     prometheus.Counter
	pending    prometheus.Gauge
	oldestAge  prometheus.Gauge
	collectors []prometheus.Collector
}

// New builds the outbox instruments labelled with the owning service name.
func New(service string) *Metrics {
	if service == "" {
		service = "unknown"
	}
	labels := prometheus.Labels{"service": service}

	m := &Metrics{
		service: service,
		claimed: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_outbox_claimed_total",
			Help:        "Outbox rows claimed by the relay.",
			ConstLabels: labels,
		}),
		published: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_outbox_published_total",
			Help:        "Outbox rows acknowledged by the event broker and marked published.",
			ConstLabels: labels,
		}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_outbox_dropped_total",
			Help:        "Outbox rows moved to the terminal dropped state because they can never be published.",
			ConstLabels: labels,
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_outbox_publish_failed_total",
			Help:        "Outbox rows whose publish failed transiently and were rescheduled.",
			ConstLabels: labels,
		}),
		pending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "app_outbox_pending_rows",
			Help:        "Rows still pending in the outbox (undelivered events).",
			ConstLabels: labels,
		}),
		oldestAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "app_outbox_oldest_pending_age_seconds",
			Help:        "Age of the oldest pending outbox row in seconds; grows while events cannot be delivered.",
			ConstLabels: labels,
		}),
	}
	m.collectors = []prometheus.Collector{m.claimed, m.published, m.dropped, m.failed, m.pending, m.oldestAge}
	return m
}

// Collector returns a single prometheus.Collector exposing all outbox metrics.
func (m *Metrics) Collector() prometheus.Collector {
	if m == nil {
		return nil
	}
	return collectorGroup(m.collectors)
}

func (m *Metrics) Claimed(n int) {
	if m == nil {
		return
	}
	m.add(m.claimed, n)
}

func (m *Metrics) Published(n int) {
	if m == nil {
		return
	}
	m.add(m.published, n)
}

func (m *Metrics) Dropped(n int) {
	if m == nil {
		return
	}
	m.add(m.dropped, n)
}

func (m *Metrics) Failed(n int) {
	if m == nil {
		return
	}
	m.add(m.failed, n)
}

func (m *Metrics) SetBacklog(pending int64, oldestAge time.Duration) {
	if m == nil {
		return
	}
	m.pending.Set(float64(pending))
	m.oldestAge.Set(oldestAge.Seconds())
}

func (m *Metrics) add(counter prometheus.Counter, n int) {
	if m == nil || n <= 0 {
		return
	}
	counter.Add(float64(n))
}

type collectorGroup []prometheus.Collector

func (g collectorGroup) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range g {
		c.Describe(ch)
	}
}

func (g collectorGroup) Collect(ch chan<- prometheus.Metric) {
	for _, c := range g {
		c.Collect(ch)
	}
}
