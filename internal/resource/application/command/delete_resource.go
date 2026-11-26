package command

import (
	"context"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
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
	nodes     port.NodeRepository
	pointRepo port.PointRepository
}

func NewDeleteResourceHandler(
	nodes port.NodeRepository,
	pointRepo port.PointRepository,
	metricClient decorator.MetricsClient,
) DeleteResourceHandler {
	if nodes == nil {
		panic("NewDeleteResourceHandler parameter nodes is nil")
	}
	if pointRepo == nil {
		panic("NewDeleteResourceHandler parameter pointRepo is nil")
	}
	return decorator.ApplyCommandDecorators[DeleteResource, struct{}](
		deleteResourceHandler{nodes: nodes, pointRepo: pointRepo},
		metricClient,
	)
}

func (h deleteResourceHandler) Handle(ctx context.Context, cmd DeleteResource) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	resourceID := strings.TrimSpace(cmd.ResourceID)
	if resourceID == "" {
		resourceID = strings.TrimSpace(cmd.ID)
	}

	// Points live outside the nodes tree, so the tree delete cannot reach them
	// on its own: enumerate the points bound to every CU in scope and retire
	// them in the same transaction (with point.deleted events).
	cascadePoints, err := h.dependentPoints(ctx, tenantID, resourceID, cmd.Opts.IncludeDescendants)
	if err != nil {
		return struct{}{}, err
	}

	events := make([]port.ResourceEvent, 0, len(cascadePoints)+1)
	events = append(events, port.ResourceEvent{
		EventType:  platEvent.TypeResourceDeleted,
		TenantID:   tenantID,
		ResourceID: resourceID,
		Payload: platEvent.ResourceDeletedPayload{
			ResourceID:         resourceID,
			TenantID:           tenantID,
			IncludeDescendants: cmd.Opts.IncludeDescendants,
		},
	})
	cascadePointIDs := make([]string, 0, len(cascadePoints))
	for _, p := range cascadePoints {
		cascadePointIDs = append(cascadePointIDs, p.ID)
		events = append(events, port.ResourceEvent{
			EventType:  platEvent.TypePointDeleted,
			TenantID:   tenantID,
			ResourceID: p.ID,
			Payload: platEvent.PointDeletedPayload{
				PointID:  p.ID,
				TenantID: tenantID,
				CUID:     p.CUID,
			},
		})
	}

	// The event rows are inserted in the same transaction as the soft delete;
	// the OutboxRelay publishes them to Kafka asynchronously.
	var deleteErr error
	if cmd.Opts.IncludeDescendants {
		deleteErr = h.nodes.SoftDeleteSubtree(ctx, tenantID, resourceID, cascadePointIDs, events...)
	} else {
		deleteErr = h.nodes.SoftDelete(ctx, tenantID, resourceID, cascadePointIDs, events...)
	}
	if deleteErr != nil {
		return struct{}{}, deleteErr
	}

	return struct{}{}, nil
}

// dependentPoints returns the active points bound to the CUs affected by the
// delete: the node itself when it is a CU, plus every CU descendant when the
// delete includes the subtree.
func (h deleteResourceHandler) dependentPoints(ctx context.Context, tenantID, resourceID string, includeDescendants bool) ([]*model.Point, error) {
	node, err := h.nodes.GetByID(ctx, tenantID, resourceID)
	if err != nil {
		return nil, err
	}
	cuIDs := make([]string, 0)
	if node.Type == model.NodeTypeCU {
		cuIDs = append(cuIDs, node.ID)
	}
	if includeDescendants {
		desc, err := h.nodes.ListDescendants(ctx, tenantID, resourceID)
		if err != nil {
			return nil, err
		}
		for _, n := range desc.Items {
			if n.Type == model.NodeTypeCU {
				cuIDs = append(cuIDs, n.ID)
			}
		}
	}
	if len(cuIDs) == 0 {
		return nil, nil
	}
	return h.pointRepo.ListActiveByCUIDs(ctx, tenantID, cuIDs)
}
