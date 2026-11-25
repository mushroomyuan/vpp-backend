package command

import (
	"context"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type DeleteOptions struct {
	IncludeDescendants bool
}

type DeleteResource struct {
	TenantID   string
	ID         string
	ResourceID string
	Opts       DeleteOptions
}

type DeleteResourceHandler decorator.CommandHandler[DeleteResource, struct{}]

type deleteResourceHandler struct {
	nodes port.NodeRepository
}

func NewDeleteResourceHandler(
	nodes port.NodeRepository,
	metricClient decorator.MetricsClient,
) DeleteResourceHandler {
	if nodes == nil {
		panic("NewDeleteResourceHandler parameter nodes is nil")
	}
	return decorator.ApplyCommandDecorators[DeleteResource, struct{}](
		deleteResourceHandler{nodes: nodes},
		metricClient,
	)
}

func (h deleteResourceHandler) Handle(ctx context.Context, cmd DeleteResource) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	resourceID := strings.TrimSpace(cmd.ResourceID)
	if resourceID == "" {
		resourceID = strings.TrimSpace(cmd.ID)
	}

	// The event row is inserted in the same transaction as the soft delete;
	// the OutboxRelay publishes it to Kafka asynchronously.
	event := port.ResourceEvent{
		EventType:  platEvent.TypeResourceDeleted,
		TenantID:   tenantID,
		ResourceID: resourceID,
		Payload: platEvent.ResourceDeletedPayload{
			ResourceID:         resourceID,
			TenantID:           tenantID,
			IncludeDescendants: cmd.Opts.IncludeDescendants,
		},
	}

	var deleteErr error
	if cmd.Opts.IncludeDescendants {
		deleteErr = h.nodes.SoftDeleteSubtree(ctx, tenantID, resourceID, event)
	} else {
		deleteErr = h.nodes.SoftDelete(ctx, tenantID, resourceID, event)
	}
	if deleteErr != nil {
		return struct{}{}, deleteErr
	}

	return struct{}{}, nil
}
