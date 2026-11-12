package evaluation

import (
	"context"
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	dctx "github.com/mushroomyuan/vpp-backend/decision/domain/context"
	"github.com/mushroomyuan/vpp-backend/decision/domain/objective"
	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

// SOCOutcome is the SOC evaluator's concrete result: the generic Outcome plus
// the cooldown slot to claim when the outcome fired. The framework reads the
// embedded Outcome and discovers the claim through the Claimant interface;
// nothing SOC-specific appears in the generic layer.
type SOCOutcome struct {
	Outcome
	// Claim is the cooldown key checked during evaluation and claimed
	// atomically with the plan. It is set only when Reason is fired.
	Claim *policy.CooldownKey
}

// Base returns the kind-agnostic part of the result.
func (r SOCOutcome) Base() Outcome { return r.Outcome }

// CooldownClaimKey returns the cooldown slot this firing claims.
func (r SOCOutcome) CooldownClaimKey() *policy.CooldownKey { return r.Claim }

// SOCEvaluator compares state of charge with a policy threshold.
// A CU scope uses that CU. An asset or site uses the energy-weighted average.
type SOCEvaluator struct {
	cooldown        policy.CooldownStore
	defaultCooldown time.Duration
	newID           func() string
}

// NewSOCEvaluator requires a cooldown store, a positive default cooldown, and an id function.
func NewSOCEvaluator(cooldown policy.CooldownStore, defaultCooldown time.Duration, newID func() string) *SOCEvaluator {
	if cooldown == nil {
		panic("NewSOCEvaluator: cooldown store is required")
	}
	if defaultCooldown <= 0 {
		panic("NewSOCEvaluator: default cooldown must be positive")
	}
	if newID == nil {
		panic("NewSOCEvaluator: id function is required")
	}
	return &SOCEvaluator{cooldown: cooldown, defaultCooldown: defaultCooldown, newID: newID}
}

// Kind returns the policy kind this evaluator handles.
func (e *SOCEvaluator) Kind() policy.Kind { return policy.KindSOCThreshold }

// ScopeQuery builds the ResolveScope request for a SOC policy.
func (e *SOCEvaluator) ScopeQuery(p *policy.Policy) (port.ScopeQuery, error) {
	if p == nil || p.Kind != policy.KindSOCThreshold {
		return port.ScopeQuery{}, fmt.Errorf("evaluation: soc policy is required")
	}
	if err := p.Validate(); err != nil {
		return port.ScopeQuery{}, err
	}
	return policy.SOCScopeQueryFor(p.TenantID, p.Scope)
}

// Metrics returns the SOC samples the decision cycle must collect.
func (e *SOCEvaluator) Metrics() []contracts.MetricID {
	return []contracts.MetricID{contracts.MetricEnergyStorageStateOfCharge}
}

// Input is one enabled SOC policy plus the context collected for it.
type Input struct {
	Policy *policy.Policy
	DC     dctx.DecisionContext
	Now    time.Time
	Window time.Duration
}

// Evaluate returns a SOCOutcome: the generic Outcome plus the cooldown slot
// when fired. The power sign follows electrical.active_power_setpoint.v1:
// positive discharges, negative charges.
func (e *SOCEvaluator) Evaluate(ctx context.Context, in Input) (Result, error) {
	if e == nil {
		return nil, fmt.Errorf("evaluation: evaluator is nil")
	}
	p := in.Policy
	if p == nil || p.Kind != policy.KindSOCThreshold {
		return nil, fmt.Errorf("evaluation: soc policy is required")
	}
	spec, ok := p.Spec.(*policy.SOCThresholdSpec)
	if !ok {
		return nil, fmt.Errorf("evaluation: policy %s has no SOC threshold spec", p.ID)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if in.DC.TenantID != p.TenantID || in.DC.Scope != p.Scope {
		return nil, fmt.Errorf("evaluation: context scope does not match the policy")
	}
	if in.Now.IsZero() || in.Window <= 0 {
		return nil, fmt.Errorf("evaluation: now and a positive window are required")
	}

	if len(in.DC.Resolved.Members) == 0 {
		return SOCOutcome{Outcome: Outcome{Reason: ReasonEmpty}}, nil
	}
	if p.Scope.Type == port.ScopeCU && len(in.DC.Resolved.Members) != 1 {
		return SOCOutcome{Outcome: Outcome{Reason: ReasonInvalidScope}}, nil
	}
	for _, member := range in.DC.Resolved.Members {
		if _, ok := dctx.EnergyStorageSpec(member); !ok {
			return SOCOutcome{Outcome: Outcome{Reason: ReasonInvalidCapability}}, nil
		}
		if _, ok := dctx.ActivePowerSetpointBinding(member); !ok {
			return SOCOutcome{Outcome: Outcome{Reason: ReasonInvalidCapability}}, nil
		}
	}

	soc, ok := aggregateSOC(p.Scope.Type, in.DC)
	if !ok {
		return SOCOutcome{Outcome: Outcome{Reason: ReasonUnusableState}}, nil
	}

	var (
		direction Direction
		magnitude float64
	)
	switch {
	case soc <= spec.MinSOC:
		direction = DirectionCharge
		magnitude = spec.ChargePowerKW
	case soc >= spec.MaxSOC:
		direction = DirectionDischarge
		magnitude = spec.DischargePowerKW
	default:
		return SOCOutcome{Outcome: Outcome{Reason: ReasonInBand}}, nil
	}

	key := policy.CooldownKey{TenantID: p.TenantID, PolicyID: p.ID, Slot: policy.CooldownSlot(direction)}
	cooling, err := e.cooldown.CoolingDown(ctx, key, in.Now)
	if err != nil {
		return nil, err
	}
	if cooling {
		return SOCOutcome{Outcome: Outcome{Reason: ReasonCooldown}}, nil
	}

	target := magnitude
	if direction == DirectionCharge {
		target = -magnitude
	}
	obj, err := objective.NewPowerObjective(objective.NewPowerObjectiveParams{
		ID:            e.newID(),
		TenantID:      p.TenantID,
		Scope:         p.Scope,
		MetricID:      contracts.MetricElectricalActivePowerSetpoint,
		TargetPowerKW: target,
		Window: objective.TimeWindow{
			Start: in.Now,
			End:   in.Now.Add(in.Window),
		},
		Source:         objective.SourcePolicy,
		SourceID:       p.ID,
		IdempotencyKey: fmt.Sprintf("%s:%s:%d", p.ID, direction, in.Now.UnixNano()),
		PolicyID:       p.ID,
		PolicyVersion:  p.Version,
	})
	if err != nil {
		return nil, err
	}
	return SOCOutcome{
		Outcome: Outcome{Objective: obj, Reason: ReasonFired},
		Claim:   &key,
	}, nil
}

// CooldownUntil is the exclusive end of the window for a policy that just fired.
func CooldownUntil(p *policy.Policy, defaultCooldown time.Duration, now time.Time) time.Time {
	d := p.Cooldown
	if d <= 0 {
		d = defaultCooldown
	}
	return now.Add(d)
}

func aggregateSOC(scopeType port.ScopeType, dc dctx.DecisionContext) (float64, bool) {
	samples := map[string]float64{}
	for _, unit := range dc.State.Units {
		value, ok := socSample(unit)
		if !ok {
			return 0, false
		}
		samples[unit.CUCode] = value
	}
	if scopeType == port.ScopeCU {
		value, ok := samples[dc.Resolved.Members[0].CUID]
		return value, ok
	}

	var weighted, energy float64
	for _, member := range dc.Resolved.Members {
		soc, ok := samples[member.CUID]
		if !ok {
			return 0, false
		}
		spec, ok := dctx.EnergyStorageSpec(member)
		if !ok || spec.UsableEnergyKWh <= 0 {
			return 0, false
		}
		weighted += soc * spec.UsableEnergyKWh
		energy += spec.UsableEnergyKWh
	}
	if energy <= 0 {
		return 0, false
	}
	return weighted / energy, true
}

func socSample(unit dctx.CUState) (float64, bool) {
	for _, sample := range unit.Metrics {
		if sample.MetricID == contracts.MetricEnergyStorageStateOfCharge && sample.Quality == port.QualityGood {
			return sample.Value, true
		}
	}
	return 0, false
}
