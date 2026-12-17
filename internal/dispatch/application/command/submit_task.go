package command

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
)

// SubmitTask creates a new DispatchTask and synchronously dispatches the first
// batch of commands to Gateway.
type SubmitTask struct {
	TenantID    string
	Name        string
	Description string
	Type        model.TaskType
	TriggerType model.TriggerType
	Actions     []SubmitActionDTO
	// IdempotencyKey is optional. A non-empty key returns the existing task for this tenant.
	IdempotencyKey string
}

type SubmitActionDTO struct {
	Name            string
	Type            model.ActionType
	Sequence        int
	ExecutionPolicy model.ExecutionPolicy
	Commands        []SubmitCommandDTO
}

type SubmitCommandDTO struct {
	CUCode     string
	PointKey   string
	Value      model.CommandValue
	Timeout    time.Duration // 0 → handler default
	MaxRetries int           // 0 → handler default
}

type SubmitTaskResult struct {
	TaskID string
	Status string
}

type SubmitTaskHandler = decorator.CommandHandler[SubmitTask, *SubmitTaskResult]

type submitTaskHandler struct {
	helper                *dispatchHelper
	validator             *service.Validator
	defaultCommandTimeout time.Duration
	defaultMaxRetries     int
	metrics               decorator.MetricsClient
}

func NewSubmitTaskHandler(
	taskRepo port.TaskRepository,
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
	validator *service.Validator,
	defaultCommandTimeout time.Duration,
	defaultMaxRetries int,
	metricsClient decorator.MetricsClient,
	commandMetrics appport.DispatchMetrics,
	opts ...decorator.Option[SubmitTask, *SubmitTaskResult],
) SubmitTaskHandler {
	if taskRepo == nil {
		panic("NewSubmitTaskHandler: taskRepo is required")
	}
	if gateway == nil {
		panic("NewSubmitTaskHandler: gateway is required")
	}
	if publisher == nil {
		panic("NewSubmitTaskHandler: publisher is required")
	}
	if dispatcher == nil {
		panic("NewSubmitTaskHandler: dispatcher is required")
	}
	if validator == nil {
		panic("NewSubmitTaskHandler: validator is required")
	}
	if defaultCommandTimeout <= 0 {
		defaultCommandTimeout = 30 * time.Second
	}
	if defaultMaxRetries <= 0 {
		defaultMaxRetries = 3
	}
	helper := newDispatchHelper(taskRepo, gateway, publisher, dispatcher)
	helper.metrics = commandMetrics
	return decorator.ApplyCommandDecorators[SubmitTask, *SubmitTaskResult](
		submitTaskHandler{
			helper:                helper,
			validator:             validator,
			defaultCommandTimeout: defaultCommandTimeout,
			defaultMaxRetries:     defaultMaxRetries,
			metrics:               metricsClient,
		},
		metricsClient,
		opts...,
	)
}

func (h submitTaskHandler) Handle(ctx context.Context, cmd SubmitTask) (*SubmitTaskResult, error) {
	if strings.TrimSpace(cmd.TenantID) == "" {
		return nil, fmt.Errorf("tenant_id is required")
	}
	if strings.TrimSpace(cmd.Name) == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(cmd.Actions) == 0 {
		return nil, fmt.Errorf("at least one action is required")
	}
	idempotencyKey := strings.TrimSpace(cmd.IdempotencyKey)
	if idempotencyKey != "" {
		existing, err := h.lookupIdempotentTask(ctx, cmd.TenantID, idempotencyKey)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return submitTaskResult(existing), nil
		}
	}

	taskType := cmd.Type
	if taskType == "" {
		taskType = model.TaskTypeControl
	}
	triggerType := cmd.TriggerType
	if triggerType == "" {
		triggerType = model.TriggerManual
	}

	taskID := idgen.Must()
	now := time.Now()
	actions := make([]*model.DispatchAction, 0, len(cmd.Actions))
	for _, aDTO := range cmd.Actions {
		actionID := idgen.Must()
		execPolicy := aDTO.ExecutionPolicy
		if execPolicy == "" {
			execPolicy = model.Sequential
		}
		actionType := aDTO.Type
		if actionType == "" {
			actionType = model.ActionTypeControl
		}

		commands := make([]*model.ControlCommand, 0, len(aDTO.Commands))
		for _, cDTO := range aDTO.Commands {
			timeout := cDTO.Timeout
			if timeout <= 0 {
				timeout = h.defaultCommandTimeout
			}
			maxRetries := cDTO.MaxRetries
			if maxRetries <= 0 {
				maxRetries = h.defaultMaxRetries
			}
			commands = append(commands, &model.ControlCommand{
				ID:         idgen.Must(),
				ActionID:   actionID,
				TenantID:   cmd.TenantID,
				CUCode:     cDTO.CUCode,
				PointKey:   cDTO.PointKey,
				Value:      cDTO.Value,
				Status:     model.CommandStatusPending,
				RetryCount: 0,
				MaxRetries: maxRetries,
				Timeout:    timeout,
			})
		}

		actions = append(actions, &model.DispatchAction{
			ID:              actionID,
			TaskID:          taskID,
			TenantID:        cmd.TenantID,
			Name:            aDTO.Name,
			Type:            actionType,
			Sequence:        aDTO.Sequence,
			Status:          model.ActionStatusPending,
			ExecutionPolicy: execPolicy,
			Commands:        commands,
		})
	}

	task := &model.DispatchTask{
		ID:             taskID,
		TenantID:       cmd.TenantID,
		Name:           cmd.Name,
		Description:    cmd.Description,
		Type:           taskType,
		TriggerType:    triggerType,
		FailurePolicy:  model.FailFast,
		Status:         model.TaskStatusPending,
		CreatedAt:      now,
		IdempotencyKey: idempotencyKey,
		Version:        1,
		Actions:        actions,
	}

	if err := h.validator.ValidateTask(task); err != nil {
		return nil, err
	}

	if err := h.helper.taskRepo.Save(ctx, task); err != nil {
		if idempotencyKey != "" && errors.Is(err, domain.ErrIdempotencyConflict) {
			existing, findErr := h.lookupIdempotentTask(ctx, cmd.TenantID, idempotencyKey)
			if findErr != nil {
				return nil, findErr
			}
			if existing != nil {
				return submitTaskResult(existing), nil
			}
		}
		return nil, fmt.Errorf("persist task: %w", err)
	}

	if err := h.startTask(ctx, task.ID); err != nil {
		return nil, err
	}
	if err := h.helper.driveTask(ctx, task.ID); err != nil {
		return nil, err
	}

	// The dispatch loop reloads and mutates the aggregate; read the current
	// status for the response instead of returning the pre-dispatch snapshot.
	fresh, err := h.helper.taskRepo.FindByID(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	return submitTaskResult(fresh), nil
}

// startTask reloads the freshly created task and starts it plus its first
// action. It retries on a version conflict; before the task is running it is
// normally the only writer, but a concurrent CancelTask can still race it.
func (h submitTaskHandler) startTask(ctx context.Context, taskID string) error {
	var lastConflict error
	for attempt := 0; attempt < maxCASRetries; attempt++ {
		task, err := h.helper.taskRepo.FindByID(ctx, taskID)
		if err != nil {
			return err
		}
		if task.Status != model.TaskStatusPending {
			return nil
		}
		if err := h.helper.startTaskAndFirstAction(ctx, task); err != nil {
			if errors.Is(err, domain.ErrVersionConflict) {
				lastConflict = err
				continue
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("start task %s after %d version conflicts: %w", taskID, maxCASRetries, lastConflict)
}

// lookupIdempotentTask returns the stored task, or (nil, nil) when this key has not been used.
func (h submitTaskHandler) lookupIdempotentTask(ctx context.Context, tenantID, key string) (*model.DispatchTask, error) {
	task, err := h.helper.taskRepo.FindByIdempotencyKey(ctx, tenantID, key)
	if errors.Is(err, domain.ErrTaskNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return task, nil
}

func submitTaskResult(task *model.DispatchTask) *SubmitTaskResult {
	return &SubmitTaskResult{TaskID: task.ID, Status: string(task.Status)}
}
