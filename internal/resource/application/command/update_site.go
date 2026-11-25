package command

import (
	"context"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type UpdateSite struct {
	TenantID    string
	ID          string
	Name        string
	Location    model.Location
	Description string
}

type UpdateSiteHandler decorator.CommandHandler[UpdateSite, struct{}]

type updateSiteHandler struct {
	siteRepo port.SiteRepository
}

func NewUpdateSiteHandler(
	siteRepo port.SiteRepository,
	metricClient decorator.MetricsClient,
) UpdateSiteHandler {
	if siteRepo == nil {
		panic("NewUpdateSiteHandler parameter siteRepo is nil")
	}
	return decorator.ApplyCommandDecorators[UpdateSite, struct{}](
		updateSiteHandler{siteRepo: siteRepo},
		metricClient,
	)
}

func (h updateSiteHandler) Handle(ctx context.Context, cmd UpdateSite) (struct{}, error) {
	site, err := h.siteRepo.FindByID(ctx, cmd.TenantID, cmd.ID)
	if err != nil {
		return struct{}{}, err
	}

	if err := site.Rename(cmd.Name); err != nil {
		return struct{}{}, err
	}
	site.UpdateDescription(cmd.Description)

	var loc *model.Location
	if cmd.Location != (model.Location{}) {
		l := cmd.Location
		loc = &l
	}
	site.SetLocation(loc)

	// The event row is inserted in the same transaction as the site write;
	// the OutboxRelay publishes it to Kafka asynchronously.
	if err = h.siteRepo.Update(ctx, site, port.ResourceEvent{
		EventType:  platEvent.TypeSiteUpdated,
		TenantID:   cmd.TenantID,
		ResourceID: cmd.ID,
		Payload: platEvent.SiteUpdatedPayload{
			SiteID:   cmd.ID,
			TenantID: cmd.TenantID,
			Name:     cmd.Name,
		},
	}); err != nil {
		return struct{}{}, err
	}

	return struct{}{}, nil
}
