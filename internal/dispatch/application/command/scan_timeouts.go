package command

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const dispatchableBatchSize = 100

// TimeoutScanner is the periodic command reconciler. Its name and the
// timeout-scan-interval config key are kept for compatibility, but its job is
// no longer "time out a slow command": on every tick it
//  1. recovers running tasks that have a dispatchable Pending command (for
//     example after a crash or a version conflict between commit and dispatch);
//  2. asks gateway for the state of Dispatching/Sending commands that are due
//     (lost event, unknown ExecuteCommand result, slow execution).
//
// It never re-dispatches an accepted command: a retry happens only when
// gateway definitively answers NOT_FOUND for the current Dispatching attempt.
//
// It is started as an independent goroutine from the composition root
// (server.go), alongside gRPC and the Kafka consumer.
type TimeoutScanner struct {
	helper             *dispatchHelper
	interval           time.Duration
	executionWaitLimit time.Duration
}

func NewTimeoutScanner(
	taskRepo port.TaskRepository,
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
	interval time.Duration,
	executionWaitLimit time.Duration,
	commandMetrics appport.DispatchMetrics,
) *TimeoutScanner {
	if taskRepo == nil {
		panic("NewTimeoutScanner: taskRepo is required")
	}
	if gateway == nil {
		panic("NewTimeoutScanner: gateway is required")
	}
	if publisher == nil {
		panic("NewTimeoutScanner: publisher is required")
	}
	if dispatcher == nil {
		panic("NewTimeoutScanner: dispatcher is required")
	}
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if executionWaitLimit < 0 {
		executionWaitLimit = 0
	}
	helper := newDispatchHelper(taskRepo, gateway, publisher, dispatcher)
	helper.metrics = commandMetrics
	return &TimeoutScanner{
		helper:             helper,
		interval:           interval,
		executionWaitLimit: executionWaitLimit,
	}
}

// Run blocks until ctx is cancelled, scanning for commands to reconcile on each tick.
func (s *TimeoutScanner) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.scanOnce(ctx)
		case <-ctx.Done():
			return nil
		}
	}
}

func (s *TimeoutScanner) scanOnce(ctx context.Context) {
	// (a) Recover Pending commands that are eligible to be dispatched. This is
	// the safety net for a result commit that succeeded but whose follow-up
	// dispatch failed/was interrupted, and for legacy pending rows in running
	// actions. driveTask is idempotent and version-guarded, so a task may be
	// offered here more than once (including while a Sequential command is in
	// flight, where CommandsToDispatch returns nothing and this is a no-op).
	ids, err := s.helper.taskRepo.FindDispatchableTaskIDs(ctx, dispatchableBatchSize)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "TimeoutScanner",
			"error":     err.Error(),
		}, "FindDispatchableTaskIDs failed")
	} else {
		for _, taskID := range ids {
			if err := s.helper.driveTask(ctx, taskID); err != nil {
				logging.Errorf(ctx, logrus.Fields{
					"component": "TimeoutScanner",
					"task_id":   taskID,
					"error":     err.Error(),
				}, "resume pending dispatch failed")
			}
		}
	}

	// (b) Reconcile due Dispatching/Sending commands by asking gateway.
	due, err := s.helper.taskRepo.FindDueForReconciliation(ctx, time.Now())
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "TimeoutScanner",
			"error":     err.Error(),
		}, "FindDueForReconciliation failed")
		return
	}
	for _, cmd := range due {
		if err := s.reconcileCommand(ctx, cmd.ID); err != nil {
			logging.Errorf(ctx, logrus.Fields{
				"component":  "TimeoutScanner",
				"command_id": cmd.ID,
				"error":      err.Error(),
			}, "command reconciliation failed")
		}
	}
}

// reconcileCommand queries gateway for one due command and applies the result
// under the optimistic-concurrency protocol. Non-terminal gateway answers are
// only applied while the command is still in the same attempt observed before
// the query (status, retry_count, sent_at); terminal answers are authoritative
// for the commandID and may be applied to any non-terminal command.
func (s *TimeoutScanner) reconcileCommand(ctx context.Context, commandID string) error {
	task, err := s.helper.taskRepo.FindByCommandID(ctx, commandID)
	if err != nil {
		return err
	}
	if task.Status != model.TaskStatusRunning {
		return nil
	}
	_, cmd := task.FindCommand(commandID)
	if cmd == nil || cmd.IsTerminal() {
		return nil
	}
	if cmd.Status != model.CommandStatusDispatching && cmd.Status != model.CommandStatusSending {
		return nil
	}
	observed := newAttemptSnapshot(cmd)

	status, err := s.helper.gateway.GetCommandStatus(ctx, task.TenantID, commandID)
	if err != nil || status == nil {
		s.helper.countReconcile("query_error")
		fields := logrus.Fields{
			"component":  "TimeoutScanner",
			"command_id": commandID,
			"task_id":    task.ID,
		}
		if err != nil {
			fields["error"] = err.Error()
		}
		logging.Warnf(ctx, fields, "gateway GetCommandStatus failed; keeping command state for next scan")
		return nil
	}

	switch status.State {
	case appport.GatewayCommandSucceeded:
		s.helper.countReconcile("succeeded")
	case appport.GatewayCommandFailed:
		s.helper.countReconcile("failed")
	case appport.GatewayCommandAccepted:
		s.helper.countReconcile("accepted")
	case appport.GatewayCommandExecuting:
		s.helper.countReconcile("executing")
	case appport.GatewayCommandNotFound:
		s.helper.countReconcile("not_found")
	default:
		s.helper.countReconcile("query_error")
		return fmt.Errorf("gateway returned unsupported command state %d", status.State)
	}

	var waitLimitFirstExceeded bool
	var needsAbandon bool
	updatedTask, err := s.helper.mutateByCommand(ctx, commandID,
		func(task *model.DispatchTask, cur *model.ControlCommand) (*service.CommandResultOutcome, error) {
			needsAbandon = false
			if task.Status != model.TaskStatusRunning || cur.IsTerminal() {
				return nil, nil
			}
			switch status.State {
			case appport.GatewayCommandSucceeded, appport.GatewayCommandFailed:
				return s.helper.dispatcher.OnCommandResult(task, commandID, commandResultFromStatus(status))

			case appport.GatewayCommandAccepted, appport.GatewayCommandExecuting:
				if cur.Status == model.CommandStatusDispatching {
					if !observed.matches(cur) {
						// A newer attempt has started since the query was issued;
						// this non-terminal answer belongs to a stale attempt.
						return nil, nil
					}
					acceptedAt := time.Now()
					if status.AcceptedAt != nil && !status.AcceptedAt.IsZero() {
						acceptedAt = *status.AcceptedAt
					}
					// nextCheck=now: the next scan will query again quickly if
					// the terminal event is lost; waiting is then paced by the
					// scanner interval via OnCommandWait.
					return s.helper.dispatcher.OnCommandAccepted(task, commandID, acceptedAt, time.Now())
				}
				if cur.Status == model.CommandStatusSending {
					outcome, waitErr := s.helper.dispatcher.OnCommandWait(task, commandID,
						time.Now().Add(s.interval), time.Now(), s.executionWaitLimit)
					if waitErr != nil {
						return nil, waitErr
					}
					if outcome.ExecutionWaitFirstExceeded {
						waitLimitFirstExceeded = true
					}
					return outcome, nil
				}
				return nil, nil

			case appport.GatewayCommandNotFound:
				switch cur.Status {
				case model.CommandStatusDispatching:
					if !observed.matches(cur) {
						return nil, nil
					}
					if !cur.CanRetry() {
						// NOT_FOUND cannot prove no older in-flight call will accept this
						// ID. Gateway must atomically insert an abandon tombstone first.
						needsAbandon = true
						return &service.CommandResultOutcome{}, nil
					}
					outcome, notAcceptedErr := s.helper.dispatcher.OnCommandNotAccepted(task, commandID,
						"gateway has no execution record for this command")
					if notAcceptedErr != nil {
						return nil, notAcceptedErr
					}
					if len(outcome.ChangedCommands) == 1 && outcome.ChangedCommands[0].Status == model.CommandStatusPending {
						s.helper.countRetry()
					}
					return outcome, nil
				case model.CommandStatusSending:
					if observed.status == model.CommandStatusDispatching {
						// The ExecuteCommand acceptance was persisted after this
						// query was issued, so the NOT_FOUND belongs to a stale
						// attempt snapshot. Do not retry; the next scan will
						// query the accepted command again.
						return nil, nil
					}
					// Once accepted, gateway should always have the record. A
					// NotFound here is an inconsistency: alert but neither
					// re-dispatch nor fail the command/task.
					s.helper.countReconcile("inconsistent")
					logging.Warnf(ctx, logrus.Fields{
						"component":  "TimeoutScanner",
						"command_id": commandID,
						"task_id":    task.ID,
					}, "gateway reports NOT_FOUND for an already-accepted command; waiting without retry")
					outcome, waitErr := s.helper.dispatcher.OnCommandWait(task, commandID,
						time.Now().Add(s.interval), time.Now(), s.executionWaitLimit)
					if waitErr != nil {
						return nil, waitErr
					}
					if outcome.ExecutionWaitFirstExceeded {
						waitLimitFirstExceeded = true
					}
					return outcome, nil
				default:
					return nil, nil
				}
			default:
				return nil, fmt.Errorf("gateway returned unsupported command state %d", status.State)
			}
		})
	if err != nil {
		return err
	}
	if needsAbandon {
		if err := s.helper.requestAbandon(ctx, updatedTask.TenantID, commandID); err != nil {
			return err
		}
		return s.helper.driveTask(ctx, updatedTask.ID)
	}
	if waitLimitFirstExceeded {
		s.helper.countExecutionOverdue()
	}
	if updatedTask == nil || updatedTask.Status != model.TaskStatusRunning {
		return nil
	}
	return s.helper.driveTask(ctx, updatedTask.ID)
}

// commandResultFromStatus converts a terminal gateway status to dispatch's
// CommandResult. It uses gateway-provided error details to keep the failure
// reason faithful to the execution record.
func commandResultFromStatus(status *appport.GatewayCommandStatus) *model.CommandResult {
	if status.State == appport.GatewayCommandSucceeded {
		ackAt := time.Now()
		if status.AckAt != nil {
			ackAt = *status.AckAt
		} else if status.FinishedAt != nil {
			ackAt = *status.FinishedAt
		}
		return model.NewSuccessResult(ackAt)
	}
	code := status.ErrorCode
	if code == "" {
		code = "gateway_failed"
	}
	msg := status.ErrorMessage
	if msg == "" {
		msg = "gateway reported command failure"
	}
	result := model.NewFailureResult(code, msg)
	if status.AckAt != nil {
		result.AckAt = status.AckAt
	} else if status.FinishedAt != nil {
		result.AckAt = status.FinishedAt
	}
	return result
}
