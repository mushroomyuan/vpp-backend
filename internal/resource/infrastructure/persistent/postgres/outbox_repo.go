package postgres

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

// outboxStaleClaimTimeout is how long a row may stay in 'publishing' before it
// is considered abandoned (relay crashed mid-batch) and eligible for reclaim.
const outboxStaleClaimTimeout = 2 * time.Minute

// OutboxRepository persists and claims resource_event_outbox rows. Writers use
// InsertOutboxEventsTx inside their business transaction; the OutboxRelay uses
// the claim/mark methods to drain the table onto Kafka.
type OutboxRepository struct {
	pg *Postgres
}

func NewOutboxRepository(pg *Postgres) *OutboxRepository {
	return &OutboxRepository{pg: pg}
}

// InsertOutboxEventsTx appends outbox rows inside an existing transaction.
// It is the write-side half of the transactional outbox: the row commits iff
// the business change commits.
func InsertOutboxEventsTx(ctx context.Context, tx *gorm.DB, events []OutboxEventModel) error {
	if len(events) == 0 {
		return nil
	}
	return tx.WithContext(ctx).Create(&events).Error
}

// ClaimOutboxBatch atomically moves up to limit due rows to 'publishing' and
// returns them. A row is claimable when it is pending and next_attempt_at has
// passed, or when it has been stuck in 'publishing' beyond the stale-claim
// timeout (relay crash recovery). Implemented as a single UPDATE over a
// FOR UPDATE SKIP LOCKED candidate set, safe under multi-node deployment.
func (r *OutboxRepository) ClaimOutboxBatch(ctx context.Context, limit int) (results []OutboxEventModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "OutboxRepository.ClaimOutboxBatch", limit)
	defer func() { deferLog(nil, &err) }()
	now := time.Now()
	staleBefore := now.Add(-outboxStaleClaimTimeout)
	tx := r.pg.DB().WithContext(ctx).Raw(`
		UPDATE resource_event_outbox
		SET    status = 'publishing', claimed_at = ?, attempts = attempts + 1
		WHERE  id IN (
			SELECT id FROM resource_event_outbox
			WHERE  (status = 'pending' AND next_attempt_at <= ?)
			   OR  (status = 'publishing' AND claimed_at < ?)
			ORDER BY created_at, id
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *
	`, now, now, staleBefore, limit).Scan(&results)
	return results, tx.Error
}

// MarkOutboxPublished transitions rows to terminal 'published' after the relay
// successfully wrote them to Kafka.
func (r *OutboxRepository) MarkOutboxPublished(ctx context.Context, ids []string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "OutboxRepository.MarkOutboxPublished", len(ids))
	defer func() { deferLog(nil, &err) }()
	if len(ids) == 0 {
		return nil
	}
	now := time.Now()
	return r.pg.DB().WithContext(ctx).
		Model(&OutboxEventModel{}).
		Where("id IN ? AND status = 'publishing'", ids).
		Updates(map[string]any{
			"status":       "published",
			"published_at": now,
			"last_error":   "",
		}).Error
}

// RescheduleOutboxEvent returns a failed row to 'pending' with a backoff delay.
func (r *OutboxRepository) RescheduleOutboxEvent(ctx context.Context, id string, nextAttemptAt time.Time, lastErr string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "OutboxRepository.RescheduleOutboxEvent", id)
	defer func() { deferLog(nil, &err) }()
	if len(lastErr) > 1024 {
		lastErr = lastErr[:1024]
	}
	return r.pg.DB().WithContext(ctx).
		Model(&OutboxEventModel{}).
		Where("id = ? AND status = 'publishing'", id).
		Updates(map[string]any{
			"status":          "pending",
			"next_attempt_at": nextAttemptAt,
			"last_error":      lastErr,
		}).Error
}
