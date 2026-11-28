package postgres

import (
	"context"
	"errors"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/resource/domain"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres/builder"
	"gorm.io/gorm"
)

type PointRepositoryPostgres struct {
	repo     *postgres.PointRepository
	nodeRepo *postgres.NodeRepository
}

func NewPointRepositoryPostgres(repo *postgres.PointRepository, nodeRepo *postgres.NodeRepository) *PointRepositoryPostgres {
	if repo == nil || nodeRepo == nil {
		panic("NewPointRepositoryPostgres: repo and nodeRepo are required")
	}
	return &PointRepositoryPostgres{repo: repo, nodeRepo: nodeRepo}
}

var _ port.PointRepository = (*PointRepositoryPostgres)(nil)

func (r *PointRepositoryPostgres) Create(ctx context.Context, p *model.Point, events ...port.ResourceEvent) (*model.Point, error) {
	pcopy := *p
	if pcopy.TenantID == "" {
		tid, err := r.nodeRepo.TenantIDByNodeID(ctx, pcopy.AssetID)
		if err != nil {
			return nil, err
		}
		pcopy.TenantID = tid
	}
	row, err := PointDomainToDB(&pcopy)
	if err != nil {
		return nil, err
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return nil, err
	}
	if err := r.repo.CreatePoint(ctx, row, outboxRows...); err != nil {
		return nil, err
	}
	return PointDBToDomain(row)
}

// BatchCreate inserts all points in a single transaction and returns the IDs
// actually inserted. Points whose ID already exists are skipped so idempotent
// import replays neither fail nor duplicate; outbox events are written in the
// same transaction when at least one row was inserted.
func (r *PointRepositoryPostgres) BatchCreate(ctx context.Context, points []*model.Point, events ...port.ResourceEvent) ([]string, error) {
	rows := make([]*postgres.PointModel, 0, len(points))
	for _, p := range points {
		pcopy := *p
		if pcopy.TenantID == "" {
			tid, err := r.nodeRepo.TenantIDByNodeID(ctx, pcopy.AssetID)
			if err != nil {
				return nil, err
			}
			pcopy.TenantID = tid
		}
		row, err := PointDomainToDB(&pcopy)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return nil, err
	}
	return r.repo.BatchCreatePoint(ctx, rows, outboxRows...)
}

func (r *PointRepositoryPostgres) Update(ctx context.Context, p *model.Point, events ...port.ResourceEvent) error {
	row, err := PointDomainToDB(p)
	if err != nil {
		return err
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return err
	}
	err = r.repo.UpdatePoint(ctx, row, outboxRows...)
	if errors.Is(err, postgres.ErrOptimisticLock) {
		return domain.ErrVersionConflict
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrPointNotFound
	}
	return err
}

func (r *PointRepositoryPostgres) FindByID(ctx context.Context, tenantID, id string) (*model.Point, error) {
	q := builder.NewPoint().IDs(id)
	if tenantID != "" {
		q = q.TenantID(tenantID)
	}
	row, err := r.repo.FindPointByID(ctx, q)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrPointNotFound
	}
	if err != nil {
		return nil, err
	}
	return PointDBToDomain(row)
}

func (r *PointRepositoryPostgres) List(ctx context.Context, f port.PointFilter) (*port.PageResult[*model.Point], error) {
	q := builder.NewPoint().
		TenantID(f.TenantID).
		SiteID(f.SiteID).
		CUID(f.CUID).
		IDs(f.IDs...).
		MetricIDs(f.MetricIDs...).
		AccessModes(f.AccessModes...).
		Paginate(f.Limit, f.Offset)
	if f.Enabled != nil {
		q = q.Enabled(*f.Enabled)
	}
	rows, totalCount, err := r.repo.ListPoints(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return &port.PageResult[*model.Point]{
			Items:      []*model.Point{},
			TotalCount: totalCount,
			Offset:     f.Offset,
			Limit:      f.Limit,
		}, nil
	}
	items, err := BatchPointDBToDomain(rows)
	if err != nil {
		return nil, err
	}
	return &port.PageResult[*model.Point]{
		Items:      items,
		TotalCount: totalCount,
		Offset:     f.Offset,
		Limit:      f.Limit,
	}, nil
}

func (r *PointRepositoryPostgres) ListActiveByCUIDs(ctx context.Context, tenantID string, cuIDs []string) ([]*model.Point, error) {
	rows, err := r.repo.ListActivePointsByCUIDs(ctx, tenantID, cuIDs)
	if err != nil {
		return nil, err
	}
	points := make([]*model.Point, 0, len(rows))
	for _, row := range rows {
		points = append(points, &model.Point{
			ID:       row.ID,
			TenantID: row.TenantID,
			CUID:     row.CUID,
			MetricID: contracts.MetricID(row.MetricID),
			Revision: row.Revision,
			Enabled:  row.Enabled,
		})
	}
	return points, nil
}

func (r *PointRepositoryPostgres) SoftDelete(ctx context.Context, tenantID, id string, events ...port.ResourceEvent) error {
	q := builder.NewPoint().IDs(id)
	if tenantID != "" {
		q = q.TenantID(tenantID)
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return err
	}
	err = r.repo.SoftDeletePoint(ctx, q, outboxRows...)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrPointNotFound
	}
	return err
}
