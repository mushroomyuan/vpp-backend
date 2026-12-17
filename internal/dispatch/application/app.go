package application

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/application/command"
	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/application/query"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"golang.org/x/time/rate"
)

// Application is the composition root of the dispatch use-case layer.
// Inbound adapters (gRPC, Kafka consumer) depend only on this struct.
type Application struct {
	Commands       Commands
	Queries        Queries
	TimeoutScanner *command.TimeoutScanner
}

type Commands struct {
	SubmitTask          command.SubmitTaskHandler
	CancelTask          command.CancelTaskHandler
	HandleCommandResult command.HandleCommandResultHandler
}

type Queries struct {
	GetTask query.GetTaskHandler
}

// Dependencies groups all outbound port implementations required by the
// application. The composition root (server.go) assembles this from concrete
// adapter implementations.
type Dependencies struct {
	// TaskRepo is the single aggregate repository (read + version-guarded Apply
	// + reconciliation scan queries). Action/command writes are part of Apply.
	TaskRepo  port.TaskRepository
	Gateway   appport.GatewayPort
	Publisher port.TaskEventPublisher

	// Metrics is optional; pass nil to disable metrics decoration.
	Metrics decorator.MetricsClient
	// CommandMetrics is optional; pass nil to disable dispatch/reconcile counters.
	CommandMetrics appport.DispatchMetrics

	// SubmitTaskLimiter / CancelTaskLimiter are optional; pass nil to
	// disable rate limiting for the corresponding RPC (see
	// platform/decorator.WithRateLimiter).
	SubmitTaskLimiter *rate.Limiter
	CancelTaskLimiter *rate.Limiter

	TimeoutScanInterval   time.Duration // default 10s; also the accepted-command reconciliation cadence
	DefaultCommandTimeout time.Duration // default 30s; per-attempt acceptance wait budget
	DefaultMaxRetries     int           // default 3; retries only after confirmed non-acceptance
	// ExecutionWaitLimit is the observation threshold for accepted commands
	// that have not reached a terminal state. Exceeding it only alerts (metric
	// + log) and keeps polling: it never fails or re-dispatches the command.
	// Zero disables the observation.
	ExecutionWaitLimit time.Duration
}

func NewApplication(deps Dependencies) Application {
	if deps.TaskRepo == nil {
		panic("NewApplication: TaskRepo is required")
	}
	if deps.Gateway == nil {
		panic("NewApplication: Gateway is required")
	}
	if deps.Publisher == nil {
		panic("NewApplication: Publisher is required")
	}
	if deps.TimeoutScanInterval <= 0 {
		deps.TimeoutScanInterval = 10 * time.Second
	}
	if deps.DefaultCommandTimeout <= 0 {
		deps.DefaultCommandTimeout = 30 * time.Second
	}
	if deps.DefaultMaxRetries <= 0 {
		deps.DefaultMaxRetries = 3
	}

	dispatcher := service.NewDispatcher()
	validator := service.NewValidator()

	return Application{
		Commands: Commands{
			SubmitTask: command.NewSubmitTaskHandler(
				deps.TaskRepo,
				deps.Gateway,
				deps.Publisher,
				dispatcher,
				validator,
				deps.DefaultCommandTimeout,
				deps.DefaultMaxRetries,
				deps.Metrics,
				deps.CommandMetrics,
				decorator.WithRateLimiter[command.SubmitTask, *command.SubmitTaskResult](deps.SubmitTaskLimiter),
			),
			CancelTask: command.NewCancelTaskHandler(
				deps.TaskRepo,
				deps.Gateway,
				deps.Publisher,
				dispatcher,
				deps.Metrics,
				deps.CommandMetrics,
				decorator.WithRateLimiter[command.CancelTask, *command.CancelTaskResult](deps.CancelTaskLimiter),
			),
			HandleCommandResult: command.NewHandleCommandResultHandler(
				deps.TaskRepo,
				deps.Gateway,
				deps.Publisher,
				dispatcher,
				deps.Metrics,
				deps.CommandMetrics,
			),
		},
		Queries: Queries{
			GetTask: query.NewGetTaskHandler(deps.TaskRepo, deps.Metrics),
		},
		TimeoutScanner: command.NewTimeoutScanner(
			deps.TaskRepo,
			deps.Gateway,
			deps.Publisher,
			dispatcher,
			deps.TimeoutScanInterval,
			deps.ExecutionWaitLimit,
			deps.CommandMetrics,
		),
	}
}
