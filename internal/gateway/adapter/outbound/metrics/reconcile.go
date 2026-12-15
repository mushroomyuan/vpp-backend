// Package metrics exposes the mapping reconciler's Prometheus instruments.
// It lives in the adapter layer so the application layer only depends on
// worker.Metrics.
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Reconcile is the Prometheus implementation of worker.Metrics. A nil receiver
// is safe, so a deployment without metrics never panics.
type Reconcile struct {
	service    string
	checked    prometheus.Counter
	drift      prometheus.Counter
	skipped    prometheus.Counter
	lastOK     prometheus.Gauge
	duration   prometheus.Histogram
	collectors []prometheus.Collector
}

// NewReconcile builds the reconciler instruments labelled with the service name.
func NewReconcile(service string) *Reconcile {
	if service == "" {
		service = "unknown"
	}
	labels := prometheus.Labels{"service": service}

	m := &Reconcile{
		service: service,
		checked: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_mapping_reconcile_checked_total",
			Help:        "DeviceMappings whose CU state was checked against the resource catalog.",
			ConstLabels: labels,
		}),
		drift: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_mapping_reconcile_drift_total",
			Help:        "DeviceMappings found inconsistent with the resource catalog and disabled.",
			ConstLabels: labels,
		}),
		skipped: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "app_mapping_reconcile_skipped_total",
			Help:        "Mapping reconcile checks abandoned because a dependency failed.",
			ConstLabels: labels,
		}),
		lastOK: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "app_mapping_reconcile_last_success_timestamp_seconds",
			Help:        "Unix time of the last reconcile sweep that had no skipped checks.",
			ConstLabels: labels,
		}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:        "app_mapping_reconcile_duration_seconds",
			Help:        "Duration of one reconcile sweep.",
			ConstLabels: labels,
			Buckets:     []float64{0.001, 0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60},
		}),
	}
	m.collectors = []prometheus.Collector{m.checked, m.drift, m.skipped, m.lastOK, m.duration}
	return m
}

// Collector returns a single prometheus.Collector exposing all reconciler metrics.
func (m *Reconcile) Collector() prometheus.Collector {
	if m == nil {
		return nil
	}
	return collectorGroup(m.collectors)
}

func (m *Reconcile) Checked(n int) {
	if m == nil {
		return
	}
	addCounter(m.checked, n)
}

func (m *Reconcile) Drift(n int) {
	if m == nil {
		return
	}
	addCounter(m.drift, n)
}

func (m *Reconcile) Skipped(n int) {
	if m == nil {
		return
	}
	addCounter(m.skipped, n)
}

func (m *Reconcile) ObserveDuration(d time.Duration) {
	if m == nil {
		return
	}
	m.duration.Observe(d.Seconds())
}

func (m *Reconcile) MarkSuccess(at time.Time) {
	if m == nil {
		return
	}
	m.lastOK.Set(float64(at.Unix()))
}

func addCounter(counter prometheus.Counter, n int) {
	if n <= 0 {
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
