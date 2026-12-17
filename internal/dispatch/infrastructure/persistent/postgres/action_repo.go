package postgres

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"gorm.io/gorm"
)

// ActionRepository provides raw GORM access to the dispatch_actions table.
type ActionRepository struct {
	pg *Postgres
}

func NewActionRepository(pg *Postgres) *ActionRepository {
	return &ActionRepository{pg: pg}
}

// UpdateActionStatusTx persists only the status column of a dispatch_actions
// row inside the caller's transaction. It returns applied=false when no row
// matched (the caller decides how to surface that).
func (r *ActionRepository) UpdateActionStatusTx(ctx context.Context, tx *gorm.DB, action *DispatchActionModel) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "ActionRepository.UpdateActionStatusTx", action.ID)
	defer func() { deferLog(nil, &err) }()

	result := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&DispatchActionModel{}).
		Where("id = ?", action.ID).
		Update("status", action.Status)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}
