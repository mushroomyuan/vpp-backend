package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

const (
	defaultOutboxPollInterval = 1 * time.Second
	defaultOutboxBatchSize    = 100

	// outboxMaxBackoffShift caps the exponential backoff at 2^shift * poll
	// interval (with defaults: ~4 minutes).
	outboxMaxBackoffShift = 8

	// outboxStatsInterval bounds how often the relay scans the outbox table for
	// backlog gauges. The scan is index-only, but it must not run on every tick.
	outboxStatsInterval = 30 * time.Second
)

// OutboxRelay drains the resource_event_outbox table onto the event bus.
// Command handlers write event rows in the same transaction as their business
// change; the relay turns that into at-least-once delivery with no invented
// success:
//
//   - rows are marked 'published' only after the broker acknowledged them;
//   - with no event bus configured it claims nothing, so rows stay 'pending' and
//     are delivered once brokers are set (nothing is silently discarded);
//   - rows are marked 'dropped' only when the event can never be published
//     (unmarshalable payload, oversize record), so a poison row cannot starve
//     the backlog behind it;
//   - transient failures are retried with capped exponential backoff.
//
// A single goroutine per process is intentional: rows are claimed with
// FOR UPDATE SKIP LOCKED, so multi-node deployment is safe without an external
// lock. Delivery is at-least-once — consumers must stay idempotent.
type OutboxRelay struct {
	repo      port.OutboxRepository
	publisher port.ResourceEventPublisher
	metrics   Metrics
	interval  time.Duration
	batchSize int
}

type OutboxRelayConfig struct {
	// PollInterval controls how often the relay checks for due events.
	// Defaults to 1 s when zero.
	PollInterval time.Duration
	// BatchSize caps rows claimed per tick. Defaults to 100 when zero.
	BatchSize int
}

func NewOutboxRelay(
	repo port.OutboxRepository,
	publisher port.ResourceEventPublisher,
	cfg OutboxRelayConfig,
	metrics Metrics,
) *OutboxRelay {
	if repo == nil {
		panic("NewOutboxRelay parameter repo is nil")
	}
	if publisher == nil {
		panic("NewOutboxRelay parameter publisher is nil")
	}
	interval := cfg.PollInterval
	if interval <= 0 {
		interval = defaultOutboxPollInterval
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultOutboxBatchSize
	}
	if metrics == nil {
		metrics = noopMetrics{}
	}
	return &OutboxRelay{
		repo:      repo,
		publisher: publisher,
		metrics:   metrics,
		interval:  interval,
		batchSize: batchSize,
	}
}

// Start begins the poll loop. It blocks until ctx is cancelled, making it
// suitable for launching as a goroutine: go relay.Start(ctx).
func (r *OutboxRelay) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{"component": "OutboxRelay"}, "outbox relay started")
	if !r.publisher.Enabled() {
		logging.Warnf(ctx, logrus.Fields{"component": "OutboxRelay"},
			"outbox relay is idle: no event bus configured, events stay pending until kafka.brokers is set")
	}
	r.refreshBacklog(ctx)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	statsTicker := time.NewTicker(outboxStatsInterval)
	defer statsTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "OutboxRelay"}, "outbox relay stopped")
			return
		case <-ticker.C:
			r.processBatch(ctx)
		case <-statsTicker.C:
			r.refreshBacklog(ctx)
		}
	}
}

// processBatch claims one batch, publishes it in a single acknowledged call, and
// records one outcome per row.
func (r *OutboxRelay) processBatch(ctx context.Context) {
	if !r.publisher.Enabled() {
		// No event bus: claiming would only move rows to 'publishing' with
		// nowhere to send them. Leaving them pending keeps the outbox the single
		// source of truth for undelivered events.
		return
	}

	rows, err := r.repo.ClaimBatch(ctx, r.batchSize)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"error":     err.Error(),
		}, "outbox relay: claim batch failed")
		return
	}
	if len(rows) == 0 {
		return
	}
	r.metrics.Claimed(len(rows))

	events := make([]port.ResourceEvent, len(rows))
	for i, row := range rows {
		events[i] = port.ResourceEvent{
			EventType:  row.EventType,
			TenantID:   row.TenantID,
			ResourceID: row.ResourceID,
			// Stored payload is already JSON; RawMessage passes it through
			// the envelope marshalling unchanged.
			Payload: json.RawMessage(row.Payload),
			Version: row.SubjectVersion,
		}
	}

	outcomes, pubErr := r.publisher.PublishBatch(ctx, events)
	if pubErr == nil && len(outcomes) != len(rows) {
		// A publisher must report one outcome per event. Anything else is a bug,
		// and must never be recorded as delivered.
		pubErr = fmt.Errorf("publisher returned %d outcomes for %d events", len(outcomes), len(rows))
	}
	if pubErr != nil {
		// Nothing was acknowledged: every claimed row goes back to 'pending'.
		for _, row := range rows {
			r.reschedule(ctx, row, pubErr)
		}
		logging.Warnf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"rows":      len(rows),
			"error":     pubErr.Error(),
		}, "outbox relay: batch publish failed, all rows will be retried")
		return
	}

	published := make([]string, 0, len(rows))
	for i, row := range rows {
		outcome := outcomes[i]
		switch {
		case outcome == nil:
			published = append(published, row.ID)
		case port.IsPermanent(outcome):
			if err := r.repo.MarkDropped(ctx, row.ID, outcome.Error()); err != nil {
				logging.Errorf(ctx, logrus.Fields{
					"component": "OutboxRelay",
					"event_id":  row.ID,
					"error":     err.Error(),
				}, "outbox relay: mark dropped failed")
				continue
			}
			r.metrics.Dropped(1)
			logging.Warnf(ctx, logrus.Fields{
				"component":  "OutboxRelay",
				"event_id":   row.ID,
				"event_type": row.EventType,
				"error":      outcome.Error(),
			}, "outbox relay: dropped an event that can never be published")
		default:
			r.reschedule(ctx, row, outcome)
		}
	}

	if len(published) == 0 {
		return
	}
	if err := r.repo.MarkPublished(ctx, published); err != nil {
		// Rows stay in 'publishing' and are reclaimed after the stale-claim
		// timeout; duplicates are possible, delivery is at-least-once.
		logging.Errorf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"error":     err.Error(),
		}, "outbox relay: mark published failed")
		return
	}
	r.metrics.Published(len(published))
}

// reschedule returns a row to 'pending' with capped exponential backoff.
func (r *OutboxRelay) reschedule(ctx context.Context, row model.OutboxEvent, cause error) {
	backoff := r.interval << min(row.Attempts, outboxMaxBackoffShift)
	if err := r.repo.Reschedule(ctx, row.ID, time.Now().Add(backoff), cause.Error()); err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"event_id":  row.ID,
			"error":     err.Error(),
		}, "outbox relay: reschedule failed")
		return
	}
	r.metrics.Failed(1)
	logging.Warnf(ctx, logrus.Fields{
		"component":  "OutboxRelay",
		"event_id":   row.ID,
		"event_type": row.EventType,
		"attempts":   row.Attempts,
		"error":      cause.Error(),
	}, "outbox relay: publish failed, will retry")
}

// refreshBacklog exports the undelivered tail as gauges.
func (r *OutboxRelay) refreshBacklog(ctx context.Context) {
	backlog, err := r.repo.Backlog(ctx)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"error":     err.Error(),
		}, "outbox relay: backlog query failed")
		return
	}
	var age time.Duration
	if backlog.OldestCreatedAt != nil {
		age = time.Since(*backlog.OldestCreatedAt)
	}
	r.metrics.SetBacklog(backlog.Pending, age)
}
