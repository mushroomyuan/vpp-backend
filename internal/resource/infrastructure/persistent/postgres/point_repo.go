package postgres

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres/builder"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type PointRepository struct {
	pg *Postgres
}

func NewPointRepository(pg *Postgres) *PointRepository {
	return &PointRepository{pg: pg}
}

func (r *PointRepository) CreatePoint(ctx context.Context, m *PointModel, events ...OutboxEventModel) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.CreatePoint", m)
	defer func() { deferLog(m, &err) }()
	return r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		constraint := m.SafetyConstraint
		m.SafetyConstraint = nil
		if err := tx.Clauses(clause.Returning{}).Create(m).Error; err != nil {
			return err
		}
		m.SafetyConstraint = constraint
		if constraint != nil {
			if err := tx.Create(constraint).Error; err != nil {
				return err
			}
		}
		return InsertOutboxEventsTx(ctx, tx, events)
	})
}

// BatchCreatePoint inserts all points in a single transaction and returns the
// IDs actually inserted. Points whose ID already exists (active or soft-
// deleted) are skipped so idempotent import replays neither fail nor duplicate
// rows; outbox events are written in the same transaction when at least one
// row was inserted.
func (r *PointRepository) BatchCreatePoint(ctx context.Context, ms []*PointModel, events ...OutboxEventModel) (insertedIDs []string, err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.BatchCreatePoint", ms)
	defer func() { deferLog(nil, &err) }()
	err = r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ids := make([]string, len(ms))
		for i, m := range ms {
			ids[i] = m.ID
		}
		var existing []string
		if err := tx.Unscoped().Model(&PointModel{}).Where("id IN ?", ids).Pluck("id", &existing).Error; err != nil {
			return err
		}
		existingSet := make(map[string]struct{}, len(existing))
		for _, id := range existing {
			existingSet[id] = struct{}{}
		}

		newRows := make([]*PointModel, 0, len(ms))
		constraints := make([]*PointSafetyConstraintModel, 0)
		byPointID := make(map[string]*PointSafetyConstraintModel)
		for _, m := range ms {
			if _, dup := existingSet[m.ID]; dup {
				continue
			}
			c := m.SafetyConstraint
			m.SafetyConstraint = nil
			newRows = append(newRows, m)
			insertedIDs = append(insertedIDs, m.ID)
			if c != nil {
				constraints = append(constraints, c)
				byPointID[m.ID] = c
			}
		}
		defer func() {
			for _, m := range ms {
				if c, ok := byPointID[m.ID]; ok {
					m.SafetyConstraint = c
				}
			}
		}()

		if len(newRows) == 0 {
			return nil
		}
		if err := tx.CreateInBatches(newRows, 500).Error; err != nil {
			return err
		}
		if len(constraints) > 0 {
			if err := tx.CreateInBatches(constraints, 500).Error; err != nil {
				return err
			}
		}
		return InsertOutboxEventsTx(ctx, tx, events)
	})
	return insertedIDs, err
}

func (r *PointRepository) UpdatePoint(ctx context.Context, m *PointModel, events ...OutboxEventModel) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.UpdatePoint", m)
	defer func() { deferLog(nil, &err) }()
	return r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"metric_id":        m.MetricID,
			"external_address": m.ExternalAddress,
			"access_mode":      m.AccessMode,
			"scale":            m.Scale,
			"offset":           m.Offset,
			"enabled":          m.Enabled,
			"revision":         m.Revision,
			"tenant_id":        m.TenantID,
			"asset_id":         m.AssetID,
			"cu_id":            m.CUID,
		}
		result := tx.Model(&PointModel{}).
			Where("id = ? AND tenant_id = ? AND revision = ?", m.ID, m.TenantID, m.Revision-1).
			Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var count int64
			if err := tx.Model(&PointModel{}).
				Where("id = ? AND tenant_id = ?", m.ID, m.TenantID).
				Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return gorm.ErrRecordNotFound
			}
			return ErrOptimisticLock
		}
		if m.SafetyConstraint == nil {
			if err := tx.Where("point_id = ?", m.ID).Delete(&PointSafetyConstraintModel{}).Error; err != nil {
				return err
			}
			return InsertOutboxEventsTx(ctx, tx, events)
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "point_id"}},
			UpdateAll: true,
		}).Create(m.SafetyConstraint).Error; err != nil {
			return err
		}
		return InsertOutboxEventsTx(ctx, tx, events)
	})
}

func (r *PointRepository) FindPointByID(ctx context.Context, query *builder.Point) (result *PointModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.FindPointByID", query)
	defer func() { deferLog(result, &err) }()
	var m PointModel
	err = query.Fill(r.pg.DB().WithContext(ctx)).Preload("SafetyConstraint").First(&m).Error
	if err != nil {
		return nil, err
	}
	result = &m
	return
}

func (r *PointRepository) ListPoints(ctx context.Context, query *builder.Point) (results []*PointModel, totalCount int64, err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.ListPoints", query)
	defer func() { deferLog(results, &err) }()

	countDB := query.Fill(r.pg.DB().WithContext(ctx)).Session(&gorm.Session{}).Limit(-1).Offset(-1)
	if err = countDB.Count(&totalCount).Error; err != nil {
		return
	}
	if totalCount == 0 {
		return nil, 0, nil
	}

	err = query.Fill(r.pg.DB().WithContext(ctx)).Preload("SafetyConstraint").Find(&results).Error
	return
}

func (r *PointRepository) SoftDeletePoint(ctx context.Context, query *builder.Point, events ...OutboxEventModel) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.SoftDeletePoint", query)
	defer func() { deferLog(nil, &err) }()
	return r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := query.Fill(tx).Delete(&PointModel{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return InsertOutboxEventsTx(ctx, tx, events)
	})
}

// BatchDeletePoint deletes points scoped by tenant.
// ListActivePointsByCUIDs returns the active (not soft-deleted) points bound
// to the given CUs. Only id / cu_id / tenant_id are populated; used by the
// delete cascade to enumerate dependents before retiring them.
func (r *PointRepository) ListActivePointsByCUIDs(ctx context.Context, tenantID string, cuIDs []string) (results []*PointModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.ListActivePointsByCUIDs", cuIDs)
	defer func() { deferLog(nil, &err) }()
	if len(cuIDs) == 0 {
		return nil, nil
	}
	err = r.pg.DB().WithContext(ctx).
		Select("id", "tenant_id", "cu_id", "metric_id", "revision", "enabled").
		Where("tenant_id = ? AND cu_id IN ?", tenantID, cuIDs).
		Find(&results).Error
	return
}

// DisablePointsByIDsTx sets enabled=false on the given active points within
// tx; a nil tx runs against the pool DB directly. Used when a CU leaves the
// active lifecycle — its bindings must not stay usable.
func (r *PointRepository) DisablePointsByIDsTx(ctx context.Context, tx *gorm.DB, tenantID string, ids []string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.DisablePointsByIDsTx", ids)
	defer func() { deferLog(nil, &err) }()
	if len(ids) == 0 {
		return nil
	}
	return r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&PointModel{}).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Updates(map[string]any{
			"enabled":    false,
			"updated_at": gorm.Expr("NOW()"),
		}).Error
}

// SoftDeletePointsByIDsTx soft-deletes points by id within tx; a nil tx runs
// against the pool DB directly. Missing rows are not an error.
func (r *PointRepository) SoftDeletePointsByIDsTx(ctx context.Context, tx *gorm.DB, tenantID string, ids []string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.SoftDeletePointsByIDsTx", ids)
	defer func() { deferLog(nil, &err) }()
	if len(ids) == 0 {
		return nil
	}
	return r.pg.UseTransaction(tx).WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Delete(&PointModel{}).Error
}

// UpdateAssetIDByCUIDsTx re-homes the active points of the given CUs to a new
// parent asset (used when a CU is moved across assets). A nil tx runs against
// the pool DB directly.
func (r *PointRepository) UpdateAssetIDByCUIDsTx(ctx context.Context, tx *gorm.DB, tenantID string, cuIDs []string, assetID string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "PointRepository.UpdateAssetIDByCUIDsTx", cuIDs)
	defer func() { deferLog(nil, &err) }()
	if len(cuIDs) == 0 {
		return nil
	}
	return r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&PointModel{}).
		Where("tenant_id = ? AND cu_id IN ?", tenantID, cuIDs).
		Updates(map[string]any{
			"asset_id":   assetID,
			"updated_at": gorm.Expr("NOW()"),
		}).Error
}
