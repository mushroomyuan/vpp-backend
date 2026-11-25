package port

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type SiteRepository interface {
	// Create persists the site; any outbox events passed in are appended in
	// the same transaction as the business write.
	Create(ctx context.Context, s *model.Site, events ...ResourceEvent) (*model.Site, error)
	Update(ctx context.Context, s *model.Site, events ...ResourceEvent) error

	FindByID(ctx context.Context, tenantID, id string) (*model.Site, error)
	List(ctx context.Context, filter SiteFilter) (*PageResult[*model.Site], error)

	// SoftDelete(ctx context.Context, tenantID, id string) error
}
