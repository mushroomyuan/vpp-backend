package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
)

// CancelTask requests cancellation of a non-terminal DispatchTask.
//
// Pending Actions/Commands are cancelled immediately. A Command already
// Dispatching or Sending cannot be recalled from Gateway; the Task is still
// marked Cancelled, and the in-flight command's eventual result is dropped as a
// no-op by HandleCommandResult / the reconciler once the task is terminal.
type CancelTask struct {
	TenantID string
	TaskID   string
}

type CancelTaskResult struct {
	Status model.TaskStatus
}

type CancelTaskHandler = decorator.CommandHandler[CancelTask, *CancelTaskResult]

type cancelTaskHandler struct {
	helper  *dispatchHelper
	metrics decorator.MetricsClient
}

func NewCancelTaskHandler(
	taskRepo port.TaskRepository,
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
	metricsClient decorator.MetricsClient,
	commandMetrics appport.DispatchMetrics,
	opts ...decorator.Option[CancelTask, *CancelTaskResult],
) CancelTaskHandler {
	if taskRepo == nil {
		panic("NewCancelTaskHandler: taskRepo is required")
	}
	if gateway == nil {
		panic("NewCancelTaskHandler: gateway is required")
	}
	if publisher == nil {
		panic("NewCancelTaskHandler: publisher is required")
	}
	if dispatcher == nil {
		panic("NewCancelTaskHandler: dispatcher is required")
	}
	helper := newDispatchHelper(taskRepo, gateway, publisher, dispatcher)
	helper.metrics = commandMetrics
	return decorator.ApplyCommandDecorators[CancelTask, *CancelTaskResult](
		cancelTaskHandler{
			helper:  helper,
			metrics: metricsClient,
		},
		metricsClient,
		opts...,
	)
}

func (h cancelTaskHandler) Handle(ctx context.Context, cmd CancelTask) (*CancelTaskResult, error) {
	if strings.TrimSpace(cmd.TenantID) == "" {
		return nil, fmt.Errorf("tenant_id is required")
	}
	if strings.TrimSpace(cmd.TaskID) == "" {
		return nil, fmt.Errorf("task_id is required")
	}

	var lastConflict error
	for attempt := 0; attempt < maxCASRetries; attempt++ {
		task, err := h.helper.taskRepo.FindByID(ctx, cmd.TaskID)
		if err != nil {
			return nil, err
		}
		if task == nil || task.TenantID != cmd.TenantID {
			return nil, domain.ErrTaskNotFound
		}
		outcome, err := h.helper.dispatcher.Cancel(task)
		if err != nil {
			return nil, err
		}
		if err := h.helper.commitOutcome(ctx, task, outcome); err != nil {
			if errors.Is(err, domain.ErrVersionConflict) {
				lastConflict = err
				continue
			}
			return nil, err
		}
		return &CancelTaskResult{Status: task.Status}, nil
	}
	return nil, fmt.Errorf("cancel task %s after %d version conflicts: %w", cmd.TaskID, maxCASRetries, lastConflict)
}
