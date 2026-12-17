package postgres

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"gorm.io/gorm"
)

// CommandRepository provides raw GORM access to the control_commands table.
type CommandRepository struct {
	pg *Postgres
}

func NewCommandRepository(pg *Postgres) *CommandRepository {
	return &CommandRepository{pg: pg}
}

// UpdateCommandRuntimeTx persists the hot-path runtime fields of a single
// command inside the caller's transaction. The fields include the reconciliation
// bookkeeping (accepted_at, execution_wait_exceeded_at, deadline_at) as well as
// the terminal result. It returns applied=false when no row matched.
func (r *CommandRepository) UpdateCommandRuntimeTx(ctx context.Context, tx *gorm.DB, cmd *ControlCommandModel) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandRepository.UpdateCommandRuntimeTx", cmd.ID)
	defer func() { deferLog(nil, &err) }()

	result := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&ControlCommandModel{}).
		Where("id = ?", cmd.ID).
		Updates(map[string]any{
			"status":                     cmd.Status,
			"retry_count":                cmd.RetryCount,
			"sent_at":                    cmd.SentAt,
			"deadline_at":                cmd.DeadlineAt,
			"accepted_at":                cmd.AcceptedAt,
			"execution_wait_exceeded_at": cmd.ExecutionWaitExceededAt,
			"finished_at":                cmd.FinishedAt,
			"result":                     cmd.Result,
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}
