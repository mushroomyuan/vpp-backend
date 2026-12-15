package port

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

// OutboxRepository is the read/drain side of the transactional outbox. Writers
// never touch this interface — they pass events to the business repository
// methods, which insert outbox rows in the same transaction. Only the
// OutboxRelay depends on these methods.
type OutboxRepository interface {
	// ClaimBatch atomically transitions up to limit due rows to 'publishing'
	// and returns them in creation order. Rows stuck in 'publishing' beyond the
	// infra-level stale-claim timeout are reclaimed (relay crash recovery).
	ClaimBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error)

	// MarkPublished transitions claimed rows to terminal 'published' after the
	// broker acknowledged them.
	MarkPublished(ctx context.Context, ids []string) error

	// MarkDropped transitions one claimed row to the terminal 'dropped' state.
	// Used for events that can never be published, so a poison row cannot be
	// retried forever and starve the backlog behind it.
	MarkDropped(ctx context.Context, id string, lastError string) error

	// Reschedule returns a failed row to 'pending' with a backoff delay; the
	// last error is recorded for observability.
	Reschedule(ctx context.Context, id string, nextAttemptAt time.Time, lastError string) error

	// Backlog reports how many rows are still pending and when the oldest one
	// was written. The relay exports it as gauges so an undelivered backlog is
	// visible instead of accumulating silently.
	Backlog(ctx context.Context) (model.OutboxBacklog, error)
}
