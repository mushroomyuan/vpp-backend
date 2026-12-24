package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/idgen"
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

// AbandonCommandExecution inserts a terminal tombstone unless the command_id
// already exists. If the insert succeeds, the corresponding outbox row is
// written in the same transaction. Otherwise the existing row is returned
// unchanged (the caller checks tenant ownership).
func (r *CommandExecutionRepository) AbandonCommandExecution(
	ctx context.Context,
	candidate *CommandExecutionModel,
	event *CommandOutboxEventModel,
) (result *CommandExecutionModel, inserted bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.AbandonCommandExecution", candidate.CommandID)
	defer func() { deferLog(inserted, &err) }()
	var existing CommandExecutionModel
	err = r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		insert := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "command_id"}},
			DoNothing: true,
		}).Create(candidate)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected > 0 {
			if event == nil {
				return gorm.ErrInvalidData
			}
			if err := tx.Create(event).Error; err != nil {
				return err
			}
			existing = *candidate
			inserted = true
			return nil
		}
		return tx.Where("command_id = ?", candidate.CommandID).First(&existing).Error
	})
	if err != nil {
		return nil, false, err
	}
	return &existing, inserted, nil
}

// ClaimNextCommandExecution leases one due execution. The lease token is the
// fencing token for every later terminal or retry write.
func (r *CommandExecutionRepository) ClaimNextCommandExecution(
	ctx context.Context,
	now time.Time,
	lease time.Duration,
) (result *CommandExecutionModel, claimed bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.ClaimNextCommandExecution")
	defer func() { deferLog(claimed, &err) }()
	token := idgen.Must()
	leaseUntil := now.Add(lease)
	var row CommandExecutionModel
	res := r.pg.DB().WithContext(ctx).Raw(`
		UPDATE command_executions
		SET status = 'executing',
		    attempt_count = attempt_count + 1,
		    lease_token = CAST(? AS uuid),
		    lease_expires_at = ?,
		    next_attempt_at = ?,
		    last_error = '',
		    updated_at = ?,
		    version = version + 1
		WHERE command_id = (
			SELECT command_id FROM command_executions
			WHERE execution_plan_version = 1
			  AND status IN ('accepted', 'executing')
			  AND next_attempt_at <= ?
			  AND (lease_token IS NULL OR lease_expires_at IS NULL OR lease_expires_at <= ?)
			ORDER BY next_attempt_at, command_id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING *`,
		token, leaseUntil, now, now, now, now,
	).Scan(&row)
	if res.Error != nil {
		return nil, false, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, false, nil
	}
	return &row, true, nil
}

// CompleteCommandExecutionTerminal writes the terminal state and outbox event
// in one transaction. A stale worker (token replaced by a newer lease) gets
// applied=false and cannot overwrite the new owner's result.
func (r *CommandExecutionRepository) CompleteCommandExecutionTerminal(
	ctx context.Context,
	row *CommandExecutionModel,
	event *CommandOutboxEventModel,
	leaseToken string,
) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.CompleteCommandExecutionTerminal", row.CommandID)
	defer func() { deferLog(applied, &err) }()
	err = r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&CommandExecutionModel{}).
			Where("command_id = ? AND tenant_id = ? AND status = ? AND lease_token::text = ?",
				row.CommandID, row.TenantID, "executing", leaseToken).
			Updates(map[string]any{
				"status":           row.Status,
				"error_code":       row.ErrorCode,
				"error_message":    row.ErrorMessage,
				"ack_at":           row.AckAt,
				"finished_at":      row.FinishedAt,
				"updated_at":       row.UpdatedAt,
				"lease_token":      nil,
				"lease_expires_at": nil,
				"next_attempt_at":  nil,
				"last_error":       "",
				"version":          gorm.Expr("version + 1"),
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if event == nil {
			return gorm.ErrInvalidData
		}
		if err := tx.Create(event).Error; err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

// ReleaseCommandExecutionLease schedules a retry after an unknown outcome. The
// row remains executing and a later worker can reclaim it after next.
func (r *CommandExecutionRepository) ReleaseCommandExecutionLease(
	ctx context.Context,
	commandID, leaseToken string,
	now, next time.Time,
	lastErr string,
) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "CommandExecutionRepository.ReleaseCommandExecutionLease", commandID)
	defer func() { deferLog(applied, &err) }()
	if len(lastErr) > 1024 {
		lastErr = strings.ToValidUTF8(lastErr[:1024], "")
	}
	result := r.pg.DB().WithContext(ctx).
		Model(&CommandExecutionModel{}).
		Where("command_id = ? AND status = ? AND lease_token::text = ?", commandID, "executing", leaseToken).
		Updates(map[string]any{
			"lease_token":      nil,
			"lease_expires_at": nil,
			"next_attempt_at":  next,
			"last_error":       lastErr,
			"updated_at":       now,
			"version":          gorm.Expr("version + 1"),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}
