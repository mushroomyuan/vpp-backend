package port

// DispatchMetrics is the optional observability hook for the command dispatch
// and reconciliation paths. Implementations must be safe to call on a nil
// receiver (the application passes nil when metrics are disabled).
type DispatchMetrics interface {
	// DispatchAttempt counts synchronous ExecuteCommand outcomes:
	// accepted | rejected | unknown.
	DispatchAttempt(result string)
	// Reconcile counts status reconciliation outcomes, e.g. succeeded | failed |
	// accepted | executing | not_found | inconsistent | query_error.
	Reconcile(result string)
	// DispatchRetry counts confirmed-not-accepted retries (gateway NOT_FOUND).
	DispatchRetry()
	// ExecutionOverdue counts commands that first crossed execution-wait-limit.
	ExecutionOverdue()
	// Abandon counts gateway AbandonUnacceptedCommand outcomes: tombstone, active, terminal, error.
	Abandon(result string)
}
