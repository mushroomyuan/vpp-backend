package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const (
	// maxCASRetries bounds reload-and-recompute attempts after an optimistic
	// concurrency conflict. When exhausted the error is returned to the caller
	// (Kafka message retry, gRPC error for Submit/Cancel, next scan tick).
	maxCASRetries = 5
	// maxDriveIterations is a defensive bound for the reload-driven dispatch
	// loop. One iteration dispatches at most one command, so this is far above
	// any realistic action size.
	maxDriveIterations = 1000
)

// attemptSnapshot identifies one ExecuteCommand attempt of a command. A
// non-terminal gateway reply may only be applied if the command still belongs
// to the same attempt; otherwise the reply is stale (a new attempt started).
type attemptSnapshot struct {
	status     model.CommandStatus
	retryCount int
	sentAt     time.Time
	sentAtSet  bool
}

func newAttemptSnapshot(cmd *model.ControlCommand) attemptSnapshot {
	s := attemptSnapshot{status: cmd.Status, retryCount: cmd.RetryCount}
	if cmd.SentAt != nil {
		s.sentAt = *cmd.SentAt
		s.sentAtSet = true
	}
	return s
}

func (s attemptSnapshot) matches(cmd *model.ControlCommand) bool {
	if cmd == nil || cmd.Status != s.status || cmd.RetryCount != s.retryCount {
		return false
	}
	if s.sentAtSet {
		return cmd.SentAt != nil && cmd.SentAt.UnixMicro() == s.sentAt.UnixMicro()
	}
	return cmd.SentAt == nil
}

// dispatchHelper holds the shared dependencies and the concurrency-safe
// mutation primitives used by SubmitTask, HandleCommandResult, CancelTask and
// TimeoutScanner.
type dispatchHelper struct {
	taskRepo   port.TaskRepository
	gateway    appport.GatewayPort
	publisher  port.TaskEventPublisher
	dispatcher *service.Dispatcher
	metrics    appport.DispatchMetrics
}

func newDispatchHelper(
	taskRepo port.TaskRepository,
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
) *dispatchHelper {
	return &dispatchHelper{
		taskRepo:   taskRepo,
		gateway:    gateway,
		publisher:  publisher,
		dispatcher: dispatcher,
	}
}

func (h *dispatchHelper) countAttempt(result string) {
	if h.metrics != nil {
		h.metrics.DispatchAttempt(result)
	}
}

func (h *dispatchHelper) countReconcile(result string) {
	if h.metrics != nil {
		h.metrics.Reconcile(result)
	}
}

func (h *dispatchHelper) countRetry() {
	if h.metrics != nil {
		h.metrics.DispatchRetry()
	}
}

func (h *dispatchHelper) countExecutionOverdue() {
	if h.metrics != nil {
		h.metrics.ExecutionOverdue()
	}
}

func (h *dispatchHelper) countAbandon(result string) {
	if h.metrics != nil {
		h.metrics.Abandon(result)
	}
}

func outcomeHasChanges(outcome *service.CommandResultOutcome) bool {
	if outcome == nil {
		return false
	}
	return len(outcome.ChangedCommands) > 0 || len(outcome.ChangedActions) > 0 ||
		outcome.TaskChanged || outcome.TaskFinished
}

// commitOutcome persists a domain outcome through the version-guarded aggregate
// write, then publishes an existing-style terminal task event when the task
// just finished. A task event publish failure is returned as an error (the
// state is already committed; task events remain best-effort by design).
func (h *dispatchHelper) commitOutcome(
	ctx context.Context,
	task *model.DispatchTask,
	outcome *service.CommandResultOutcome,
) error {
	if outcome == nil {
		return nil
	}
	if err := h.taskRepo.Apply(ctx, task, outcome.ChangedCommands, outcome.ChangedActions); err != nil {
		return fmt.Errorf("persist task %s outcome: %w", task.ID, err)
	}
	if outcome.TaskFinished {
		switch task.Status {
		case model.TaskStatusCompleted:
			if err := h.publisher.PublishTaskCompleted(ctx, task); err != nil {
				return fmt.Errorf("publish task completed: %w", err)
			}
		case model.TaskStatusFailed:
			if err := h.publisher.PublishTaskFailed(ctx, task); err != nil {
				return fmt.Errorf("publish task failed: %w", err)
			}
		case model.TaskStatusCancelled:
			if err := h.publisher.PublishTaskCancelled(ctx, task); err != nil {
				return fmt.Errorf("publish task cancelled: %w", err)
			}
		}
	}
	return nil
}

// mutateByCommand loads the task owning commandID, lets fn compute a mutation,
// and commits it. On a version conflict it reloads and calls fn again. A nil
// outcome (or one with no changes) means "no-op" and returns the loaded task.
func (h *dispatchHelper) mutateByCommand(
	ctx context.Context,
	commandID string,
	fn func(task *model.DispatchTask, cmd *model.ControlCommand) (*service.CommandResultOutcome, error),
) (*model.DispatchTask, error) {
	var lastConflict error
	for attempt := 0; attempt < maxCASRetries; attempt++ {
		task, err := h.taskRepo.FindByCommandID(ctx, commandID)
		if err != nil {
			return nil, err
		}
		_, cmd := task.FindCommand(commandID)
		if cmd == nil {
			return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, commandID, task.ID)
		}
		outcome, err := fn(task, cmd)
		if err != nil {
			return nil, err
		}
		if !outcomeHasChanges(outcome) {
			return task, nil
		}
		if err := h.commitOutcome(ctx, task, outcome); err != nil {
			if errors.Is(err, domain.ErrVersionConflict) {
				lastConflict = err
				continue
			}
			return nil, err
		}
		return task, nil
	}
	return nil, fmt.Errorf("mutate command %s after %d version conflicts: %w", commandID, maxCASRetries, lastConflict)
}

// startTaskAndFirstAction transitions the task and its first pending action to
// Running and persists those status changes atomically.
func (h *dispatchHelper) startTaskAndFirstAction(ctx context.Context, task *model.DispatchTask) error {
	if err := task.Start(); err != nil {
		return err
	}
	action := task.NextPendingAction()
	if action == nil {
		return fmt.Errorf("dispatch: task %s has no pending action to start", task.ID)
	}
	if err := action.Start(); err != nil {
		return err
	}
	outcome := &service.CommandResultOutcome{
		ChangedActions: []*model.DispatchAction{action},
		TaskChanged:    true,
	}
	if err := h.commitOutcome(ctx, task, outcome); err != nil {
		return fmt.Errorf("persist task start: %w", err)
	}
	if err := h.publisher.PublishTaskStarted(ctx, task); err != nil {
		return fmt.Errorf("publish task started: %w", err)
	}
	return nil
}

// nextDispatchable reloads the task and returns the first command that is
// eligible to be handed to gateway right now. Eligibility follows the action's
// ExecutionPolicy via CommandsToDispatch; only Running actions are considered.
func (h *dispatchHelper) nextDispatchable(ctx context.Context, taskID string) (*model.DispatchTask, *model.ControlCommand, error) {
	task, err := h.taskRepo.FindByID(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if task.Status != model.TaskStatusRunning {
		return task, nil, nil
	}
	for _, action := range task.Actions {
		if action.Status != model.ActionStatusRunning {
			continue
		}
		if cmds := action.CommandsToDispatch(); len(cmds) > 0 {
			return task, cmds[0], nil
		}
	}
	return task, nil, nil
}

// driveTask advances a running task by dispatching commands that are eligible
// now. It reloads the aggregate before every dispatch so it is safe to call
// after any committed outcome, on a Kafka redelivery, or from the reconciler's
// Pending recovery sweep. A command is always persisted as Dispatching BEFORE
// gateway.ExecuteCommand is called, so an early terminal event can never find a
// Pending command, and a crash between commit and call is reconciled later.
func (h *dispatchHelper) driveTask(ctx context.Context, taskID string) error {
	for i := 0; i < maxDriveIterations; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		task, cmd, err := h.nextDispatchable(ctx, taskID)
		if err != nil {
			return err
		}
		if task == nil || cmd == nil {
			return nil
		}
		now := time.Now()
		if err := cmd.BeginDispatch(now); err != nil {
			return err
		}
		if err := h.taskRepo.Apply(ctx, task, []*model.ControlCommand{cmd}, nil); err != nil {
			if errors.Is(err, domain.ErrVersionConflict) {
				continue
			}
			return fmt.Errorf("persist dispatch intent for command %s: %w", cmd.ID, err)
		}
		snap := newAttemptSnapshot(cmd)
		result, callErr := h.gateway.ExecuteCommand(ctx, cmd)
		if err := h.applyExecuteResponse(ctx, cmd.TenantID, cmd.ID, snap, result, callErr); err != nil {
			return err
		}
	}
	return fmt.Errorf("dispatch task %s: drive loop exceeded %d iterations", taskID, maxDriveIterations)
}

// requestAbandon asks gateway to atomically certify that commandID was never
// accepted, then applies the canonical state returned by that operation. A
// NOT_FOUND response from the abandon RPC itself is unexpected and stays
// unknown. Any transport error leaves the command unknown; it is never proof
// of non-acceptance.
func (h *dispatchHelper) requestAbandon(ctx context.Context, tenantID, commandID string) error {
	status, err := h.gateway.AbandonUnacceptedCommand(ctx, tenantID, commandID)
	if err != nil {
		h.countAbandon("error")
		return fmt.Errorf("abandon unaccepted command %s: %w", commandID, err)
	}
	if status == nil {
		h.countAbandon("error")
		return fmt.Errorf("abandon unaccepted command %s: empty status", commandID)
	}
	if status.State == appport.GatewayCommandNotFound {
		h.countAbandon("error")
		return fmt.Errorf("abandon unaccepted command %s: gateway returned not found", commandID)
	}
	_, err = h.mutateByCommand(ctx, commandID, func(task *model.DispatchTask, cmd *model.ControlCommand) (*service.CommandResultOutcome, error) {
		if task.Status != model.TaskStatusRunning || cmd.IsTerminal() {
			return nil, nil
		}
		switch status.State {
		case appport.GatewayCommandSucceeded, appport.GatewayCommandFailed:
			return h.dispatcher.OnCommandResult(task, commandID, commandResultFromStatus(status))
		case appport.GatewayCommandAccepted, appport.GatewayCommandExecuting:
			if cmd.Status != model.CommandStatusDispatching {
				return nil, nil
			}
			now := time.Now()
			return h.dispatcher.OnCommandAccepted(task, commandID, now, now)
		default:
			return nil, fmt.Errorf("abandon unaccepted command %s: unsupported status %d", commandID, status.State)
		}
	})
	if err != nil {
		h.countAbandon("error")
		return err
	}
	switch status.State {
	case appport.GatewayCommandFailed:
		if status.ErrorCode == "gateway_not_accepted" {
			h.countAbandon("tombstone")
		} else {
			h.countAbandon("terminal")
		}
	case appport.GatewayCommandSucceeded:
		h.countAbandon("terminal")
	case appport.GatewayCommandAccepted, appport.GatewayCommandExecuting:
		h.countAbandon("active")
	}
	return nil
}

// applyExecuteResponse maps the synchronous ExecuteCommand result to a domain
// mutation. GatewayRejected is still only a rejection of this call: dispatch
// must get an atomic gateway tombstone before failing the command. Any error is
// an UNKNOWN outcome and is scheduled for status reconciliation.
func (h *dispatchHelper) applyExecuteResponse(
	ctx context.Context,
	tenantID string,
	commandID string,
	snap attemptSnapshot,
	result *appport.GatewayExecuteResult,
	callErr error,
) error {
	if callErr != nil || result == nil {
		h.countAttempt("unknown")
		logging.Warnf(ctx, logrus.Fields{
			"component":  "CommandDispatch",
			"command_id": commandID,
			"error":      fmt.Sprint(callErr),
		}, "gateway ExecuteCommand outcome unknown; scheduling reconciliation")
		return h.scheduleUnknownAttempt(ctx, commandID, snap)
	}

	switch result.Status {
	case appport.GatewayAccepted:
		h.countAttempt("accepted")
		_, err := h.mutateByCommand(ctx, commandID, func(task *model.DispatchTask, cmd *model.ControlCommand) (*service.CommandResultOutcome, error) {
			if task.Status != model.TaskStatusRunning || cmd.IsTerminal() || !snap.matches(cmd) {
				return nil, nil
			}
			now := time.Now()
			return h.dispatcher.OnCommandAccepted(task, commandID, now, now)
		})
		return err

	case appport.GatewayRejected:
		h.countAttempt("rejected")
		// A rejection of this synchronous call is not proof that an older
		// in-flight ExecuteCommand will never claim the same commandID. Keep the
		// command Dispatching and ask gateway for an atomic negative tombstone.
		_ = h.scheduleUnknownAttempt(ctx, commandID, snap)
		if err := h.requestAbandon(ctx, tenantID, commandID); err != nil {
			return err
		}
		return nil

	default:
		h.countAttempt("unknown")
		logging.Warnf(ctx, logrus.Fields{
			"component":  "CommandDispatch",
			"command_id": commandID,
			"status":     int(result.Status),
		}, "gateway ExecuteCommand returned an unknown acceptance status; scheduling reconciliation")
		return h.scheduleUnknownAttempt(ctx, commandID, snap)
	}
}

// scheduleUnknownAttempt moves the attempt's due time to now so the next scan
// tick reconciles it immediately, keeping the command in Dispatching. It is a
// no-op if the attempt has already been advanced (for example by an early
// terminal event or a newer attempt).
func (h *dispatchHelper) scheduleUnknownAttempt(
	ctx context.Context,
	commandID string,
	snap attemptSnapshot,
) error {
	_, err := h.mutateByCommand(ctx, commandID, func(task *model.DispatchTask, cmd *model.ControlCommand) (*service.CommandResultOutcome, error) {
		if task.Status != model.TaskStatusRunning || cmd.IsTerminal() || !snap.matches(cmd) {
			return nil, nil
		}
		if cmd.Status != model.CommandStatusDispatching {
			return nil, nil
		}
		if err := cmd.ScheduleReconcile(time.Now()); err != nil {
			return nil, err
		}
		return &service.CommandResultOutcome{ChangedCommands: []*model.ControlCommand{cmd}}, nil
	})
	return err
}
