package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ControlCommand represents a single atomic device control instruction.
//
// Its ID (UUID v7, assigned by the Application layer via platform/idgen) is the
// correlation key used for:
//   - Gateway-side idempotency (duplicate protection)
//   - Kafka event callbacks (CommandCompletedPayload.CommandID)
//   - Full-chain tracing (OpenTelemetry baggage)
//
// Protocol details (register address, external system, external device ID) are
// intentionally absent; those live in the Gateway service's DeviceMapping.
// Dispatch only knows CUCode and PointKey.
//
// Status is an orchestration projection of the gateway command record:
//
//	pending → dispatching → sending → succeeded | failed
//
// Dispatching means the dispatch intent is persisted and the ExecuteCommand
// attempt is unconfirmed; sending means gateway confirmed acceptance and we are
// waiting for a terminal result. Terminal gateway results (event or status
// query) may be applied to any non-terminal command.
type ControlCommand struct {
	ID       string // UUID v7, globally unique
	ActionID string
	TenantID string

	CUCode string
	// PointKey is the gateway ExecuteCommandRequest.point_key wire field.
	// It carries a canonical MetricID. Gateway inverse-converts it to the
	// device external address before the command leaves the platform.
	PointKey string

	Value CommandValue

	Status     CommandStatus
	RetryCount int
	MaxRetries int           // max number of re-dispatch attempts after a confirmed non-acceptance
	Timeout    time.Duration // acceptance wait budget for one ExecuteCommand attempt

	SentAt     *time.Time // start of the current dispatch attempt (intent persisted)
	DeadlineAt *time.Time // next time the scanner should reconcile this command
	AcceptedAt *time.Time // first time gateway acceptance was confirmed
	FinishedAt *time.Time
	// ExecutionWaitExceededAt records the first reconcile that observed an
	// accepted command waiting longer than the configured execution-wait-limit.
	// It is informational only: exceeding the limit never fails the command.
	ExecutionWaitExceededAt *time.Time

	Result *CommandResult
}

// BeginDispatch transitions the command from Pending to Dispatching and records
// the attempt start and its acceptance-wait budget. Callers must persist the
// returned state before invoking gateway.ExecuteCommand so an early terminal
// event can always find a non-Pending command.
func (c *ControlCommand) BeginDispatch(now time.Time) error {
	if c.Status != CommandStatusPending {
		return fmt.Errorf("%w: command %s cannot begin dispatch from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	deadline := now.Add(c.Timeout)
	c.Status = CommandStatusDispatching
	c.SentAt = &now
	c.DeadlineAt = &deadline
	c.AcceptedAt = nil
	c.FinishedAt = nil
	c.Result = nil
	c.ExecutionWaitExceededAt = nil
	return nil
}

// MarkAccepted records that gateway confirmed acceptance of the current
// dispatch attempt. The command becomes Sending and waits for a terminal result.
// nextCheck is the next time the reconciler should query its state.
func (c *ControlCommand) MarkAccepted(acceptedAt, nextCheck time.Time) error {
	if c.Status != CommandStatusDispatching {
		return fmt.Errorf("%w: command %s cannot be accepted from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	c.Status = CommandStatusSending
	c.AcceptedAt = &acceptedAt
	c.DeadlineAt = &nextCheck
	return nil
}

// ScheduleReconcile sets the next reconciliation time for an in-flight
// (dispatching or sending) command.
func (c *ControlCommand) ScheduleReconcile(at time.Time) error {
	if c.Status != CommandStatusDispatching && c.Status != CommandStatusSending {
		return fmt.Errorf("%w: command %s cannot be scheduled from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	c.DeadlineAt = &at
	return nil
}

// MarkExecutionWaitExceeded records the first observation of an accepted
// command waiting longer than the configured limit. It returns true only on the
// first call; it never changes the command status.
func (c *ControlCommand) MarkExecutionWaitExceeded(at time.Time) bool {
	if c.Status != CommandStatusSending || c.ExecutionWaitExceededAt != nil {
		return false
	}
	c.ExecutionWaitExceededAt = &at
	return true
}

// MarkSucceeded transitions a non-terminal command to Succeeded. A terminal
// result reported by gateway may supersede a Pending/Dispatching/Sending local
// state (for example when the Kafka event wins the race with the synchronous
// ExecuteCommand response).
func (c *ControlCommand) MarkSucceeded(result *CommandResult) error {
	if c.IsTerminal() {
		return fmt.Errorf("%w: command %s cannot succeed from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	now := time.Now()
	c.Status = CommandStatusSucceeded
	c.FinishedAt = &now
	c.Result = result
	return nil
}

// MarkFailed transitions a non-terminal command to Failed.
func (c *ControlCommand) MarkFailed(result *CommandResult) error {
	if c.IsTerminal() {
		return fmt.Errorf("%w: command %s cannot fail from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	now := time.Now()
	c.Status = CommandStatusFailed
	c.FinishedAt = &now
	c.Result = result
	return nil
}

// PrepareRetry resets a Dispatching command to Pending after gateway has
// definitively reported that it has no record for this commandID. The caller
// must check CanRetry first; RetryCount is incremented here. Attempt markers are
// cleared so the next attempt is distinguishable by the attempt guard.
func (c *ControlCommand) PrepareRetry() error {
	if c.Status != CommandStatusDispatching {
		return fmt.Errorf("%w: command %s cannot be retried from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	if !c.CanRetry() {
		return fmt.Errorf("%w: command %s has no retry budget left", ErrInvalidTransition, c.ID)
	}
	c.RetryCount++
	c.Status = CommandStatusPending
	c.SentAt = nil
	c.DeadlineAt = nil
	c.AcceptedAt = nil
	c.FinishedAt = nil
	c.ExecutionWaitExceededAt = nil
	c.Result = nil
	return nil
}

// Cancel transitions a Pending command to Cancelled.
// Used by the circuit-breaker path (applyCircuitBreaker) and by an externally
// requested cancellation (Dispatcher.Cancel) in the Dispatcher service.
func (c *ControlCommand) Cancel() error {
	if c.Status != CommandStatusPending {
		return fmt.Errorf("%w: command %s cannot be cancelled from %q", ErrInvalidTransition, c.ID, c.Status)
	}
	c.Status = CommandStatusCancelled
	return nil
}

// CanRetry reports whether the command has remaining re-dispatch attempts after
// a confirmed non-acceptance by gateway.
func (c *ControlCommand) CanRetry() bool {
	return c.RetryCount < c.MaxRetries
}

// IsTerminal reports whether the command is in a final state (no further transitions possible).
func (c *ControlCommand) IsTerminal() bool {
	switch c.Status {
	case CommandStatusSucceeded, CommandStatusFailed, CommandStatusCancelled:
		return true
	}
	return false
}

// Validate returns an error if the command is structurally invalid or missing required fields.
func (c *ControlCommand) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return errors.New("dispatch: command id is required")
	}
	if strings.TrimSpace(c.TenantID) == "" {
		return errors.New("dispatch: command tenant_id is required")
	}
	if strings.TrimSpace(c.CUCode) == "" {
		return errors.New("dispatch: command cu_code is required")
	}
	if strings.TrimSpace(c.PointKey) == "" {
		return errors.New("dispatch: command point_key is required")
	}
	if err := c.Value.Validate(); err != nil {
		return fmt.Errorf("dispatch: invalid command value: %w", err)
	}
	if c.MaxRetries < 0 {
		return fmt.Errorf("dispatch: max_retries must be >= 0, got %d", c.MaxRetries)
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("dispatch: timeout must be > 0, got %s", c.Timeout)
	}
	return nil
}
