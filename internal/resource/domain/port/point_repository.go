package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type PointRepository interface {
	Create(ctx context.Context, p *model.Point, events ...ResourceEvent) (*model.Point, error)
	// BatchCreate inserts all points in a single transaction and returns the
	// IDs actually inserted. Rows whose ID already exists are skipped
	// (idempotent import replay); outbox events are written in the same tx.
	BatchCreate(ctx context.Context, points []*model.Point, events ...ResourceEvent) ([]string, error)
	Update(ctx context.Context, p *model.Point, events ...ResourceEvent) error

	FindByID(ctx context.Context, tenantID, id string) (*model.Point, error)
	List(ctx context.Context, filter PointFilter) (*PageResult[*model.Point], error)

	// ListActiveByCUIDs 返回绑定到给定 CU 的未删除 points（删除级联枚举用）
	ListActiveByCUIDs(ctx context.Context, tenantID string, cuIDs []string) ([]*model.Point, error)

	SoftDelete(ctx context.Context, tenantID, id string, events ...ResourceEvent) error
}
