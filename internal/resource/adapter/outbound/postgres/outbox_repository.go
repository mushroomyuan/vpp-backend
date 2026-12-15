package postgres

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"
)

// OutboxRepositoryPostgres adapts the infra outbox store to port.OutboxRepository
// for the OutboxRelay.
type OutboxRepositoryPostgres struct {
	repo *postgres.OutboxRepository
}

func NewOutboxRepositoryPostgres(repo *postgres.OutboxRepository) *OutboxRepositoryPostgres {
	if repo == nil {
		panic("NewOutboxRepositoryPostgres: repo is required")
	}
	return &OutboxRepositoryPostgres{repo: repo}
}

var _ port.OutboxRepository = (*OutboxRepositoryPostgres)(nil)

func (r *OutboxRepositoryPostgres) ClaimBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error) {
	rows, err := r.repo.ClaimOutboxBatch(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]model.OutboxEvent, 0, len(rows))
	for _, row := range rows {
		out = append(out, model.OutboxEvent{
			ID:             row.ID,
			TenantID:       row.TenantID,
			EventType:      row.EventType,
			ResourceID:     row.ResourceID,
			Payload:        row.Payload,
			SubjectVersion: row.SubjectVersion,
			Attempts:       row.Attempts,
			CreatedAt:      row.CreatedAt,
		})
	}
	return out, nil
}

func (r *OutboxRepositoryPostgres) MarkPublished(ctx context.Context, ids []string) error {
	return r.repo.MarkOutboxPublished(ctx, ids)
}

func (r *OutboxRepositoryPostgres) MarkDropped(ctx context.Context, id string, lastError string) error {
	return r.repo.MarkOutboxDropped(ctx, id, lastError)
}

func (r *OutboxRepositoryPostgres) Reschedule(ctx context.Context, id string, nextAttemptAt time.Time, lastError string) error {
	return r.repo.RescheduleOutboxEvent(ctx, id, nextAttemptAt, lastError)
}

func (r *OutboxRepositoryPostgres) Backlog(ctx context.Context) (model.OutboxBacklog, error) {
	backlog, err := r.repo.OutboxBacklog(ctx)
	if err != nil {
		return model.OutboxBacklog{}, err
	}
	return model.OutboxBacklog{
		Pending:         backlog.Pending,
		OldestCreatedAt: backlog.Oldest,
	}, nil
}
