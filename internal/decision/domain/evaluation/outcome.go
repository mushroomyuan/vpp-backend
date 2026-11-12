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

// Outcome is the kind-agnostic product of one evaluation.
// Objective is set only when Reason is fired.
type Outcome struct {
	Objective objective.Objective
	Reason    string
}

// Result is what an Evaluator returns. Each kind defines its own concrete
// result type carrying kind-specific firing metadata; the framework reads the
// embedded Outcome and probes optional behaviors through interfaces, so the
// generic layer never carries per-kind fields.
type Result interface {
	Base() Outcome
}

// Claimant is implemented by results whose firing must compete for a cooldown
// slot inside the plan transaction. The framework claims the returned key
// atomically with the plan; a lost claim rolls the plan back. Kinds without
// cooldown semantics simply do not implement it.
type Claimant interface {
	CooldownClaimKey() *policy.CooldownKey
}
