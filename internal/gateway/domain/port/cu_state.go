package port

import "context"

// CUState is the resource service's authoritative view of one Control Unit, as
// needed by the mapping reconciler. It intentionally carries no attributes: the
// reconciler only decides whether a derived mapping may stay active.
type CUState struct {
	// Exists is false when the CU is absent (soft-deleted or never created).
	Exists bool
	// Active is true only for lifecycle_status=active. Disabled and
	// decommissioned CUs must not keep an active mapping.
	Active bool
	// Version is the node version observed at read time, or 0 when unknown.
	// Reserved for drift detection; the reconciler does not depend on it yet.
	Version int64
}

// CUStateReader reads the authoritative lifecycle state of a CU.
//
// Implementations must translate "not found" into CUState{Exists:false}, nil:
// a deleted CU is drift to repair, not an error. Every other failure is a real
// error and must be returned, so the reconciler can skip instead of disabling a
// mapping on a transient outage.
type CUStateReader interface {
	GetCUState(ctx context.Context, tenantID, cuID string) (CUState, error)
}
