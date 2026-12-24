package port

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

type CommandOutboxRepository interface {
	ClaimBatch(ctx context.Context, limit int) ([]model.CommandOutboxEvent, error)
	MarkPublished(ctx context.Context, ids []string) error
	MarkDropped(ctx context.Context, id, lastError string) error
	Reschedule(ctx context.Context, id string, nextAttemptAt time.Time, lastError string) error
	Backlog(ctx context.Context) (model.CommandOutboxBacklog, error)
}
