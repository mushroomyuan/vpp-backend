package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
)

// ErrInvalidCommandResult reports a command.completed event that cannot be
// applied because command_id or result is missing. Retrying cannot fix it.
var ErrInvalidCommandResult = errors.New("dispatch: invalid command result")

// HandleCommandResult is driven by the Kafka command-result consumer.
// It advances the task state machine for a single command outcome; the actual
// dispatch of any now-eligible command is done by driveTask after the commit.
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
	gateway appport.GatewayPort,
	publisher port.TaskEventPublisher,
	dispatcher *service.Dispatcher,
	metricsClient decorator.MetricsClient,
	commandMetrics appport.DispatchMetrics,
) HandleCommandResultHandler {
	if taskRepo == nil {
		panic("NewHandleCommandResultHandler: taskRepo is required")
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
	helper := newDispatchHelper(taskRepo, gateway, publisher, dispatcher)
	helper.metrics = commandMetrics
	return decorator.ApplyCommandDecorators[HandleCommandResult, any](
		handleCommandResultHandler{
			helper:  helper,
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

	task, err := h.helper.mutateByCommand(ctx, cmd.CommandID,
		func(task *model.DispatchTask, current *model.ControlCommand) (*service.CommandResultOutcome, error) {
			// A CancelTask may have finished the task while this command was in
			// flight. Its eventual result is moot — drop it (existing semantics).
			if task.Status != model.TaskStatusRunning {
				return nil, nil
			}
			// Terminal commands are sticky: duplicate or late Kafka events are
			// idempotent no-ops. A gateway terminal event is authoritative for
			// any non-terminal command (including Pending/Dispatching), so an
			// event that races the synchronous ExecuteCommand response is not
			// lost on ErrInvalidTransition.
			if current.IsTerminal() {
				return nil, nil
			}
			return h.helper.dispatcher.OnCommandResult(task, cmd.CommandID, cmd.Result)
		})
	if err != nil {
		return nil, err
	}
	if task == nil || task.Status != model.TaskStatusRunning {
		return nil, nil
	}
	// Reload-driven continuation dispatch: also resumes a previous attempt
	// whose commit succeeded but whose follow-up dispatch did not complete
	// (Kafka redelivery reaches here with the command already terminal).
	if err := h.helper.driveTask(ctx, task.ID); err != nil {
		return nil, err
	}
	return nil, nil
}
