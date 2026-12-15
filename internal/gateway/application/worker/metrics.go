package worker

import "time"

// Metrics is the mapping reconciler's observability surface. It is implemented
// by the Prometheus adapter and replaced by a no-op when metrics are not wired
// (unit tests), so the worker never depends on a concrete metrics backend.
type Metrics interface {
	// Checked counts mappings whose CU state was successfully read this cycle.
	Checked(n int)
	// Drift counts mappings found inconsistent with the resource catalog.
	Drift(n int)
	// Skipped counts checks abandoned because a dependency failed. Skipped is
	// never allowed to disable a mapping.
	Skipped(n int)
	// ObserveDuration records how long one reconcile cycle took.
	ObserveDuration(d time.Duration)
	// MarkSuccess records the completion time of a cycle that had no skips.
	MarkSuccess(at time.Time)
}

// noopMetrics is used when the reconciler is constructed without a backend.
type noopMetrics struct{}

func (noopMetrics) Checked(int)                   {}
func (noopMetrics) Drift(int)                     {}
func (noopMetrics) Skipped(int)                   {}
func (noopMetrics) ObserveDuration(time.Duration) {}
func (noopMetrics) MarkSuccess(time.Time)         {}
