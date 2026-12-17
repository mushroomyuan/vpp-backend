package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

// CommandExecutionRepository persists gateway's command execution records.
// The command_id primary key is the idempotency claim: only the caller whose
// Claim inserted the row may proceed to call the external EMS adapter.
type CommandExecutionRepository interface {
	// Claim inserts execution when its command_id is absent. inserted=false
	// means another call already owns the command; the caller must load it with
	// Get and treat the call as a duplicate.
	Claim(ctx context.Context, execution *model.CommandExecution) (inserted bool, err error)

	// Get returns the record for (tenantID, commandID). It returns
	// domain.ErrCommandNotFound when absent or owned by another tenant.
	Get(ctx context.Context, tenantID, commandID string) (*model.CommandExecution, error)

	// UpdateState applies a state change only when the stored status still
	// equals expected. applied=false means a concurrent writer won or the
	// record no longer matches; callers must not treat that as success.
	UpdateState(ctx context.Context, execution *model.CommandExecution, expected model.CommandExecutionStatus) (applied bool, err error)
}
