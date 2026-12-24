package postgres

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const commandOutboxStaleClaimTimeout = 2 * time.Minute

type CommandOutboxRepository struct {
	pg *Postgres
}

func NewCommandOutboxRepository(pg *Postgres) *CommandOutboxRepository {
	return &CommandOutboxRepository{pg: pg}
}

type CommandOutboxBacklog struct {
	Pending int64
	Oldest  *time.Time
}

func (r *CommandOutboxRepository) ClaimCommandOutboxBatch(ctx context.Context, limit int) (results []CommandOutboxEventModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandOutboxRepository.ClaimCommandOutboxBatch", limit)
	defer func() { deferLog(nil, &err) }()
	now := time.Now()
	staleBefore := now.Add(-commandOutboxStaleClaimTimeout)
	tx := r.pg.DB().WithContext(ctx).Raw(`
		UPDATE command_event_outbox
		SET status = 'publishing', claimed_at = ?, attempts = attempts + 1
		WHERE id IN (
			SELECT id FROM command_event_outbox
			WHERE (status = 'pending' AND next_attempt_at <= ?)
			   OR (status = 'publishing' AND claimed_at < ?)
			ORDER BY created_at, id
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *
	`, now, now, staleBefore, limit).Scan(&results)
	return results, tx.Error
}

func (r *CommandOutboxRepository) MarkCommandOutboxPublished(ctx context.Context, ids []string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandOutboxRepository.MarkCommandOutboxPublished", len(ids))
	defer func() { deferLog(nil, &err) }()
	if len(ids) == 0 {
		return nil
	}
	now := time.Now()
	return r.pg.DB().WithContext(ctx).
		Model(&CommandOutboxEventModel{}).
		Where("id IN ? AND status = 'publishing'", ids).
		Updates(map[string]any{
			"status":       "published",
			"published_at": now,
			"claimed_at":   nil,
			"last_error":   "",
		}).Error
}

func (r *CommandOutboxRepository) MarkCommandOutboxDropped(ctx context.Context, id, lastErr string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandOutboxRepository.MarkCommandOutboxDropped", id)
	defer func() { deferLog(nil, &err) }()
	if len(lastErr) > 1024 {
		lastErr = lastErr[:1024]
	}
	now := time.Now()
	return r.pg.DB().WithContext(ctx).Exec(`
		UPDATE command_event_outbox
		SET status = 'dropped', dropped_at = ?, claimed_at = NULL, last_error = ?
		WHERE id = ? AND status = 'publishing'
	`, now, lastErr, id).Error
}

func (r *CommandOutboxRepository) RescheduleCommandOutboxEvent(ctx context.Context, id string, nextAttemptAt time.Time, lastErr string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandOutboxRepository.RescheduleCommandOutboxEvent", id)
	defer func() { deferLog(nil, &err) }()
	if len(lastErr) > 1024 {
		lastErr = lastErr[:1024]
	}
	return r.pg.DB().WithContext(ctx).
		Model(&CommandOutboxEventModel{}).
		Where("id = ? AND status = 'publishing'", id).
		Updates(map[string]any{
			"status":          "pending",
			"next_attempt_at": nextAttemptAt,
			"claimed_at":      nil,
			"last_error":      lastErr,
		}).Error
}

func (r *CommandOutboxRepository) CommandOutboxBacklog(ctx context.Context) (backlog CommandOutboxBacklog, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandOutboxRepository.CommandOutboxBacklog")
	defer func() { deferLog(nil, &err) }()
	var row struct {
		Pending int64
		Oldest  *time.Time
	}
	if err := r.pg.DB().WithContext(ctx).Raw(`
		SELECT count(*) AS pending, min(created_at) AS oldest
		FROM command_event_outbox
		WHERE status IN ('pending', 'publishing')
	`).Scan(&row).Error; err != nil {
		return CommandOutboxBacklog{}, err
	}
	return CommandOutboxBacklog{Pending: row.Pending, Oldest: row.Oldest}, nil
}
