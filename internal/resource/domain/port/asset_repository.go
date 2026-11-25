package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type AssetRepository interface {
	Create(ctx context.Context, Asset *model.Asset, events ...ResourceEvent) (*model.Asset, error)
	BatchCreate(ctx context.Context, Assets []*model.Asset) error
	Update(ctx context.Context, Asset *model.Asset, events ...ResourceEvent) error
	FindByID(ctx context.Context, tenantID, id string) (*model.Asset, error)
	List(ctx context.Context, f AssetFilter) (*PageResult[*model.Asset], error)

	// BatchDelete soft-deletes asset nodes and removes matching extension rows.
	// Used to compensate partial imports when a later chunk fails.
	BatchDelete(ctx context.Context, tenantID string, ids []string) error
}
