package command

import (
	"context"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// ImportCUs synchronously imports one batch of CUs. Each item may carry its
// own parent asset ID; when omitted, AssetID is used as the default parent.
type ImportCUs struct {
	TenantID       string
	AssetID        string
	IdempotencyKey string
	Items          []CUImportItem
}

// CUImportItem is the per-record input for batch CU import.
type CUImportItem struct {
	ParentID       *string
	Name           string
	Type           string
	Provider       *string
	ExternalID     *string
	Protocol       *string
	ProtocolConfig map[string]any
	Connection     *model.ConnectionConfig
	Description    *string
	Metadata       map[string]any
}

func (c CUImportItem) Validate() error {
	var missing []string
	if c.Name == "" {
		missing = append(missing, "Name")
	}
	if c.Type == "" {
		missing = append(missing, "Type")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required fields: %v", missing)
	}
	return nil
}

type ImportCUsHandler decorator.CommandHandler[ImportCUs, *ImportResult]

type importCUsHandler struct {
	cuRepo port.CURepository
}

func NewImportCUsHandler(
	cuRepo port.CURepository,
	metricClient decorator.MetricsClient,
) ImportCUsHandler {
	if cuRepo == nil {
		panic("NewImportCUsHandler: cuRepo is nil")
	}
	return decorator.ApplyCommandDecorators[ImportCUs, *ImportResult](
		importCUsHandler{cuRepo: cuRepo},
		metricClient,
	)
}

func (h importCUsHandler) Handle(ctx context.Context, cmd ImportCUs) (*ImportResult, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	if err := checkImportScope(tenantID, len(cmd.Items)); err != nil {
		return nil, err
	}
	if failed := validateCUImportItems(cmd.Items); len(failed) > 0 {
		return &ImportResult{FailedItems: failed}, ErrImportValidation
	}

	cus := make([]*model.CU, 0, len(cmd.Items))
	for i, item := range cmd.Items {
		var subType *string
		if t := strings.TrimSpace(item.Type); t != "" {
			subType = &t
		}
		parentID := item.ParentID
		if parentID == nil {
			if aid := strings.TrimSpace(cmd.AssetID); aid != "" {
				parentID = &aid
			}
		}
		cu, err := model.NewCU(model.CreateCUParams{
			ID:             newEntityID(tenantID, cmd.IdempotencyKey, i),
			TenantID:       tenantID,
			ParentID:       parentID,
			DisplayName:    strings.TrimSpace(item.Name),
			SubType:        subType,
			Provider:       item.Provider,
			ExternalID:     item.ExternalID,
			Protocol:       item.Protocol,
			Description:    item.Description,
			ProtocolConfig: item.ProtocolConfig,
			Connection:     item.Connection,
		})
		if err != nil {
			return nil, fmt.Errorf("build cu at index %d: %w", i, err)
		}
		if item.Metadata != nil {
			for k, v := range item.Metadata {
				cu.Metadata[k] = v
			}
		}
		cus = append(cus, cu)
	}

	inserted, err := h.cuRepo.BatchCreate(ctx, cus, importCompletedEvent(tenantID, "cu", len(cmd.Items), len(cus)))
	if err != nil {
		return nil, err
	}
	return &ImportResult{CreatedIDs: inserted, SkippedCount: len(cmd.Items) - len(inserted)}, nil
}

func validateCUImportItems(items []CUImportItem) []ImportItemError {
	var out []ImportItemError
	for i, item := range items {
		if err := item.Validate(); err != nil {
			out = append(out, ImportItemError{Index: i, Name: item.Name, Reason: err.Error()})
		}
	}
	return out
}
