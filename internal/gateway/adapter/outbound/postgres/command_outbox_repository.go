package postgres

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	infrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
)

type CommandOutboxRepositoryPostgres struct {
	repo *infrapg.CommandOutboxRepository
}

func NewCommandOutboxRepositoryPostgres(repo *infrapg.CommandOutboxRepository) *CommandOutboxRepositoryPostgres {
	if repo == nil {
		panic("NewCommandOutboxRepositoryPostgres: repo is required")
	}
	return &CommandOutboxRepositoryPostgres{repo: repo}
}

var _ port.CommandOutboxRepository = (*CommandOutboxRepositoryPostgres)(nil)

func (r *CommandOutboxRepositoryPostgres) ClaimBatch(ctx context.Context, limit int) ([]model.CommandOutboxEvent, error) {
	rows, err := r.repo.ClaimCommandOutboxBatch(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]model.CommandOutboxEvent, 0, len(rows))
	for _, row := range rows {
		out = append(out, model.CommandOutboxEvent{
			ID:         row.ID,
			CommandID:  row.CommandID,
			TenantID:   row.TenantID,
			EventType:  row.EventType,
			Payload:    row.Payload,
			OccurredAt: row.OccurredAt,
			Attempts:   row.Attempts,
			CreatedAt:  row.CreatedAt,
		})
	}
	return out, nil
}

func (r *CommandOutboxRepositoryPostgres) MarkPublished(ctx context.Context, ids []string) error {
	return r.repo.MarkCommandOutboxPublished(ctx, ids)
}

func (r *CommandOutboxRepositoryPostgres) MarkDropped(ctx context.Context, id, lastError string) error {
	return r.repo.MarkCommandOutboxDropped(ctx, id, lastError)
}

func (r *CommandOutboxRepositoryPostgres) Reschedule(ctx context.Context, id string, nextAttemptAt time.Time, lastError string) error {
	return r.repo.RescheduleCommandOutboxEvent(ctx, id, nextAttemptAt, lastError)
}

func (r *CommandOutboxRepositoryPostgres) Backlog(ctx context.Context) (model.CommandOutboxBacklog, error) {
	backlog, err := r.repo.CommandOutboxBacklog(ctx)
	if err != nil {
		return model.CommandOutboxBacklog{}, err
	}
	return model.CommandOutboxBacklog{Pending: backlog.Pending, OldestCreatedAt: backlog.Oldest}, nil
}
