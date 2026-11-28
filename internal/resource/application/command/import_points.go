package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// ImportPoints synchronously imports one batch of points under an asset+CU.
type ImportPoints struct {
	TenantID       string
	AssetID        string
	CUID           string
	IdempotencyKey string
	Items          []PointImportItem
}

// PointImportItem is the per-record input for batch point import.
type PointImportItem struct {
	MetricID         string
	ExternalAddress  string
	AccessMode       model.AccessMode
	Scale            float64
	Offset           float64
	Enabled          bool
	SafetyConstraint *model.PointSafetyConstraint
}

func (p PointImportItem) Validate() error {
	_, err := model.NewPoint(model.CreatePointParams{
		ID:               "00000000-0000-0000-0000-000000000000",
		AssetID:          "00000000-0000-0000-0000-000000000001",
		CUID:             "00000000-0000-0000-0000-000000000002",
		MetricID:         p.MetricID,
		ExternalAddress:  p.ExternalAddress,
		AccessMode:       p.AccessMode,
		Scale:            p.Scale,
		Offset:           p.Offset,
		Enabled:          p.Enabled,
		SafetyConstraint: p.SafetyConstraint,
	})
	return err
}

type ImportPointsHandler decorator.CommandHandler[ImportPoints, *ImportResult]

type importPointsHandler struct {
	pointRepo port.PointRepository
}

func NewImportPointsHandler(
	pointRepo port.PointRepository,
	metricClient decorator.MetricsClient,
) ImportPointsHandler {
	if pointRepo == nil {
		panic("NewImportPointsHandler: pointRepo is nil")
	}
	return decorator.ApplyCommandDecorators[ImportPoints, *ImportResult](
		importPointsHandler{pointRepo: pointRepo},
		metricClient,
	)
}

func (h importPointsHandler) Handle(ctx context.Context, cmd ImportPoints) (*ImportResult, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	if err := checkImportScope(tenantID, len(cmd.Items)); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cmd.AssetID) == "" {
		return nil, fmt.Errorf("asset_id is required")
	}
	if strings.TrimSpace(cmd.CUID) == "" {
		return nil, fmt.Errorf("cu_id is required")
	}
	if failed := validatePointImportItems(cmd.Items); len(failed) > 0 {
		return &ImportResult{FailedItems: failed}, ErrImportValidation
	}

	points := make([]*model.Point, 0, len(cmd.Items))
	for i, item := range cmd.Items {
		point, err := model.NewPoint(model.CreatePointParams{
			ID:               newEntityID(tenantID, cmd.IdempotencyKey, i),
			TenantID:         tenantID,
			AssetID:          cmd.AssetID,
			CUID:             cmd.CUID,
			MetricID:         item.MetricID,
			ExternalAddress:  item.ExternalAddress,
			AccessMode:       item.AccessMode,
			Scale:            item.Scale,
			Offset:           item.Offset,
			Enabled:          item.Enabled,
			SafetyConstraint: item.SafetyConstraint,
		})
		if err != nil {
			return nil, fmt.Errorf("build point at index %d: %w", i, err)
		}
		points = append(points, point)
	}

	inserted, err := h.pointRepo.BatchCreate(ctx, points, importCompletedEvent(tenantID, "point", len(cmd.Items), len(points)))
	if err != nil {
		return nil, err
	}
	return &ImportResult{CreatedIDs: inserted, SkippedCount: len(cmd.Items) - len(inserted)}, nil
}

func validatePointImportItems(items []PointImportItem) []ImportItemError {
	var out []ImportItemError
	for i, item := range items {
		if err := item.Validate(); err != nil {
			out = append(out, ImportItemError{Index: i, Name: item.MetricID, Reason: err.Error()})
		}
	}
	return out
}
