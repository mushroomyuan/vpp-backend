package command

import (
	"context"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type RenameResource struct {
	TenantID   string
	ResourceID string
	NewName    string
}

type RenameResourceHandler decorator.CommandHandler[RenameResource, struct{}]

type renameResourceHandler struct {
	nodes port.NodeRepository
}

func NewRenameResourceHandler(
	nodes port.NodeRepository,
	metricClient decorator.MetricsClient,
) RenameResourceHandler {
	if nodes == nil {
		panic("NewRenameResourceHandler parameter nodes is nil")
	}
	return decorator.ApplyCommandDecorators[RenameResource, struct{}](
		renameResourceHandler{nodes: nodes},
		metricClient,
	)
}

func (h renameResourceHandler) Handle(ctx context.Context, cmd RenameResource) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	resourceID := strings.TrimSpace(cmd.ResourceID)
	newName := strings.TrimSpace(cmd.NewName)

	// The event row is inserted in the same transaction as the rename;
	// the OutboxRelay publishes it to Kafka asynchronously.
	if err := h.nodes.UpdateDisplayName(ctx, tenantID, resourceID, newName, port.ResourceEvent{
		EventType:  platEvent.TypeResourceRenamed,
		TenantID:   tenantID,
		ResourceID: resourceID,
		Payload: platEvent.ResourceRenamedPayload{
			ResourceID: resourceID,
			TenantID:   tenantID,
			NewName:    newName,
		},
	}); err != nil {
		return struct{}{}, err
	}

	return struct{}{}, nil
}
