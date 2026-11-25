package worker

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

const (
	defaultOutboxPollInterval = 1 * time.Second
	defaultOutboxBatchSize    = 100

	// outboxMaxBackoffShift caps the exponential backoff at 2^shift * poll
	// interval (with defaults: ~4 minutes).
	outboxMaxBackoffShift = 8
)

// OutboxRelay drains the resource_event_outbox table onto the event bus.
// Command handlers and the ImportWorker write event rows in the same
// transaction as their business change; the relay turns that into
// at-least-once delivery: rows stay pending until Kafka acknowledges them,
// so a Kafka outage or a crash after commit can no longer lose events.
//
// A single goroutine per process is intentional (same rationale as
// ImportWorker): rows are claimed with FOR UPDATE SKIP LOCKED, so multi-node
// deployment is safe without an external lock. Delivery is at-least-once —
// consumers must stay idempotent.
type OutboxRelay struct {
	repo      port.OutboxRepository
	publisher port.ResourceEventPublisher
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
	return &OutboxRelay{
		repo:      repo,
		publisher: publisher,
		interval:  interval,
		batchSize: batchSize,
	}
}

// Start begins the poll loop. It blocks until ctx is cancelled, making it
// suitable for launching as a goroutine: go relay.Start(ctx).
func (r *OutboxRelay) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{"component": "OutboxRelay"}, "outbox relay started")
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "OutboxRelay"}, "outbox relay stopped")
			return
		case <-ticker.C:
			r.processBatch(ctx)
		}
	}
}

// processBatch claims one batch, publishes each row, and marks outcomes.
// Publishing happens sequentially in claim (creation) order.
func (r *OutboxRelay) processBatch(ctx context.Context) {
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

	published := make([]string, 0, len(rows))
	for _, row := range rows {
		pubErr := r.publisher.Publish(ctx, port.ResourceEvent{
			EventType:  row.EventType,
			TenantID:   row.TenantID,
			ResourceID: row.ResourceID,
			// Stored payload is already JSON; RawMessage passes it through
			// the envelope marshalling unchanged.
			Payload: json.RawMessage(row.Payload),
		})
		if pubErr != nil {
			backoff := r.interval << min(row.Attempts, outboxMaxBackoffShift)
			if rerr := r.repo.Reschedule(ctx, row.ID, time.Now().Add(backoff), pubErr.Error()); rerr != nil {
				logging.Errorf(ctx, logrus.Fields{
					"component": "OutboxRelay",
					"event_id":  row.ID,
					"error":     rerr.Error(),
				}, "outbox relay: reschedule failed")
			}
			logging.Warnf(ctx, logrus.Fields{
				"component":  "OutboxRelay",
				"event_id":   row.ID,
				"event_type": row.EventType,
				"attempts":   row.Attempts,
				"error":      pubErr.Error(),
			}, "outbox relay: publish failed, will retry")
			continue
		}
		published = append(published, row.ID)
	}

	if err := r.repo.MarkPublished(ctx, published); err != nil {
		// Rows stay in 'publishing' and are reclaimed after the stale-claim
		// timeout; duplicates are possible, delivery is at-least-once.
		logging.Errorf(ctx, logrus.Fields{
			"component": "OutboxRelay",
			"error":     err.Error(),
		}, "outbox relay: mark published failed")
	}
}
