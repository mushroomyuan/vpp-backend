package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const (
	defaultCommandOutboxPollInterval = time.Second
	defaultCommandOutboxBatchSize    = 100
	commandOutboxMaxBackoffShift     = 8
	commandOutboxStatsInterval       = 30 * time.Second
)

type CommandOutboxRelay struct {
	repo      port.CommandOutboxRepository
	publisher port.CommandEventPublisher
	metrics   CommandOutboxMetrics
	interval  time.Duration
	batchSize int
}

type CommandOutboxRelayConfig struct {
	PollInterval time.Duration
	BatchSize    int
}

func NewCommandOutboxRelay(
	repo port.CommandOutboxRepository,
	publisher port.CommandEventPublisher,
	cfg CommandOutboxRelayConfig,
	metrics CommandOutboxMetrics,
) *CommandOutboxRelay {
	if repo == nil {
		panic("NewCommandOutboxRelay: repo is required")
	}
	if publisher == nil {
		panic("NewCommandOutboxRelay: publisher is required")
	}
	interval := cfg.PollInterval
	if interval <= 0 {
		interval = defaultCommandOutboxPollInterval
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultCommandOutboxBatchSize
	}
	if metrics == nil {
		metrics = noopCommandOutboxMetrics{}
	}
	return &CommandOutboxRelay{repo: repo, publisher: publisher, metrics: metrics, interval: interval, batchSize: batchSize}
}

func (r *CommandOutboxRelay) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{"component": "CommandOutboxRelay"}, "command outbox relay started")
	if !r.publisher.Enabled() {
		logging.Warnf(ctx, logrus.Fields{"component": "CommandOutboxRelay"},
			"command outbox relay is idle: events stay pending until kafka.brokers is set")
	}
	r.refreshBacklog(ctx)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	statsTicker := time.NewTicker(commandOutboxStatsInterval)
	defer statsTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "CommandOutboxRelay"}, "command outbox relay stopped")
			return
		case <-ticker.C:
			r.processBatch(ctx)
		case <-statsTicker.C:
			r.refreshBacklog(ctx)
		}
	}
}

func (r *CommandOutboxRelay) processBatch(ctx context.Context) {
	if !r.publisher.Enabled() {
		return
	}
	rows, err := r.repo.ClaimBatch(ctx, r.batchSize)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{"component": "CommandOutboxRelay", "error": err.Error()}, "command outbox claim failed")
		return
	}
	if len(rows) == 0 {
		return
	}
	r.metrics.Claimed(len(rows))

	outcomes, pubErr := r.publisher.PublishBatch(ctx, rows)
	if pubErr == nil && len(outcomes) != len(rows) {
		pubErr = fmt.Errorf("publisher returned %d outcomes for %d events", len(outcomes), len(rows))
	}
	if pubErr != nil {
		for _, row := range rows {
			r.reschedule(ctx, row, pubErr)
		}
		logging.Warnf(ctx, logrus.Fields{
			"component": "CommandOutboxRelay", "rows": len(rows), "error": pubErr.Error(),
		}, "command outbox batch publish failed")
		return
	}

	published := make([]string, 0, len(rows))
	for i, row := range rows {
		outcome := outcomes[i]
		switch {
		case outcome == nil:
			published = append(published, row.ID)
		case port.IsPermanentCommandPublishError(outcome):
			if err := r.repo.MarkDropped(ctx, row.ID, outcome.Error()); err != nil {
				logging.Errorf(ctx, logrus.Fields{
					"component": "CommandOutboxRelay", "event_id": row.ID, "error": err.Error(),
				}, "command outbox mark dropped failed")
				continue
			}
			r.metrics.Dropped(1)
			logging.Warnf(ctx, logrus.Fields{
				"component": "CommandOutboxRelay", "event_id": row.ID, "command_id": row.CommandID,
				"tenant_id": row.TenantID, "error": outcome.Error(),
			}, "command outbox dropped permanently invalid event")
		default:
			r.reschedule(ctx, row, outcome)
		}
	}
	if len(published) == 0 {
		return
	}
	if err := r.repo.MarkPublished(ctx, published); err != nil {
		logging.Errorf(ctx, logrus.Fields{"component": "CommandOutboxRelay", "error": err.Error()},
			"command outbox mark published failed; acknowledged rows will be reclaimed")
		return
	}
	r.metrics.Published(len(published))
}

func (r *CommandOutboxRelay) reschedule(ctx context.Context, row model.CommandOutboxEvent, cause error) {
	backoff := r.interval << min(row.Attempts, commandOutboxMaxBackoffShift)
	if err := r.repo.Reschedule(ctx, row.ID, time.Now().Add(backoff), cause.Error()); err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "CommandOutboxRelay", "event_id": row.ID, "error": err.Error(),
		}, "command outbox reschedule failed")
		return
	}
	r.metrics.Failed(1)
	logging.Warnf(ctx, logrus.Fields{
		"component": "CommandOutboxRelay", "event_id": row.ID, "command_id": row.CommandID,
		"tenant_id": row.TenantID, "attempts": row.Attempts, "error": cause.Error(),
	}, "command outbox publish failed, will retry")
}

func (r *CommandOutboxRelay) refreshBacklog(ctx context.Context) {
	backlog, err := r.repo.Backlog(ctx)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{"component": "CommandOutboxRelay", "error": err.Error()}, "command outbox backlog query failed")
		return
	}
	var age time.Duration
	if backlog.OldestCreatedAt != nil {
		age = max(time.Since(*backlog.OldestCreatedAt), 0)
	}
	r.metrics.SetBacklog(backlog.Pending, age)
}
