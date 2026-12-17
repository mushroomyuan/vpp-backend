package service

import (
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
)

// Dispatcher orchestrates the state machine for DispatchTask → DispatchAction → ControlCommand.
//
// It is stateless and performs no I/O. All changes are made in-memory to the
// provided Task aggregate. The Application layer is responsible for persisting
// the results using the aggregate TaskRepository (version-guarded Apply) based
// on the returned CommandResultOutcome.
type Dispatcher struct{}

// NewDispatcher constructs a Dispatcher.
func NewDispatcher() *Dispatcher {
	return &Dispatcher{}
}

// CommandResultOutcome encapsulates all state changes produced by a dispatcher
// call. The Application layer uses it to drive precise, fine-grained
// Repository updates instead of rewriting the entire aggregate.
//
// Whether there are follow-up commands to dispatch is not carried here: after a
// successful commit the Application reloads the aggregate and calls driveTask,
// which selects eligible commands via DispatchAction.CommandsToDispatch. That
// makes continuation dispatch recoverable after a crash or a version conflict.
type CommandResultOutcome struct {
	// ChangedCommands lists every ControlCommand whose status or runtime fields
	// changed during this call. The Application layer persists each entry.
	ChangedCommands []*model.ControlCommand

	// ChangedActions lists every DispatchAction whose status changed during this
	// call. The Application layer persists each entry.
	ChangedActions []*model.DispatchAction

	// TaskChanged indicates the Task's own status (or timestamps) changed.
	TaskChanged bool

	// TaskFinished indicates the task has reached a terminal state (Completed,
	// Failed or Cancelled). The Application layer publishes the corresponding
	// domain event after the commit succeeds.
	TaskFinished bool

	// ExecutionWaitFirstExceeded is set when this call observed, for the first
	// time, an accepted command waiting longer than execution-wait-limit. The
	// Application layer emits the corresponding warning metric/log; the command
	// state itself is not failed or retried.
	ExecutionWaitFirstExceeded bool
}

// OnCommandResult processes the outcome of a dispatched command and advances the
// state machine for the Command, its parent Action, and the Task.
//
// A terminal gateway result may be applied to any non-terminal command.
// Success path:
//  1. Marks the Command Succeeded.
//  2. If the Action is fully finished, marks it Completed and advances to the
//     next Pending Action, or marks the Task Completed if no more actions remain.
//     Remaining commands are dispatched by the Application's driveTask after the
//     commit.
//
// Failure path (FailFast policy, v1 only):
//  1. Marks the Command Failed.
//  2. Applies the circuit breaker: cancels all remaining Pending commands and
//     actions, then marks the Task Failed.
func (d *Dispatcher) OnCommandResult(
	task *model.DispatchTask,
	commandID string,
	result *model.CommandResult,
) (*CommandResultOutcome, error) {
	action, cmd := task.FindCommand(commandID)
	if cmd == nil {
		return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, commandID, task.ID)
	}

	outcome := &CommandResultOutcome{}

	if result.Success {
		if err := cmd.MarkSucceeded(result); err != nil {
			return nil, err
		}
		outcome.ChangedCommands = append(outcome.ChangedCommands, cmd)
		return d.advanceAfterSuccess(task, action, outcome)
	}

	// Failure path: mark the command failed, then apply the circuit breaker.
	if err := cmd.MarkFailed(result); err != nil {
		return nil, err
	}
	outcome.ChangedCommands = append(outcome.ChangedCommands, cmd)
	return d.applyCircuitBreaker(task, action, outcome)
}

// OnCommandAccepted records that gateway confirmed acceptance of the current
// dispatch attempt and moves the command from Dispatching to Sending.
//
// It is a no-op (empty outcome) when the command is already terminal or is not
// Dispatching anymore: another writer (an early terminal event, a concurrent
// reconciliation) has already advanced it. The Application layer enforces the
// attempt guard before calling this.
func (d *Dispatcher) OnCommandAccepted(
	task *model.DispatchTask,
	commandID string,
	acceptedAt, nextCheck time.Time,
) (*CommandResultOutcome, error) {
	_, cmd := task.FindCommand(commandID)
	if cmd == nil {
		return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, commandID, task.ID)
	}
	if cmd.IsTerminal() || cmd.Status != model.CommandStatusDispatching {
		return &CommandResultOutcome{}, nil
	}
	if err := cmd.MarkAccepted(acceptedAt, nextCheck); err != nil {
		return nil, err
	}
	return &CommandResultOutcome{ChangedCommands: []*model.ControlCommand{cmd}}, nil
}

// OnCommandWait refreshes the next reconciliation time of an in-flight command
// (normally a Sending one that gateway reports as Accepted/Executing). It never
// changes the command status, never fails it, and never increments RetryCount.
//
// When the command has been accepted for at least waitLimit, the first such call
// sets ExecutionWaitExceededAt and flags ExecutionWaitFirstExceeded in the
// returned outcome. A zero waitLimit disables the observation.
func (d *Dispatcher) OnCommandWait(
	task *model.DispatchTask,
	commandID string,
	nextCheck, now time.Time,
	waitLimit time.Duration,
) (*CommandResultOutcome, error) {
	_, cmd := task.FindCommand(commandID)
	if cmd == nil {
		return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, commandID, task.ID)
	}
	if cmd.IsTerminal() {
		return &CommandResultOutcome{}, nil
	}
	if err := cmd.ScheduleReconcile(nextCheck); err != nil {
		return nil, err
	}
	outcome := &CommandResultOutcome{ChangedCommands: []*model.ControlCommand{cmd}}
	if waitLimit > 0 && cmd.Status == model.CommandStatusSending {
		start := cmd.AcceptedAt
		if start == nil {
			start = cmd.SentAt
		}
		if start != nil && now.Sub(*start) >= waitLimit && cmd.MarkExecutionWaitExceeded(now) {
			outcome.ExecutionWaitFirstExceeded = true
		}
	}
	return outcome, nil
}

// OnCommandNotAccepted handles a definitive gateway reply that it has no record
// for this commandID while the command is still Dispatching.
//
// If retries remain (RetryCount < MaxRetries): resets the command to Pending and
// increments RetryCount. The Application layer then driveTask()s it again with
// the same commandID.
//
// If no retries remain: marks the command Failed with gateway_not_accepted and
// applies the FailFast circuit breaker, exactly like an explicit failure.
//
// A command that is not Dispatching (already accepted/terminal or a new attempt)
// yields an empty outcome: the Application's attempt guard/reload makes this an
// idempotent no-op.
func (d *Dispatcher) OnCommandNotAccepted(
	task *model.DispatchTask,
	commandID, reason string,
) (*CommandResultOutcome, error) {
	action, cmd := task.FindCommand(commandID)
	if cmd == nil {
		return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, commandID, task.ID)
	}
	if cmd.Status != model.CommandStatusDispatching {
		return &CommandResultOutcome{}, nil
	}
	if cmd.CanRetry() {
		if err := cmd.PrepareRetry(); err != nil {
			return nil, err
		}
		return &CommandResultOutcome{ChangedCommands: []*model.ControlCommand{cmd}}, nil
	}
	failResult := model.NewFailureResult(
		"gateway_not_accepted",
		fmt.Sprintf("command %s was not accepted by gateway after %d attempt(s): %s", cmd.ID, cmd.RetryCount+1, reason),
	)
	if err := cmd.MarkFailed(failResult); err != nil {
		return nil, err
	}
	outcome := &CommandResultOutcome{
		ChangedCommands: []*model.ControlCommand{cmd},
	}
	return d.applyCircuitBreaker(task, action, outcome)
}

// Cancel processes an externally requested cancellation of the task (e.g. the
// CancelTask RPC). It is the "graceful" counterpart to applyCircuitBreaker:
// instead of marking everything Failed after an error, it marks every
// non-terminal Action Cancelled (via CancelPendingCommands + Action.Cancel)
// and finally the Task itself.
//
// Commands already Dispatching or Sending are left untouched — Dispatch has no
// RPC to recall a command already handed to Gateway, so its eventual result (or
// timeout) is still handled by the caller. The Application layer treats that as
// a no-op once the owning Task is terminal (see the task guards in
// HandleCommandResult / the reconciler), which keeps this method safe to call
// concurrently with an in-flight command's result.
//
// Returns domain.ErrTaskAlreadyDone if the task has already reached a terminal
// state (Completed, Failed, or Cancelled).
func (d *Dispatcher) Cancel(task *model.DispatchTask) (*CommandResultOutcome, error) {
	if task.IsFinished() {
		return nil, domain.ErrTaskAlreadyDone
	}

	outcome := &CommandResultOutcome{}
	for _, a := range task.Actions {
		if a.Status != model.ActionStatusPending && a.Status != model.ActionStatusRunning {
			continue
		}
		a.CancelPendingCommands()
		for _, cmd := range a.Commands {
			if cmd.Status == model.CommandStatusCancelled {
				outcome.ChangedCommands = append(outcome.ChangedCommands, cmd)
			}
		}
		if err := a.Cancel(); err != nil {
			return nil, fmt.Errorf("dispatch: cancel action %s: %w", a.ID, err)
		}
		outcome.ChangedActions = append(outcome.ChangedActions, a)
	}

	if err := task.Cancel(); err != nil {
		return nil, fmt.Errorf("dispatch: cancel task %s: %w", task.ID, err)
	}
	outcome.TaskChanged = true
	outcome.TaskFinished = true
	return outcome, nil
}

// advanceAfterSuccess is called when a command succeeds. It drives the
// action/task completion logic and starts the next action when needed. The
// Application layer dispatches any Pending commands afterwards by reloading the
// aggregate and calling driveTask.
func (d *Dispatcher) advanceAfterSuccess(
	task *model.DispatchTask,
	action *model.DispatchAction,
	outcome *CommandResultOutcome,
) (*CommandResultOutcome, error) {
	// While this action still has Commands to run or in-flight (Dispatching or
	// Sending), it cannot be completed. The Application layer will dispatch any
	// remaining Pending commands after this outcome is committed.
	if !action.AllCommandsFinished() {
		return outcome, nil
	}

	// All commands in this action have reached a terminal state.
	// (AnyCommandFailed should be false on the success path, but guard defensively.)
	if action.AnyCommandFailed() {
		return d.applyCircuitBreaker(task, action, outcome)
	}

	if err := action.Complete(); err != nil {
		return nil, fmt.Errorf("dispatch: complete action %s: %w", action.ID, err)
	}
	outcome.ChangedActions = append(outcome.ChangedActions, action)

	// Advance to the next Pending Action if one exists.
	next := task.NextPendingAction()
	if next != nil {
		if err := next.Start(); err != nil {
			return nil, fmt.Errorf("dispatch: start next action %s: %w", next.ID, err)
		}
		outcome.ChangedActions = append(outcome.ChangedActions, next)
		return outcome, nil
	}

	// All actions are done — the task is complete.
	if err := task.Complete(); err != nil {
		return nil, fmt.Errorf("dispatch: complete task %s: %w", task.ID, err)
	}
	outcome.TaskChanged = true
	outcome.TaskFinished = true
	return outcome, nil
}

// applyCircuitBreaker implements the FailFast interruption policy:
//  1. Cancels all Pending commands in the failing action.
//  2. Marks the failing action as Failed.
//  3. Cancels all subsequent Pending actions (and their Pending commands).
//  4. Marks the task as Failed.
//
// The failing command must already be in Failed state before this is called.
func (d *Dispatcher) applyCircuitBreaker(
	task *model.DispatchTask,
	failedAction *model.DispatchAction,
	outcome *CommandResultOutcome,
) (*CommandResultOutcome, error) {
	// 1. Cancel all Pending commands in the failing action.
	for _, cmd := range failedAction.Commands {
		if cmd.Status == model.CommandStatusPending {
			_ = cmd.Cancel() // always valid for Pending commands
			outcome.ChangedCommands = append(outcome.ChangedCommands, cmd)
		}
	}

	// 2. Fail the current action (must be Running at this point).
	if err := failedAction.Fail(); err != nil {
		return nil, fmt.Errorf("dispatch: circuit breaker: fail action %s: %w", failedAction.ID, err)
	}
	outcome.ChangedActions = append(outcome.ChangedActions, failedAction)

	// 3. Cancel all subsequent Pending actions and their Pending commands.
	for _, a := range task.Actions {
		if a.ID == failedAction.ID || a.Status != model.ActionStatusPending {
			continue
		}
		for _, cmd := range a.Commands {
			if cmd.Status == model.CommandStatusPending {
				_ = cmd.Cancel()
				outcome.ChangedCommands = append(outcome.ChangedCommands, cmd)
			}
		}
		_ = a.Cancel() // Pending → Cancelled, always valid
		outcome.ChangedActions = append(outcome.ChangedActions, a)
	}

	// 4. Fail the task.
	if err := task.Fail(); err != nil {
		return nil, fmt.Errorf("dispatch: circuit breaker: fail task %s: %w", task.ID, err)
	}
	outcome.TaskChanged = true
	outcome.TaskFinished = true
	return outcome, nil
}
