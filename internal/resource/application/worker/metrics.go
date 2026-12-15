package worker

import "time"

// Metrics is the OutboxRelay's observability surface. It is implemented by the
// Prometheus adapter and replaced by a no-op when metrics are not wired (unit
// tests), so the relay never depends on a concrete metrics backend.
//
// The backlog gauges are what make an undelivered outbox visible: with no broker
// configured, or during a Kafka outage, Pending grows and OldestPendingAge does
// too, which is alertable; silently marking rows published is not.
type Metrics interface {
	// Claimed counts rows claimed in one relay tick.
	Claimed(n int)
	// Published counts rows the broker acknowledged.
	Published(n int)
	// Dropped counts rows moved to the terminal 'dropped' state.
	Dropped(n int)
	// Failed counts rows that will be retried (transient publish failures).
	Failed(n int)
	// SetBacklog reports the undelivered tail: pending rows and how long the
	// oldest pending row has been waiting.
	SetBacklog(pending int64, oldestAge time.Duration)
}

// noopMetrics is used when the relay is constructed without a metrics backend.
type noopMetrics struct{}

func (noopMetrics) Claimed(int)                     {}
func (noopMetrics) Published(int)                   {}
func (noopMetrics) Dropped(int)                     {}
func (noopMetrics) Failed(int)                      {}
func (noopMetrics) SetBacklog(int64, time.Duration) {}
