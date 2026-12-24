package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const (
	defaultCommandExecutionPollInterval = time.Second
	defaultCommandExecutionLease        = 30 * time.Second
	defaultCommandExecutionTimeout      = 5 * time.Second
	defaultCommandExecutionRetryMin     = time.Second
	defaultCommandExecutionRetryMax     = 5 * time.Minute
	defaultCommandExecutionBatch        = 100
	commandExecutionPersistTimeout      = 5 * time.Second
)

type CommandExecutorConfig struct {
	PollInterval   time.Duration
	Lease          time.Duration
	AttemptTimeout time.Duration
	RetryMin       time.Duration
	RetryMax       time.Duration
	BatchSize      int
}

type CommandExecutorMetrics interface {
	Claimed()
	Attempt(result string)
	RetryScheduled()
}

type noopCommandExecutorMetrics struct{}

func (noopCommandExecutorMetrics) Claimed()        {}
func (noopCommandExecutorMetrics) Attempt(string)  {}
func (noopCommandExecutorMetrics) RetryScheduled() {}

// CommandExecutor is the only component that calls EMS for accepted commands.
// It claims one durable record at a time, sends it under a lease, and records
// the terminal state with the same lease token. An unknown result releases the
// lease with backoff; a crash leaves the lease to expire and be reclaimed.
type CommandExecutor struct {
	repo    port.CommandExecutionRepository
	ems     port.EMSClient
	cfg     CommandExecutorConfig
	metrics CommandExecutorMetrics
}

func NewCommandExecutor(
	repo port.CommandExecutionRepository,
	ems port.EMSClient,
	cfg CommandExecutorConfig,
	metrics CommandExecutorMetrics,
) *CommandExecutor {
	if repo == nil {
		panic("NewCommandExecutor: repo is required")
	}
	if ems == nil {
		panic("NewCommandExecutor: ems is required")
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultCommandExecutionPollInterval
	}
	if cfg.Lease <= 0 {
		cfg.Lease = defaultCommandExecutionLease
	}
	if cfg.AttemptTimeout <= 0 {
		cfg.AttemptTimeout = defaultCommandExecutionTimeout
	}
	if cfg.RetryMin <= 0 {
		cfg.RetryMin = defaultCommandExecutionRetryMin
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = defaultCommandExecutionRetryMax
	}
	if cfg.RetryMax < cfg.RetryMin {
		cfg.RetryMax = cfg.RetryMin
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultCommandExecutionBatch
	}
	if metrics == nil {
		metrics = noopCommandExecutorMetrics{}
	}
	return &CommandExecutor{repo: repo, ems: ems, cfg: cfg, metrics: metrics}
}

func (e *CommandExecutor) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{"component": "CommandExecutor"}, "command execution worker started")
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "CommandExecutor"}, "command execution worker stopped")
			return
		case <-ticker.C:
			e.process(ctx)
		}
	}
}

func (e *CommandExecutor) process(ctx context.Context) {
	for i := 0; i < e.cfg.BatchSize; i++ {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		execution, claimed, err := e.repo.ClaimNextDue(ctx, now, e.cfg.Lease)
		if err != nil {
			logging.Errorf(ctx, logrus.Fields{
				"component": "CommandExecutor", "error": err.Error(),
			}, "claim due command failed")
			return
		}
		if !claimed {
			return
		}
		e.metrics.Claimed()
		if err := e.execute(ctx, execution); err != nil {
			logging.Errorf(ctx, logrus.Fields{
				"component": "CommandExecutor", "command_id": execution.CommandID, "error": err.Error(),
			}, "execute claimed command failed")
		}
	}
}

func (e *CommandExecutor) execute(ctx context.Context, execution *model.CommandExecution) error {
	if !e.ems.IdempotentSubmit(execution.ExternalSystem) {
		return e.releaseRetry(execution, time.Now(), fmt.Errorf("adapter %q cannot safely retry", execution.ExternalSystem))
	}

	attemptCtx, cancel := context.WithTimeout(ctx, e.cfg.AttemptTimeout)
	err := e.ems.SendCommand(
		attemptCtx, execution.CommandID, execution.ExternalSystem, execution.ExternalID,
		execution.TargetAddress, execution.TargetValue,
	)
	cancel()
	now := time.Now()

	if err == nil {
		e.metrics.Attempt("succeeded")
		if err := execution.MarkSucceeded(now); err != nil {
			return err
		}
		return e.completeTerminal(ctx, execution)
	}

	var rejected *port.EMSRejectedError
	if errors.As(err, &rejected) {
		e.metrics.Attempt("rejected")
		if markErr := execution.MarkFailed(rejected.Code, rejected.Message, now); markErr != nil {
			return markErr
		}
		return e.completeTerminal(ctx, execution)
	}

	e.metrics.Attempt("unknown")
	return e.releaseRetry(execution, now, err)
}

func (e *CommandExecutor) completeTerminal(ctx context.Context, execution *model.CommandExecution) error {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandExecutionPersistTimeout)
	defer cancel()
	applied, err := e.repo.CompleteTerminal(persistCtx, execution, execution.LeaseToken)
	if err != nil {
		return fmt.Errorf("persist command terminal: %w", err)
	}
	if !applied {
		logging.Warnf(ctx, logrus.Fields{
			"component": "CommandExecutor", "command_id": execution.CommandID, "lease_token": execution.LeaseToken,
		}, "command terminal write lost its lease; newer owner is authoritative")
	}
	return nil
}

func (e *CommandExecutor) releaseRetry(execution *model.CommandExecution, now time.Time, cause error) error {
	next := now.Add(e.retryDelay(execution.AttemptCount))
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), commandExecutionPersistTimeout)
	defer cancel()
	applied, err := e.repo.ReleaseForRetry(persistCtx, execution, execution.LeaseToken, next, cause.Error())
	if err != nil {
		return fmt.Errorf("release command lease: %w", err)
	}
	if !applied {
		return nil
	}
	e.metrics.RetryScheduled()
	logging.Warnf(context.Background(), logrus.Fields{
		"component": "CommandExecutor", "command_id": execution.CommandID,
		"attempts": execution.AttemptCount, "next_attempt_at": next, "error": cause.Error(),
	}, "command execution result unknown; scheduled retry")
	return nil
}

func (e *CommandExecutor) retryDelay(attemptCount int) time.Duration {
	delay := e.cfg.RetryMin
	for i := 1; i < attemptCount && delay < e.cfg.RetryMax; i++ {
		delay *= 2
	}
	if delay > e.cfg.RetryMax {
		return e.cfg.RetryMax
	}
	return delay
}
