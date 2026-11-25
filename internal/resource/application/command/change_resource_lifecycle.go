package command

import (
	"context"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type ChangeResourceLifecycle struct {
	TenantID   string
	ResourceID string
	Status     model.NodeLifecycleStatus
}

type ChangeResourceLifecycleHandler decorator.CommandHandler[ChangeResourceLifecycle, struct{}]

type changeResourceLifecycleHandler struct {
	nodes port.NodeRepository
}

func NewChangeResourceLifecycleHandler(
	nodes port.NodeRepository,
	metricClient decorator.MetricsClient,
) ChangeResourceLifecycleHandler {
	if nodes == nil {
		panic("NewChangeResourceLifecycleHandler parameter nodes is nil")
	}
	return decorator.ApplyCommandDecorators[ChangeResourceLifecycle, struct{}](
		changeResourceLifecycleHandler{nodes: nodes},
		metricClient,
	)
}

func (h changeResourceLifecycleHandler) Handle(ctx context.Context, cmd ChangeResourceLifecycle) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	resourceID := strings.TrimSpace(cmd.ResourceID)

	// The event row is inserted in the same transaction as the status change;
	// the OutboxRelay publishes it to Kafka asynchronously.
	if err := h.nodes.UpdateStatus(ctx, tenantID, resourceID, cmd.Status, port.ResourceEvent{
		EventType:  platEvent.TypeLifecycleChanged,
		TenantID:   tenantID,
		ResourceID: resourceID,
		Payload: platEvent.LifecycleChangedPayload{
			ResourceID: resourceID,
			TenantID:   tenantID,
			Status:     string(cmd.Status),
		},
	}); err != nil {
		return struct{}{}, err
	}

	return struct{}{}, nil
}
