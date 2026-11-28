package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type CURepository interface {
	Create(ctx context.Context, cu *model.CU, events ...ResourceEvent) (*model.CU, error)
	// BatchCreate inserts all CUs in a single transaction and returns the IDs
	// actually inserted. Rows whose ID already exists are skipped (idempotent
	// import replay); outbox events are written in the same tx.
	BatchCreate(ctx context.Context, cus []*model.CU, events ...ResourceEvent) ([]string, error)
	Update(ctx context.Context, cu *model.CU, events ...ResourceEvent) error

	FindByID(ctx context.Context, tenantID, id string) (*model.CU, error)
	List(ctx context.Context, filter CUFilter) (*PageResult[*model.CU], error)
}
