package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type CreatePoint struct {
	TenantID         string
	AssetID          string
	CUID             string
	MetricID         string
	ExternalAddress  string
	AccessMode       model.AccessMode
	Scale            float64
	Offset           float64
	Enabled          bool
	SafetyConstraint *model.PointSafetyConstraint
}

type CreatePointResult struct {
	PointID string
}

type CreatePointHandler decorator.CommandHandler[CreatePoint, *CreatePointResult]

type createPointHandler struct {
	pointRepo port.PointRepository
	nodes     port.NodeRepository
}

func NewCreatePointHandler(
	pointRepo port.PointRepository,
	nodes port.NodeRepository,
	metricClient decorator.MetricsClient,
) CreatePointHandler {
	if pointRepo == nil {
		panic("NewCreatePointHandler parameter pointRepo is nil")
	}
	if nodes == nil {
		panic("NewCreatePointHandler parameter nodes is nil")
	}
	return decorator.ApplyCommandDecorators[CreatePoint, *CreatePointResult](
		createPointHandler{pointRepo: pointRepo, nodes: nodes},
		metricClient,
	)
}

func (h createPointHandler) Handle(ctx context.Context, cmd CreatePoint) (*CreatePointResult, error) {
	id := idgen.Must()

	tenantID := strings.TrimSpace(cmd.TenantID)
	if tenantID == "" {
		rid := strings.TrimSpace(cmd.AssetID)
		if rid == "" {
			return nil, fmt.Errorf("tenant_id is required when resource_id is empty")
		}
		tid, err := h.nodes.TenantIDForNode(ctx, rid)
		if err != nil {
			return nil, fmt.Errorf("resolve tenant_id from resource: %w", err)
		}
		tenantID = tid
	}

	point, err := model.NewPoint(model.CreatePointParams{
		ID:               id,
		TenantID:         tenantID,
		AssetID:          strings.TrimSpace(cmd.AssetID),
		CUID:             strings.TrimSpace(cmd.CUID),
		MetricID:         cmd.MetricID,
		ExternalAddress:  cmd.ExternalAddress,
		AccessMode:       cmd.AccessMode,
		Scale:            cmd.Scale,
		Offset:           cmd.Offset,
		Enabled:          cmd.Enabled,
		SafetyConstraint: cmd.SafetyConstraint,
	})
	if err != nil {
		return nil, err
	}

	// The event row is inserted in the same transaction as the point write;
	// the OutboxRelay publishes it to Kafka asynchronously.
	if _, err := h.pointRepo.Create(ctx, point, port.ResourceEvent{
		EventType:  platEvent.TypePointCreated,
		TenantID:   tenantID,
		ResourceID: id,
		Payload: platEvent.PointCreatedPayload{
			PointID:  id,
			TenantID: tenantID,
			AssetID:  strings.TrimSpace(cmd.AssetID),
			CUID:     strings.TrimSpace(cmd.CUID),
			MetricID: cmd.MetricID,
			Revision: point.Revision,
		},
	}); err != nil {
		return nil, err
	}

	return &CreatePointResult{PointID: id}, nil
}
