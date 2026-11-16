package evaluation

import (
	"github.com/mushroomyuan/vpp-backend/decision/domain/objective"
	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
)

const (
	ReasonFired             = "fired"
	ReasonInBand            = "in_band"
	ReasonCooldown          = "cooldown"
	ReasonEmpty             = "empty_scope"
	ReasonInvalidCapability = "invalid_capability"
	ReasonUnusableState     = "unusable_state"
	ReasonInvalidScope      = "invalid_scope"
)

// Outcome is the product of one evaluation. Objective and Claim are set only
// when Reason is fired: Objective is the regulation target, and Claim is the
// cooldown key to compete for inside the plan transaction.
//
// Cooldown is a framework mechanism every policy gets; the per-kind part is
// only the Slot value inside the key, which each evaluator chooses for
// itself (SOC uses charge/discharge, other kinds use DefaultCooldownSlot).
// Keeping Claim here — typed as the framework's CooldownKey — avoids carrying
// any kind vocabulary in the generic result while staying a plain struct.
type Outcome struct {
	Objective objective.Objective
	Reason    string
	Claim     policy.CooldownKey
}
