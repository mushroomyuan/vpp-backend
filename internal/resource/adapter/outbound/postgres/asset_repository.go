package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/mushroomyuan/vpp-backend/resource/domain"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres/builder"
	"gorm.io/gorm"
)

type AssetRepositoryPostgres struct {
	repo     *postgres.AssetRepository
	nodeRepo *postgres.NodeRepository
}

func NewAssetRepositoryPostgres(repo *postgres.AssetRepository, nodeRepo *postgres.NodeRepository) *AssetRepositoryPostgres {
	if repo == nil || nodeRepo == nil {
		panic("NewAssetRepositoryPostgres: repo and nodeRepo are required")
	}
	return &AssetRepositoryPostgres{repo: repo, nodeRepo: nodeRepo}
}

var _ port.AssetRepository = (*AssetRepositoryPostgres)(nil)

func (r *AssetRepositoryPostgres) Create(ctx context.Context, a *model.Asset, events ...port.ResourceEvent) (*model.Asset, error) {
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return nil, err
	}
	err = r.nodeRepo.RunInTx(func(tx *gorm.DB) error {
		if err := prepareNodePathDepthForInsert(ctx, tx, r.nodeRepo, &a.Node); err != nil {
			return err
		}
		nm, err := NodeDomainToDB(&a.Node)
		if err != nil {
			return err
		}
		if err := r.nodeRepo.CreateNodeTx(ctx, tx, nm); err != nil {
			return err
		}
		arow, err := AssetDomainToDB(a)
		if err != nil {
			return err
		}
		if err := r.repo.CreateAssetTx(ctx, tx, arow); err != nil {
			return err
		}
		return postgres.InsertOutboxEventsTx(ctx, tx, outboxRows)
	})
	if err != nil {
		return nil, err
	}
	return r.FindByID(ctx, a.TenantID, a.ID)
}

// BatchCreate inserts all assets in a single transaction and returns the IDs
// actually inserted. Rows whose ID already exists (active or soft-deleted)
// are skipped so idempotent import replays neither fail nor duplicate; outbox
// events are written in the same transaction when at least one row was inserted.
func (r *AssetRepositoryPostgres) BatchCreate(ctx context.Context, assets []*model.Asset, events ...port.ResourceEvent) ([]string, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return nil, err
	}
	inserted := make([]string, 0, len(assets))
	err = r.nodeRepo.RunInTx(func(tx *gorm.DB) error {
		ids := make([]string, len(assets))
		for i, a := range assets {
			ids[i] = a.ID
		}
		existing, err := r.nodeRepo.FindExistingNodeIDsTx(ctx, tx, assets[0].TenantID, ids)
		if err != nil {
			return err
		}
		dup := make(map[string]struct{}, len(existing))
		for _, id := range existing {
			dup[id] = struct{}{}
		}
		for _, a := range assets {
			if _, exists := dup[a.ID]; exists {
				continue
			}
			if err := prepareNodePathDepthForInsert(ctx, tx, r.nodeRepo, &a.Node); err != nil {
				return err
			}
			nm, err := NodeDomainToDB(&a.Node)
			if err != nil {
				return err
			}
			if err := r.nodeRepo.CreateNodeTx(ctx, tx, nm); err != nil {
				return err
			}
			arow, err := AssetDomainToDB(a)
			if err != nil {
				return err
			}
			if err := r.repo.CreateAssetTx(ctx, tx, arow); err != nil {
				return err
			}
			inserted = append(inserted, a.ID)
		}
		if len(inserted) > 0 {
			return postgres.InsertOutboxEventsTx(ctx, tx, outboxRows)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return inserted, nil
}

func (r *AssetRepositoryPostgres) Update(ctx context.Context, a *model.Asset, events ...port.ResourceEvent) error {
	row, err := AssetDomainToDB(a)
	if err != nil {
		return err
	}
	outboxRows, err := resourceEventsToOutboxModels(events)
	if err != nil {
		return err
	}
	err = r.nodeRepo.RunInTx(func(tx *gorm.DB) error {
		if err := r.repo.UpdateAssetTx(ctx, tx, row); err != nil {
			return err
		}
		nodeUpdates := map[string]any{
			"display_name": a.DisplayName,
			"version":      gorm.Expr("version + 1"),
			"updated_at":   gorm.Expr("NOW()"),
		}
		if a.Description != nil {
			nodeUpdates["description"] = a.Description
		} else {
			nodeUpdates["description"] = nil
		}
		if a.SubType != nil {
			nodeUpdates["sub_type"] = a.SubType
		} else {
			nodeUpdates["sub_type"] = nil
		}
		if err := r.nodeRepo.UpdateNodeFieldsTx(ctx, tx, a.TenantID, a.ID, nodeUpdates); err != nil {
			return err
		}
		return postgres.InsertOutboxEventsTx(ctx, tx, outboxRows)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrResourceNotFound
	}
	return err
}

func (r *AssetRepositoryPostgres) FindByID(ctx context.Context, tenantID, id string) (*model.Asset, error) {
	arow, err := r.repo.FindAssetByID(ctx,
		builder.NewAsset().TenantID(tenantID).IDs(id),
	)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrResourceNotFound
	}
	if err != nil {
		return nil, err
	}
	nrow, err := r.nodeRepo.FindNodeByID(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return AssetToDomain(nrow, arow)
}

func (r *AssetRepositoryPostgres) List(ctx context.Context, f port.AssetFilter) (*port.PageResult[*model.Asset], error) {
	q := builder.NewAsset().
		TenantID(f.TenantID).
		SiteID(f.SiteID).
		IDs(f.IDs...).
		Types(f.Types...).
		NameLike(f.NameLike).
		Paginate(f.Limit, f.Offset)
	rows, totalCount, err := r.repo.ListAssets(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return &port.PageResult[*model.Asset]{
			Items:      []*model.Asset{},
			TotalCount: totalCount,
			Offset:     f.Offset,
			Limit:      f.Limit,
		}, nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.NodeID
	}
	nodeRows, err := r.nodeRepo.ListByIDs(ctx, f.TenantID, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*postgres.NodeModel, len(nodeRows))
	for _, n := range nodeRows {
		byID[n.ID] = n
	}
	out := make([]*model.Asset, 0, len(rows))
	for _, row := range rows {
		nm, ok := byID[row.NodeID]
		if !ok {
			return nil, fmt.Errorf("asset %s: node row missing", row.NodeID)
		}
		a, err := AssetToDomain(nm, row)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return &port.PageResult[*model.Asset]{
		Items:      out,
		TotalCount: totalCount,
		Offset:     f.Offset,
		Limit:      f.Limit,
	}, nil
}
