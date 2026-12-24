package port

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

// CommandExecutionRepository persists gateway's command execution records.
// command_id is both the identity and the idempotency key.
type CommandExecutionRepository interface {
	// Claim inserts an accepted execution when its command_id is absent.
	// inserted=false means another call already owns the command; the caller
	// must load it with Get and treat the call as a duplicate.
	Claim(ctx context.Context, execution *model.CommandExecution) (inserted bool, err error)

	// Get returns the record for (tenantID, commandID). It returns
	// domain.ErrCommandNotFound when absent or owned by another tenant.
	Get(ctx context.Context, tenantID, commandID string) (*model.CommandExecution, error)

	// Abandon atomically inserts candidate as a terminal tombstone when no
	// command_id exists, or returns the existing canonical record unchanged.
	// A tombstone's outbox event is committed in the same transaction. A record
	// owned by another tenant returns domain.ErrCommandConflict.
	Abandon(ctx context.Context, candidate *model.CommandExecution) (*model.CommandExecution, error)

	// ClaimNextDue atomically leases one due execution and returns it with its
	// new lease token. It returns (nil, false, nil) when nothing is due.
	ClaimNextDue(ctx context.Context, now time.Time, lease time.Duration) (*model.CommandExecution, bool, error)

	// CompleteTerminal commits an executing command's terminal state and its
	// completion outbox event atomically, but only while leaseToken is still the
	// current owner. It clears the lease on success.
	CompleteTerminal(ctx context.Context, execution *model.CommandExecution, leaseToken string) (applied bool, err error)

	// ReleaseForRetry clears a live lease after an ambiguous delivery outcome and
	// schedules the next attempt. The row stays executing and is not terminal.
	ReleaseForRetry(ctx context.Context, execution *model.CommandExecution, leaseToken string, next time.Time, lastError string) (applied bool, err error)
}
