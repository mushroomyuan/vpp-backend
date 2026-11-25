package postgres

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres/builder"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AssetRepository struct {
	pg *Postgres
}

func NewAssetRepository(pg *Postgres) *AssetRepository {
	return &AssetRepository{pg: pg}
}

// CreateAssetTx inserts an asset extension row; pass a nil tx to run against
// the pool DB directly.
func (r *AssetRepository) CreateAssetTx(ctx context.Context, tx *gorm.DB, m *AssetModel) (err error) {
	_, deferLog := logging.WhenDB(ctx, "AssetRepository.CreateAssetTx", m)
	defer func() { deferLog(m, &err) }()
	return r.pg.UseTransaction(tx).WithContext(ctx).Clauses(clause.Returning{}).Create(m).Error
}

// UpdateAssetTx is the transactional variant of UpdateAsset; pass a nil tx to
// run against the pool DB directly.
func (r *AssetRepository) UpdateAssetTx(ctx context.Context, tx *gorm.DB, m *AssetModel) error {
	result := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&AssetModel{}).
		Where("node_id = ? AND tenant_id = ?", m.NodeID, m.TenantID).
		Updates(map[string]any{
			"dispatch_status":   m.DispatchStatus,
			"rated_capacity_kw": m.RatedCapacityKW,
			"dispatch_mode":     m.DispatchMode,
			"energy_type":       m.EnergyType,
			"owner_type":        m.OwnerType,
			"market_enabled":    m.MarketEnabled,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *AssetRepository) FindAssetByID(ctx context.Context, query *builder.Asset) (result *AssetModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "AssetRepository.FindAssetByID", query)
	defer func() { deferLog(result, &err) }()
	var m AssetModel
	err = query.Fill(r.pg.DB().WithContext(ctx)).First(&m).Error
	if err != nil {
		return nil, err
	}
	result = &m
	return
}

func (r *AssetRepository) ListAssets(ctx context.Context, query *builder.Asset) (results []*AssetModel, totalCount int64, err error) {
	_, deferLog := logging.WhenDB(ctx, "AssetRepository.ListAssets", query)
	defer func() { deferLog(results, &err) }()

	countDB := query.Fill(r.pg.DB().WithContext(ctx)).Session(&gorm.Session{}).Limit(-1).Offset(-1)
	if err = countDB.Count(&totalCount).Error; err != nil {
		return
	}
	if totalCount == 0 {
		return nil, 0, nil
	}

	err = query.Fill(r.pg.DB().WithContext(ctx)).Find(&results).Error
	return
}

// BatchDeleteAssetTx deletes extension rows for the given asset node ids
// scoped by tenant; pass a nil tx to run against the pool DB directly.
func (r *AssetRepository) BatchDeleteAssetTx(ctx context.Context, tx *gorm.DB, tenantID string, nodeIDs []string) (err error) {
	_, deferLog := logging.WhenDB(ctx, "AssetRepository.BatchDeleteAssetTx", nodeIDs)
	defer func() { deferLog(nil, &err) }()
	if len(nodeIDs) == 0 {
		return nil
	}
	return r.pg.UseTransaction(tx).WithContext(ctx).
		Where("tenant_id = ? AND node_id IN ?", tenantID, nodeIDs).
		Delete(&AssetModel{}).Error
}
