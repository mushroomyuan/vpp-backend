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

// ErrInvalidCommandResult reports a command.completed event that cannot be
// applied because command_id or result is missing. Retrying cannot fix it.
var ErrInvalidCommandResult = errors.New("dispatch: invalid command result")

// HandleCommandResult is driven by the Kafka command-result consumer.
// It advances the task state machine for a single command outcome and may
// dispatch Sequential continuation commands.
type HandleCommandResult struct {
	CommandID string
	Result    *model.CommandResult
}

type HandleCommandResultHandler = decorator.CommandHandler[HandleCommandResult, any]

type handleCommandResultHandler struct {
	helper  *dispatchHelper
	metrics decorator.MetricsClient
}

func NewHandleCommandResultHandler(
	taskRepo port.TaskRepository,
	actionRepo port.ActionRepository,
	commandRepo port.CommandRepository,
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
	metricsClient decorator.MetricsClient,
) HandleCommandResultHandler {
	if taskRepo == nil {
		panic("NewHandleCommandResultHandler: taskRepo is required")
	}
	if actionRepo == nil {
		panic("NewHandleCommandResultHandler: actionRepo is required")
	}
	if commandRepo == nil {
		panic("NewHandleCommandResultHandler: commandRepo is required")
	}
	if gateway == nil {
		panic("NewHandleCommandResultHandler: gateway is required")
	}
	if publisher == nil {
		panic("NewHandleCommandResultHandler: publisher is required")
	}
	if dispatcher == nil {
		panic("NewHandleCommandResultHandler: dispatcher is required")
	}
	return decorator.ApplyCommandDecorators[HandleCommandResult, any](
		handleCommandResultHandler{
			helper: newDispatchHelper(
				taskRepo, actionRepo, commandRepo, gateway, publisher, dispatcher,
			),
			metrics: metricsClient,
		},
		metricsClient,
	)
}

func (h handleCommandResultHandler) Handle(ctx context.Context, cmd HandleCommandResult) (any, error) {
	if strings.TrimSpace(cmd.CommandID) == "" {
		return nil, fmt.Errorf("%w: command_id is required", ErrInvalidCommandResult)
	}
	if cmd.Result == nil {
		return nil, fmt.Errorf("%w: result is required", ErrInvalidCommandResult)
	}

	task, err := h.helper.taskRepo.FindByCommandID(ctx, cmd.CommandID)
	if err != nil {
		return nil, err
	}

	_, existing := task.FindCommand(cmd.CommandID)
	if existing == nil {
		return nil, fmt.Errorf("%w: %s in task %s", domain.ErrCommandNotFound, cmd.CommandID, task.ID)
	}
	// Idempotency: ignore late/duplicate Kafka events for terminal commands.
	if existing.IsTerminal() {
		return nil, nil
	}
	// A CancelTask request may have finished the task while this command was
	// still Sending (Dispatch cannot recall a command already sent to
	// Gateway). Its eventual result is now moot — drop it rather than trying
	// to advance an already-terminal task's state machine.
	if task.IsFinished() {
		return nil, nil
	}

	outcome, err := h.helper.dispatcher.OnCommandResult(task, cmd.CommandID, cmd.Result)
	if err != nil {
		return nil, err
	}
	if err := h.helper.applyOutcomeAndContinue(ctx, task, outcome); err != nil {
		return nil, err
	}
	return nil, nil
}
