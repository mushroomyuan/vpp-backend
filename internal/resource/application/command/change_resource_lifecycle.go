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
	nodes     port.NodeRepository
	pointRepo port.PointRepository
}

func NewChangeResourceLifecycleHandler(
	nodes port.NodeRepository,
	pointRepo port.PointRepository,
	metricClient decorator.MetricsClient,
) ChangeResourceLifecycleHandler {
	if nodes == nil {
		panic("NewChangeResourceLifecycleHandler parameter nodes is nil")
	}
	if pointRepo == nil {
		panic("NewChangeResourceLifecycleHandler parameter pointRepo is nil")
	}
	return decorator.ApplyCommandDecorators[ChangeResourceLifecycle, struct{}](
		changeResourceLifecycleHandler{nodes: nodes, pointRepo: pointRepo},
		metricClient,
	)
}

func (h changeResourceLifecycleHandler) Handle(ctx context.Context, cmd ChangeResourceLifecycle) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	resourceID := strings.TrimSpace(cmd.ResourceID)

	events := []port.ResourceEvent{{
		EventType:  platEvent.TypeLifecycleChanged,
		TenantID:   tenantID,
		ResourceID: resourceID,
		Payload: platEvent.LifecycleChangedPayload{
			ResourceID: resourceID,
			TenantID:   tenantID,
			Status:     string(cmd.Status),
		},
	}}

	// Points live outside the tree: when a CU leaves the active lifecycle its
	// bindings must not stay enabled, so disable them in the same transaction
	// (one point.updated event each). Reactivating the CU does NOT re-enable
	// points — that stays an explicit operator action.
	var disablePointIDs []string
	if cmd.Status != model.NodeLifecycleActive {
		node, err := h.nodes.GetByID(ctx, tenantID, resourceID)
		if err != nil {
			return struct{}{}, err
		}
		if node.Type == model.NodeTypeCU {
			points, err := h.pointRepo.ListActiveByCUIDs(ctx, tenantID, []string{resourceID})
			if err != nil {
				return struct{}{}, err
			}
			for _, p := range points {
				if !p.Enabled {
					continue
				}
				disablePointIDs = append(disablePointIDs, p.ID)
				events = append(events, port.ResourceEvent{
					EventType:  platEvent.TypePointUpdated,
					TenantID:   tenantID,
					ResourceID: p.ID,
					Payload: platEvent.PointUpdatedPayload{
						PointID:  p.ID,
						TenantID: tenantID,
						CUID:     p.CUID,
						MetricID: string(p.MetricID),
						Revision: p.Revision,
					},
				})
			}
		}
	}

	// The event rows are inserted in the same transaction as the status change;
	// the OutboxRelay publishes them to Kafka asynchronously.
	if err := h.nodes.UpdateStatus(ctx, tenantID, resourceID, cmd.Status, disablePointIDs, events...); err != nil {
		return struct{}{}, err
	}

	return struct{}{}, nil
}
