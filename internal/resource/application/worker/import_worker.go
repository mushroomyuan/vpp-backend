package worker

import (
	"context"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

const (
	defaultPollInterval = 5 * time.Second

	// DefaultShutdownGrace bounds how long shutdown waits for an in-flight
	// job before interrupting it. Must stay below the 30 s shutdown deadline
	// in server.go so the Kafka flush still gets time.
	DefaultShutdownGrace = 20 * time.Second
)

// ImportWorker is a background goroutine that polls import_jobs for pending
// work, dispatches each job to the appropriate Executor, and updates the final
// status. A single goroutine per process is intentional: for the VPP MVP
// scale this is sufficient, and it avoids the complexity of a concurrent
// worker pool while still being safe under multi-node deployment (the DB-level
// SELECT FOR UPDATE SKIP LOCKED prevents two pods from running the same job).
type ImportWorker struct {
	jobRepo   port.JobRepository
	executors ExecutorRegistry
	interval  time.Duration
	grace     time.Duration

	// execCancel cancels the context of the in-flight job execution. It is
	// detached from the poll context so that a shutdown signal only stops
	// claiming new jobs; the running job finishes unless Interrupt is called.
	mu         sync.Mutex
	execCancel context.CancelFunc
}

type ImportWorkerConfig struct {
	// PollInterval controls how often the worker checks for new pending jobs.
	// Defaults to 5 s when zero.
	PollInterval time.Duration
	// ShutdownGrace bounds how long the server waits for an in-flight job to
	// finish during graceful shutdown before calling Interrupt. Defaults to
	// DefaultShutdownGrace when zero.
	ShutdownGrace time.Duration
}

func NewImportWorker(
	jobRepo port.JobRepository,
	executors ExecutorRegistry,
	cfg ImportWorkerConfig,
) *ImportWorker {
	interval := cfg.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	grace := cfg.ShutdownGrace
	if grace <= 0 {
		grace = DefaultShutdownGrace
	}
	return &ImportWorker{
		jobRepo:   jobRepo,
		executors: executors,
		interval:  interval,
		grace:     grace,
	}
}

// ShutdownGrace returns how long shutdown should wait for an in-flight job
// before interrupting it.
func (w *ImportWorker) ShutdownGrace() time.Duration {
	return w.grace
}

// Interrupt cancels the context of the in-flight job execution, if any. The
// job then fails fast and stays in running state if its final Save is also
// interrupted — the stuck-job reclaim picks it up after restart. Calling
// Interrupt when no job is running is a no-op.
func (w *ImportWorker) Interrupt() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.execCancel != nil {
		w.execCancel()
	}
}

// Start begins the poll loop. It blocks until ctx is cancelled **and** any
// in-flight job has finished, making it suitable for launching as a
// goroutine: go worker.Start(ctx). Cancelling ctx stops claiming new jobs
// but does not cancel the running one — call Interrupt for that.
func (w *ImportWorker) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{"component": "ImportWorker"}, "import worker started")
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "ImportWorker"}, "import worker stopped")
			return
		case <-ticker.C:
			w.processNext(ctx)
		}
	}
}

// processNext claims and executes at most one pending job per tick.
// If there is no pending work it returns immediately without logging.
func (w *ImportWorker) processNext(ctx context.Context) {
	job, err := w.jobRepo.ClaimPending(ctx)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "ImportWorker",
			"error":     err.Error(),
		}, "import worker: claim pending job failed")
		return
	}
	if job == nil {
		return // no pending work
	}

	fields := logrus.Fields{
		"component": "ImportWorker",
		"job_id":    job.ID,
		"operation": job.OperationType,
		"target":    job.TargetType,
		"attempt":   job.Attempts,
	}
	logging.Infof(ctx, fields, "import worker: executing job")

	executor, err := w.executors.Get(job.Kind())
	if err != nil {
		fields["error"] = err.Error()
		logging.Errorf(ctx, fields, "import worker: no executor for job type")
		job.Fail(err.Error())
		_ = w.jobRepo.Save(ctx, job)
		return
	}

	// Detach the execution from the poll context: cancelling ctx (shutdown)
	// only stops claiming new jobs, the in-flight job runs to completion —
	// that is what makes "graceful shutdown waits for the current task" true.
	// context.WithoutCancel keeps trace/logging values but drops cancellation;
	// the server can still force-cancel via Interrupt once the grace expires.
	execCtx, execCancel := context.WithCancel(context.WithoutCancel(ctx))
	w.mu.Lock()
	w.execCancel = execCancel
	w.mu.Unlock()
	defer func() {
		execCancel()
		w.mu.Lock()
		w.execCancel = nil
		w.mu.Unlock()
	}()

	resultJSON, execErr := executor.Execute(execCtx, job)
	if execErr != nil {
		fields["error"] = execErr.Error()
		logging.Errorf(ctx, fields, "import worker: job execution failed")
		job.Fail(execErr.Error())
		_ = w.jobRepo.Save(execCtx, job)
		return
	}

	job.Complete(job.Total, job.Succeeded, job.FailedCount, resultJSON)
	// The import.completed event rides the same transaction as the job's
	// success state (transactional outbox); the OutboxRelay delivers it.
	var events []port.ResourceEvent
	if job.OperationType == model.JobOperationImport {
		events = append(events, importCompletedEvent(job))
	}
	if err := w.jobRepo.Save(execCtx, job, events...); err != nil {
		fields["error"] = err.Error()
		logging.Errorf(ctx, fields, "import worker: failed to mark job complete")
		return
	}

	delete(fields, "error")
	logging.Infof(ctx, fields, "import worker: job completed")
}

// importCompletedEvent builds the resource.import.completed event for a
// successfully finished import job.
func importCompletedEvent(job *model.Job) port.ResourceEvent {
	return port.ResourceEvent{
		EventType:  platEvent.TypeImportCompleted,
		TenantID:   job.TenantID,
		ResourceID: job.ID,
		Payload: platEvent.ImportCompletedPayload{
			JobID:      job.ID,
			TenantID:   job.TenantID,
			Operation:  string(job.OperationType),
			TargetType: string(job.TargetType),
			Total:      job.Total,
			Succeeded:  job.Succeeded,
			Failed:     job.FailedCount,
		},
	}
}
