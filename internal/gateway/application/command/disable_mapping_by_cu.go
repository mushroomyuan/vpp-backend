package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
)

// ErrInvalidDisableMapping reports a DisableMappingByCUCode that lacks
// tenant_id or cu_code. Retrying the same event cannot fix the payload.
var ErrInvalidDisableMapping = errors.New("gateway: invalid disable-mapping command")

// DisableMappingByCUCode disables the DeviceMapping that is bound to the given
// CUCode (= resource CU UUID by system convention). It is the Kafka-driven
// counterpart of DisableMapping: where DisableMapping requires a mapping ID
// known to the caller, this command performs the CUCode → mapping ID lookup
// internally.
//
// If no mapping exists for the given CUCode the command is a no-op (the deleted
// resource was not a CU, or was never mapped). This keeps the consumer
// idempotent and safe to retry.
type DisableMappingByCUCode struct {
	TenantID string
	// CUCode equals the resource CU UUID (system convention: CUCode = Resource CU ID).
	CUCode string
	// ResourceVersion is the subject version carried by the event. When it is
	// positive the disable is applied only if it is newer than the version the
	// mapping already recorded, so replayed or reordered events are no-ops.
	// 0 means unknown (event predates versioned events) and disables
	// unconditionally.
	ResourceVersion int64
}

type DisableMappingByCUCodeHandler = decorator.CommandHandler[DisableMappingByCUCode, struct{}]

type disableMappingByCUCodeHandler struct {
	repo port.MappingRepository
}

func NewDisableMappingByCUCodeHandler(
	repo port.MappingRepository,
	metricsClient decorator.MetricsClient,
) DisableMappingByCUCodeHandler {
	if repo == nil {
		panic("NewDisableMappingByCUCodeHandler: repo is required")
	}
	return decorator.ApplyCommandDecorators[DisableMappingByCUCode, struct{}](
		disableMappingByCUCodeHandler{repo: repo},
		metricsClient,
	)
}

func (h disableMappingByCUCodeHandler) Handle(ctx context.Context, cmd DisableMappingByCUCode) (struct{}, error) {
	tenantID := strings.TrimSpace(cmd.TenantID)
	cuCode := strings.TrimSpace(cmd.CUCode)
	if tenantID == "" || cuCode == "" {
		return struct{}{}, fmt.Errorf("%w: tenant_id and cu_code are required", ErrInvalidDisableMapping)
	}

	mapping, err := h.repo.GetByCUCode(ctx, tenantID, cuCode)
	if err != nil {
		if errors.Is(err, domain.ErrMappingNotFound) {
			// No mapping for this CUCode — the deleted/disabled resource was not a
			// mapped CU. This is expected and not an error.
			return struct{}{}, nil
		}
		return struct{}{}, fmt.Errorf("lookup mapping by cu_code: %w", err)
	}

	if cmd.ResourceVersion > 0 {
		if err := h.repo.DisableIfOlder(ctx, tenantID, mapping.ID, cmd.ResourceVersion); err != nil {
			return struct{}{}, fmt.Errorf("disable mapping %s (version %d): %w", mapping.ID, cmd.ResourceVersion, err)
		}
		return struct{}{}, nil
	}

	if err := h.repo.Disable(ctx, tenantID, mapping.ID); err != nil {
		return struct{}{}, fmt.Errorf("disable mapping %s: %w", mapping.ID, err)
	}
	return struct{}{}, nil
}
