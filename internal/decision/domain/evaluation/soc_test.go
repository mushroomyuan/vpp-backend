package evaluation

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/memory"
	dctx "github.com/mushroomyuan/vpp-backend/decision/domain/context"
	"github.com/mushroomyuan/vpp-backend/decision/domain/objective"
	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

func TestSOCEvaluator_NoTriggerWithinBand(t *testing.T) {
	at := atTime()
	p := socPolicy(policy.TargetScope{Type: port.ScopeAsset, ID: "asset-1"}, time.Minute)
	dc := mustContext(t, p.Scope, []cuFixture{
		{id: "cu-a", soc: 10, energy: 100},
		{id: "cu-b", soc: 90, energy: 100},
	}, at)
	outcome, err := newEval(t).Evaluate(context.Background(), Input{Policy: p, DC: dc, Now: at, Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	base := outcome.Base()
	if base.Objective != nil || base.Reason != ReasonInBand {
		t.Fatalf("outcome = %+v, weighted SOC 50 must stay inside 20..90", base)
	}
}

func TestSOCEvaluator_CUUsesItsOwnSOCAndAssetUsesEnergyWeights(t *testing.T) {
	at := atTime()
	eval := newEval(t)

	cuPolicy := socPolicy(policy.TargetScope{Type: port.ScopeCU, ID: "cu-1"}, time.Minute)
	specOf(cuPolicy).ChargePowerKW = 50
	cuDC := mustContext(t, cuPolicy.Scope, []cuFixture{{id: "cu-1", soc: 15, energy: 100}}, at)
	fired, err := eval.Evaluate(context.Background(), Input{Policy: cuPolicy, DC: cuDC, Now: at, Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	cuFired := socOutcome(t, fired)
	if cuFired.Objective == nil || cuFired.Reason != ReasonFired {
		t.Fatalf("cu charge = %+v", cuFired.Objective)
	}
	firedPower, ok := powerOf(cuFired.Objective)
	if !ok || firedPower.TargetPowerKW != -50 {
		t.Fatalf("cu charge = %+v", cuFired.Objective)
	}
	if cuFired.Claim == nil || cuFired.Claim.Slot != policy.CooldownSlot(DirectionCharge) {
		t.Fatalf("cu charge claim = %+v", cuFired.Claim)
	}

	asset := socPolicy(policy.TargetScope{Type: port.ScopeAsset, ID: "asset-1"}, time.Minute)
	specOf(asset).DischargePowerKW = 80
	assetDC := mustContext(t, asset.Scope, []cuFixture{
		{id: "cu-a", soc: 80, energy: 100},
		{id: "cu-b", soc: 100, energy: 300},
	}, at)
	// (80*100 + 100*300) / 400 = 95, above max 90.
	fired, err = eval.Evaluate(context.Background(), Input{Policy: asset, DC: assetDC, Now: at, Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	assetFired := socOutcome(t, fired)
	firedPower, ok = powerOf(assetFired.Objective)
	if !ok || firedPower.TargetPowerKW != 80 || firedPower.Scope != asset.Scope {
		t.Fatalf("asset discharge = %+v", assetFired.Objective)
	}
	if assetFired.Claim == nil || assetFired.Claim.Slot != policy.CooldownSlot(DirectionDischarge) {
		t.Fatalf("asset discharge claim = %+v", assetFired.Claim)
	}
}

func TestSOCEvaluator_CooldownDoesNotSuppressOppositeDirection(t *testing.T) {
	at := atTime()
	store := memory.NewCooldownStore()
	eval := NewSOCEvaluator(store, time.Minute, seqIDs())
	p := socPolicy(policy.TargetScope{Type: port.ScopeCU, ID: "cu-1"}, time.Minute)
	specOf(p).ChargePowerKW = 50
	specOf(p).DischargePowerKW = 40
	low := mustContext(t, p.Scope, []cuFixture{{id: "cu-1", soc: 5, energy: 200}}, at)
	first, err := eval.Evaluate(context.Background(), Input{Policy: p, DC: low, Now: at, Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	firstRes := socOutcome(t, first)
	if firstRes.Reason != ReasonFired {
		t.Fatalf("charge = %+v", firstRes)
	}
	if firstPower, ok := powerOf(firstRes.Objective); !ok || firstPower.TargetPowerKW != -50 {
		t.Fatalf("charge = %+v", firstRes.Objective)
	}
	if err := store.MarkTriggered(context.Background(), policy.CooldownKey{
		TenantID: p.TenantID, PolicyID: p.ID, Slot: "charge",
	}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	high := mustContext(t, p.Scope, []cuFixture{{id: "cu-1", soc: 95, energy: 200}}, at)
	second, err := eval.Evaluate(context.Background(), Input{Policy: p, DC: high, Now: at.Add(10 * time.Second), Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	secondRes := socOutcome(t, second)
	if secondRes.Reason != ReasonFired {
		t.Fatalf("discharge = %+v", secondRes)
	}
	if secondPower, ok := powerOf(secondRes.Objective); !ok || secondPower.TargetPowerKW != 40 {
		t.Fatalf("discharge = %+v", secondRes.Objective)
	}

	third, err := eval.Evaluate(context.Background(), Input{Policy: p, DC: low, Now: at.Add(15 * time.Second), Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	thirdRes := socOutcome(t, third)
	if thirdRes.Reason != ReasonCooldown || thirdRes.Objective != nil || thirdRes.Claim != nil {
		t.Fatalf("charge still cooling = %+v", thirdRes)
	}
}

func newEval(t *testing.T) *SOCEvaluator {
	t.Helper()
	return NewSOCEvaluator(memory.NewCooldownStore(), time.Minute, seqIDs())
}

func socPolicy(scope policy.TargetScope, cooldown time.Duration) *policy.Policy {
	p, err := policy.NewPolicy(policy.NewPolicyParams{
		ID:       "policy-1",
		TenantID: "tenant-1",
		Name:     "soc",
		Kind:     policy.KindSOCThreshold,
		Scope:    scope,
		Enabled:  true,
		Cooldown: cooldown,
		Spec: &policy.SOCThresholdSpec{
			MinSOC: 20, MaxSOC: 90, ChargePowerKW: 100, DischargePowerKW: 80,
		},
	})
	if err != nil {
		panic(err)
	}
	return p
}

// specOf extracts the SOC spec for tests that mutate policy fields.
func specOf(p *policy.Policy) *policy.SOCThresholdSpec {
	spec, ok := p.Spec.(*policy.SOCThresholdSpec)
	if !ok {
		panic(fmt.Sprintf("policy %s spec = %T, want *SOCThresholdSpec", p.ID, p.Spec))
	}
	return spec
}

// powerOf extracts the concrete power objective for assertions.
func powerOf(obj objective.Objective) (*objective.PowerObjective, bool) {
	p, ok := obj.(*objective.PowerObjective)
	return p, ok
}

// socOutcome extracts the concrete SOC result for assertions.
func socOutcome(t *testing.T, r Result) SOCOutcome {
	t.Helper()
	so, ok := r.(SOCOutcome)
	if !ok {
		t.Fatalf("result = %T, want SOCOutcome", r)
	}
	return so
}

func TestDirection_Validate(t *testing.T) {
	if err := DirectionCharge.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Direction("idle").Validate(); err == nil {
		t.Fatal("unknown direction should fail")
	}
}

type cuFixture struct {
	id     string
	soc    float64
	energy float64
}

func mustContext(t *testing.T, scope policy.TargetScope, cus []cuFixture, at time.Time) dctx.DecisionContext {
	t.Helper()
	members := make([]port.ResolvedCU, len(cus))
	units := make([]dctx.CUState, len(cus))
	for i, cu := range cus {
		members[i] = port.ResolvedCU{
			CUID:      cu.id,
			AssetID:   "asset-1",
			Lifecycle: port.LifecycleActive,
			Capabilities: []port.ResolvedCapability{{
				CapabilityID:  contracts.CapabilityEnergyStorage,
				SchemaVersion: 1,
				Enabled:       true,
				Spec: map[string]any{
					"usable_energy_kwh":      cu.energy,
					"max_charge_power_kw":    100.0,
					"max_discharge_power_kw": 100.0,
				},
			}},
			Bindings: []port.ResolvedBinding{{
				MetricID:   contracts.MetricElectricalActivePowerSetpoint,
				AccessMode: port.BindingAccessWrite,
				Enabled:    true,
				Revision:   3,
			}},
		}
		units[i] = dctx.CUState{
			CUCode: cu.id,
			Metrics: []port.MetricSample{{
				MetricID:   contracts.MetricEnergyStorageStateOfCharge,
				Value:      cu.soc,
				ObservedAt: at,
				Quality:    port.QualityGood,
			}},
		}
	}
	dc, err := dctx.NewDecisionContext("tenant-1", scope, port.ResolvedScope{
		ScopeType:        scope.Type,
		ScopeID:          scope.ID,
		ResourceRevision: "rev-1",
		PrecheckOK:       true,
		Members:          members,
	}, dctx.ScopeState{Quality: port.QualityGood, Units: units}, at)
	if err != nil {
		t.Fatal(err)
	}
	return dc
}

func seqIDs() func() string {
	n := 0
	return func() string {
		n++
		return "id-" + itoa(n)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func atTime() time.Time {
	return time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
}
