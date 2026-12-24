// Package metrics holds dispatch-specific Prometheus instruments.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// Known label values are pre-initialised so dashboards can see zero series.
var (
	dispatchAttemptResults = []string{"accepted", "rejected", "unknown"}
	reconcileResults       = []string{"succeeded", "failed", "accepted", "executing", "not_found", "inconsistent", "query_error"}
	abandonResults         = []string{"tombstone", "active", "terminal", "error"}
)

// Metrics implements application/port.DispatchMetrics. All methods are
// nil-receiver safe.
type Metrics struct {
	dispatchAttempts *prometheus.CounterVec
	reconciles       *prometheus.CounterVec
	retries          prometheus.Counter
	executionOverdue prometheus.Counter
	abandons         *prometheus.CounterVec
	collectors       []prometheus.Collector
}

func New() *Metrics {
	m := &Metrics{
		dispatchAttempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "dispatch_command_dispatch_attempt_total",
			Help: "Synchronous ExecuteCommand outcomes: accepted (gateway recorded the command), rejected (definitive business refusal), or unknown (outcome to be reconciled by GetCommandStatus).",
		}, []string{"result"}),
		reconciles: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "dispatch_command_reconcile_total",
			Help: "Command status reconciliation results. query_error does not change state; inconsistent means gateway reported NOT_FOUND for a command dispatch already considered accepted.",
		}, []string{"result"}),
		retries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "dispatch_command_retry_total",
			Help: "Re-dispatch attempts made only after gateway definitively reported NOT_FOUND for the current attempt (same commandID).",
		}),
		executionOverdue: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "dispatch_command_execution_overdue_total",
			Help: "Accepted commands whose first reconciliation observed them waiting longer than execution-wait-limit. Observability only: never auto-fails or re-dispatches.",
		}),
		abandons: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "dispatch_command_abandon_total",
			Help: "Gateway negative-confirmation outcomes before dispatch may fail a command: tombstone, active, terminal, or error.",
		}, []string{"result"}),
	}
	m.collectors = []prometheus.Collector{
		m.dispatchAttempts, m.reconciles, m.retries, m.executionOverdue, m.abandons,
	}
	for _, r := range dispatchAttemptResults {
		_ = m.dispatchAttempts.WithLabelValues(r)
	}
	for _, r := range reconcileResults {
		_ = m.reconciles.WithLabelValues(r)
	}
	for _, r := range abandonResults {
		_ = m.abandons.WithLabelValues(r)
	}
	return m
}

// Collector exposes all dispatch instruments on the shared /metrics endpoint.
func (m *Metrics) Collector() prometheus.Collector {
	if m == nil {
		return collectorGroup(nil)
	}
	return collectorGroup(m.collectors)
}

func (m *Metrics) DispatchAttempt(result string) {
	if m == nil {
		return
	}
	m.dispatchAttempts.WithLabelValues(result).Inc()
}

func (m *Metrics) Reconcile(result string) {
	if m == nil {
		return
	}
	m.reconciles.WithLabelValues(result).Inc()
}

func (m *Metrics) DispatchRetry() {
	if m == nil {
		return
	}
	m.retries.Inc()
}

func (m *Metrics) ExecutionOverdue() {
	if m == nil {
		return
	}
	m.executionOverdue.Inc()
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

func (m *Metrics) Abandon(result string) {
	if m == nil {
		return
	}
	m.abandons.WithLabelValues(result).Inc()
}
