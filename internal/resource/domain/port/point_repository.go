package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type PointRepository interface {
	Create(ctx context.Context, p *model.Point, events ...ResourceEvent) (*model.Point, error)
	BatchCreate(ctx context.Context, points []*model.Point) error
	Update(ctx context.Context, p *model.Point, events ...ResourceEvent) error

	FindByID(ctx context.Context, tenantID, id string) (*model.Point, error)
	List(ctx context.Context, filter PointFilter) (*PageResult[*model.Point], error)

	// ListActiveByCUIDs 返回绑定到给定 CU 的未删除 points（删除级联枚举用）
	ListActiveByCUIDs(ctx context.Context, tenantID string, cuIDs []string) ([]*model.Point, error)

	SoftDelete(ctx context.Context, tenantID, id string, events ...ResourceEvent) error
	BatchDelete(ctx context.Context, tenantID string, ids []string) error
}
