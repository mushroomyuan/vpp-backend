package command

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	platEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// MaxImportItems bounds a single import request. The whole batch commits in
// one transaction, so larger imports must be split client-side into several
// requests (each can carry its own idempotency key).
const MaxImportItems = 5000

var (
	// ErrImportValidation marks a batch whose items failed validation; the
	// handler still returns the aggregated result alongside this error.
	ErrImportValidation = errors.New("batch import validation failed: one or more items are invalid")
	// ErrImportTooLarge marks a batch above MaxImportItems.
	ErrImportTooLarge = errors.New("batch import exceeds the per-request item limit")
)

// importIDNamespace scopes deterministic idempotency-key-derived IDs to this
// service; uuid v5 keeps retries collision-free across tenants and keys.
var importIDNamespace = uuid.MustParse("6f1c2a3e-9b7d-4c55-8e6a-2d1f0a4b3c9d")

// ImportResult is the shared outcome of the three import commands.
type ImportResult struct {
	CreatedIDs   []string
	SkippedCount int
	FailedItems  []ImportItemError // set (with ErrImportValidation) on validation failure
}

// ImportItemError describes a single item that failed validation.
type ImportItemError struct {
	Index  int    // 0-based position in the original Items slice
	Name   string // item name for human-readable context
	Reason string
}

// newEntityID returns a deterministic UUID v5 when an idempotency key is set,
// otherwise a fresh random ID. Deterministic IDs make retries safe: the repo
// layer inserts with ON CONFLICT DO NOTHING, so replayed rows are skipped.
func newEntityID(tenantID, idempotencyKey string, index int) string {
	key := strings.TrimSpace(idempotencyKey)
	if key == "" {
		return idgen.Must()
	}
	return uuid.NewHash(sha1.New(), importIDNamespace, []byte(fmt.Sprintf("%s|%s|%d", tenantID, key, index)), 5).String()
}

func checkImportScope(tenantID string, items int) error {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return fmt.Errorf("tenant_id is required")
	}
	if items == 0 {
		return fmt.Errorf("items must not be empty")
	}
	if items > MaxImportItems {
		return fmt.Errorf("%w: got %d items, limit is %d", ErrImportTooLarge, items, MaxImportItems)
	}
	return nil
}

func importCompletedEvent(tenantID, targetType string, total, succeeded int) port.ResourceEvent {
	return port.ResourceEvent{
		EventType: platEvent.TypeImportCompleted,
		TenantID:  tenantID,
		Payload: platEvent.ImportCompletedPayload{
			TenantID:   tenantID,
			TargetType: targetType,
			Total:      total,
			Succeeded:  succeeded,
		},
	}
}

func normalizeOptionalString(v *string) *string {
	if v == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*v)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}
