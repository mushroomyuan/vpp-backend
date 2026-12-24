package metrics

import "github.com/prometheus/client_golang/prometheus"

// CommandExecution exposes gateway's durable command worker signals.
type CommandExecution struct {
	claimed    prometheus.Counter
	attempts   *prometheus.CounterVec
	retries    prometheus.Counter
	collectors []prometheus.Collector
}

func NewCommandExecution(service string) *CommandExecution {
	if service == "" {
		service = "unknown"
	}
	labels := prometheus.Labels{"service": service}
	m := &CommandExecution{
		claimed: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "gateway_command_execution_claimed_total",
			Help:        "Durable command executions claimed by a worker lease.",
			ConstLabels: labels,
		}),
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "gateway_command_execution_attempt_total",
			Help:        "Durable command execution attempts by outcome: succeeded, rejected, or unknown.",
			ConstLabels: labels,
		}, []string{"result"}),
		retries: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "gateway_command_execution_retry_total",
			Help:        "Unknown command execution outcomes released for a later retry.",
			ConstLabels: labels,
		}),
	}
	m.collectors = []prometheus.Collector{m.claimed, m.attempts, m.retries}
	for _, result := range []string{"succeeded", "rejected", "unknown"} {
		_ = m.attempts.WithLabelValues(result)
	}
	return m
}

func (m *CommandExecution) Collector() prometheus.Collector {
	if m == nil {
		return nil
	}
	return collectorGroup(m.collectors)
}

func (m *CommandExecution) Claimed() {
	if m != nil {
		m.claimed.Inc()
	}
}

func (m *CommandExecution) Attempt(result string) {
	if m != nil {
		m.attempts.WithLabelValues(result).Inc()
	}
}

func (m *CommandExecution) RetryScheduled() {
	if m != nil {
		m.retries.Inc()
	}
}
