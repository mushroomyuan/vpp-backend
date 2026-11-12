package policy

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// CooldownSlot distinguishes cooldown records of one policy. It is an opaque
// sub-key whose meaning the policy kind defines: SOC uses "charge"/
// "discharge" so the two directions cool down independently; kinds without
// sub-slots use DefaultCooldownSlot. The framework stores and matches the
// slot without interpreting it.
type CooldownSlot string

// DefaultCooldownSlot is the slot for kinds that cool down per policy
// without any sub-division.
const DefaultCooldownSlot CooldownSlot = "default"

// CooldownKey suppresses repeat triggers of one policy.
// Asset and site policies share one key; CUs under that policy do not time separately.
type CooldownKey struct {
	TenantID string
	PolicyID string
	Slot     CooldownSlot
}

// Validate checks the identity of a cooldown record.
func (k CooldownKey) Validate() error {
	if strings.TrimSpace(k.TenantID) == "" {
		return fmt.Errorf("policy: tenant_id is required")
	}
	if strings.TrimSpace(k.PolicyID) == "" {
		return fmt.Errorf("policy: policy_id is required")
	}
	if strings.TrimSpace(string(k.Slot)) == "" {
		return fmt.Errorf("policy: cooldown slot is required")
	}
	return nil
}

// CooldownStore records whether a policy trigger may fire.
// CoolingDown is evaluated at now. MarkTriggered stores the exclusive end of the window.
// The in-memory store is for unit tests. Postgres upsert is what the service runs,
// and the plan transaction uses it to compete for the trigger.
type CooldownStore interface {
	CoolingDown(ctx context.Context, key CooldownKey, now time.Time) (bool, error)
	MarkTriggered(ctx context.Context, key CooldownKey, until time.Time) error
}
