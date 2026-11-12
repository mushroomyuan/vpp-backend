package evaluation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

func TestRegistry_DispatchesByKind(t *testing.T) {
	registry := NewRegistry(newEval(t))
	p := socPolicy(policy.TargetScope{Type: port.ScopeCU, ID: "cu-1"}, time.Minute)

	query, err := registry.ScopeQuery(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(query.RequiredMetrics) != 2 {
		t.Fatalf("scope query metrics = %+v", query.RequiredMetrics)
	}

	metrics, err := registry.Metrics(policy.KindSOCThreshold)
	if err != nil {
		t.Fatal(err)
	}
	if len(metrics) != 1 {
		t.Fatalf("metrics = %v", metrics)
	}

	outcome, err := registry.Evaluate(context.Background(), Input{
		Policy: p,
		DC:     mustContext(t, p.Scope, []cuFixture{{id: "cu-1", soc: 15, energy: 100}}, atTime()),
		Now:    atTime(),
		Window: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := outcome.Base()
	if base.Reason != ReasonFired || base.Objective == nil {
		t.Fatalf("outcome = %+v", base)
	}
	// The concrete result carries the SOC claim; the framework reads it via Claimant.
	claimant, ok := outcome.(Claimant)
	if !ok || claimant.CooldownClaimKey() == nil {
		t.Fatalf("result %T does not expose a cooldown claim", outcome)
	}
}

func TestRegistry_UnknownKindIsAnError(t *testing.T) {
	registry := NewRegistry(newEval(t))
	other := socPolicy(policy.TargetScope{Type: port.ScopeCU, ID: "cu-1"}, time.Minute)
	other.Kind = "market"

	if _, err := registry.ScopeQuery(other); err == nil || !strings.Contains(err.Error(), "no evaluator") {
		t.Fatalf("ScopeQuery err = %v", err)
	}
	if _, err := registry.Metrics("market"); err == nil || !strings.Contains(err.Error(), "no evaluator") {
		t.Fatalf("Metrics err = %v", err)
	}
	res, err := registry.Evaluate(context.Background(), Input{Policy: other, Now: atTime(), Window: time.Minute})
	if err == nil || !strings.Contains(err.Error(), "no evaluator") {
		t.Fatalf("Evaluate = %+v, err %v", res, err)
	}
}

func TestRegistry_RejectsBadConstruction(t *testing.T) {
	eval := newEval(t)
	assertPanics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s: expected panic", name)
			}
		}()
		fn()
	}
	assertPanics("empty registry", func() { NewRegistry() })
	assertPanics("nil evaluator", func() { NewRegistry(nil) })
	assertPanics("duplicate kind", func() { NewRegistry(eval, eval) })
}

var _ Evaluator = (*SOCEvaluator)(nil)
