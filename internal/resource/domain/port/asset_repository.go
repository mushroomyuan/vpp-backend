package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type AssetRepository interface {
	Create(ctx context.Context, Asset *model.Asset, events ...ResourceEvent) (*model.Asset, error)
	// BatchCreate inserts all assets in a single transaction and returns the
	// IDs actually inserted. Rows whose ID already exists are skipped
	// (idempotent import replay); outbox events are written in the same tx.
	BatchCreate(ctx context.Context, Assets []*model.Asset, events ...ResourceEvent) ([]string, error)
	Update(ctx context.Context, Asset *model.Asset, events ...ResourceEvent) error
	FindByID(ctx context.Context, tenantID, id string) (*model.Asset, error)
	List(ctx context.Context, f AssetFilter) (*PageResult[*model.Asset], error)
}
