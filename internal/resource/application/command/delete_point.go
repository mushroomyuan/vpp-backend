package command

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type DeletePoint struct {
	TenantID string
	ID       string
}

type DeletePointHandler decorator.CommandHandler[DeletePoint, struct{}]

type deletePointHandler struct {
	pointRepo port.PointRepository
}

func NewDeletePointHandler(
	pointRepo port.PointRepository,
	metricClient decorator.MetricsClient,
) DeletePointHandler {
	if pointRepo == nil {
		panic("NewDeletePointHandler parameter pointRepo is nil")
	}
	return decorator.ApplyCommandDecorators[DeletePoint, struct{}](
		deletePointHandler{pointRepo: pointRepo},
		metricClient,
	)
}

func (h deletePointHandler) Handle(ctx context.Context, cmd DeletePoint) (struct{}, error) {
	point, err := h.pointRepo.FindByID(ctx, cmd.TenantID, cmd.ID)
	if err != nil {
		return struct{}{}, err
	}
	// The event row is inserted in the same transaction as the soft delete;
	// the OutboxRelay publishes it to Kafka asynchronously.
	if err := h.pointRepo.SoftDelete(ctx, cmd.TenantID, cmd.ID, port.ResourceEvent{
		EventType:  platEvent.TypePointDeleted,
		TenantID:   cmd.TenantID,
		ResourceID: cmd.ID,
		Payload: platEvent.PointDeletedPayload{
			PointID:  cmd.ID,
			TenantID: cmd.TenantID,
			CUID:     point.CUID,
		},
	}); err != nil {
		return struct{}{}, err
	}

	return struct{}{}, nil
}
