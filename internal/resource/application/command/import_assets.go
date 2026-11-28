package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// ImportAssets synchronously imports one batch of assets under a site.
type ImportAssets struct {
	TenantID       string
	SiteID         string
	IdempotencyKey string
	Items          []AssetImportItem
}

// AssetImportItem is the per-record input for batch asset import.
type AssetImportItem struct {
	Name            string
	DispatchStatus  model.DispatchStatus
	SubType         *string
	RatedCapacityKW *float64
	DispatchMode    *string
	EnergyType      *string
	OwnerType       *string
	Description     *string
	MarketEnabled   *bool
	Metadata        map[string]any
}

func (a AssetImportItem) Validate() error {
	if a.Name == "" {
		return errors.New("Name is required") //nolint:staticcheck
	}
	if a.SubType != nil && *a.SubType == "" {
		return errors.New("SubType cannot be empty string")
	}
	if a.DispatchMode != nil && *a.DispatchMode == "" {
		return errors.New("DispatchMode cannot be empty string")
	}
	if a.EnergyType != nil && *a.EnergyType == "" {
		return errors.New("EnergyType cannot be empty string")
	}
	if a.OwnerType != nil && *a.OwnerType == "" {
		return errors.New("OwnerType cannot be empty string")
	}
	if a.Description != nil && *a.Description == "" {
		return errors.New("Description cannot be empty string") //nolint:staticcheck
	}
	if a.RatedCapacityKW != nil && *a.RatedCapacityKW < 0 {
		return errors.New("RatedCapacityKW must be non-negative")
	}
	return nil
}

type ImportAssetsHandler decorator.CommandHandler[ImportAssets, *ImportResult]

type importAssetsHandler struct {
	assetRepo port.AssetRepository
}

func NewImportAssetsHandler(
	assetRepo port.AssetRepository,
	metricClient decorator.MetricsClient,
) ImportAssetsHandler {
	if assetRepo == nil {
		panic("NewImportAssetsHandler: assetRepo is nil")
	}
	return decorator.ApplyCommandDecorators[ImportAssets, *ImportResult](
		importAssetsHandler{assetRepo: assetRepo},
		metricClient,
	)
}

func (h importAssetsHandler) Handle(ctx context.Context, cmd ImportAssets) (*ImportResult, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	if err := checkImportScope(tenantID, len(cmd.Items)); err != nil {
		return nil, err
	}
	if failed := validateAssetImportItems(cmd.Items); len(failed) > 0 {
		return &ImportResult{FailedItems: failed}, ErrImportValidation
	}

	siteID := strings.TrimSpace(cmd.SiteID)
	var parentID *string
	if siteID != "" {
		parentID = &siteID
	}

	assets := make([]*model.Asset, 0, len(cmd.Items))
	for i, item := range cmd.Items {
		ds := item.DispatchStatus
		if strings.TrimSpace(string(ds)) == "" {
			ds = model.DispatchStatusUnknown
		}
		asset, err := model.NewAsset(model.CreateAssetParams{
			ID:              newEntityID(tenantID, cmd.IdempotencyKey, i),
			TenantID:        tenantID,
			ParentID:        parentID,
			DisplayName:     strings.TrimSpace(item.Name),
			DispatchStatus:  ds,
			RatedCapacityKW: item.RatedCapacityKW,
			DispatchMode:    normalizeOptionalString(item.DispatchMode),
			EnergyType:      normalizeOptionalString(item.EnergyType),
			OwnerType:       normalizeOptionalString(item.OwnerType),
			SubType:         normalizeOptionalString(item.SubType),
			Description:     normalizeOptionalString(item.Description),
			MarketEnabled:   item.MarketEnabled,
		})
		if err != nil {
			return nil, fmt.Errorf("build asset at index %d: %w", i, err)
		}
		if item.Metadata != nil {
			for k, v := range item.Metadata {
				asset.Metadata[k] = v
			}
		}
		assets = append(assets, asset)
	}

	inserted, err := h.assetRepo.BatchCreate(ctx, assets, importCompletedEvent(tenantID, "asset", len(cmd.Items), len(assets)))
	if err != nil {
		return nil, err
	}
	return &ImportResult{CreatedIDs: inserted, SkippedCount: len(cmd.Items) - len(inserted)}, nil
}

func validateAssetImportItems(items []AssetImportItem) []ImportItemError {
	var out []ImportItemError
	for i, item := range items {
		if err := item.Validate(); err != nil {
			out = append(out, ImportItemError{Index: i, Name: item.Name, Reason: err.Error()})
		}
	}
	return out
}
