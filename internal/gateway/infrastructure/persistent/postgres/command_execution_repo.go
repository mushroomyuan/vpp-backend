package postgres

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CommandExecutionRepository provides raw GORM access to command_executions.
type CommandExecutionRepository struct {
	pg *Postgres
}

func NewCommandExecutionRepository(pg *Postgres) *CommandExecutionRepository {
	return &CommandExecutionRepository{pg: pg}
}

// ClaimCommandExecution inserts a row unless its command_id already exists.
// inserted=false means the command is already claimed by another call.
func (r *CommandExecutionRepository) ClaimCommandExecution(
	ctx context.Context,
	row *CommandExecutionModel,
) (inserted bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.ClaimCommandExecution", row.CommandID)
	defer func() { deferLog(inserted, &err) }()
	result := r.pg.DB().WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "command_id"}},
			DoNothing: true,
		}).
		Create(row)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

// FindCommandExecution loads the tenant-scoped record by command ID.
func (r *CommandExecutionRepository) FindCommandExecution(
	ctx context.Context,
	tenantID, commandID string,
) (result *CommandExecutionModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.FindCommandExecution", commandID)
	defer func() { deferLog(result, &err) }()
	var row CommandExecutionModel
	err = r.pg.DB().WithContext(ctx).
		Where("tenant_id = ? AND command_id = ?", tenantID, commandID).
		First(&row).Error
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// UpdateCommandExecutionState applies a conditional state transition. The
// stored status must still equal expectedStatus; version is incremented and
// the caller-visible timestamps/result fields are written together.
func (r *CommandExecutionRepository) UpdateCommandExecutionState(
	ctx context.Context,
	row *CommandExecutionModel,
	expectedStatus string,
) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.UpdateCommandExecutionState", row.CommandID)
	defer func() { deferLog(applied, &err) }()
	result := r.pg.DB().WithContext(ctx).
		Model(&CommandExecutionModel{}).
		Where("command_id = ? AND tenant_id = ? AND status = ?", row.CommandID, row.TenantID, expectedStatus).
		Updates(map[string]any{
			"status":        row.Status,
			"error_code":    row.ErrorCode,
			"error_message": row.ErrorMessage,
			"ack_at":        row.AckAt,
			"finished_at":   row.FinishedAt,
			"updated_at":    row.UpdatedAt,
			"version":       gorm.Expr("version + 1"),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}
