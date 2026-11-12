// Package evaluation turns a policy and a decision context into an objective.
// It does not allocate commands or call Dispatch.
package evaluation

import (
	"context"
	"fmt"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

// Evaluator is the per-kind evaluation plugin. It declares everything the
// decision cycle must collect for its kind — the ResolveScope precheck query
// and the telemetry metrics — and turns the policy plus context into an outcome.
type Evaluator interface {
	// Kind is the policy kind this evaluator handles.
	Kind() policy.Kind
	// ScopeQuery builds the ResolveScope request for a policy of this kind.
	// Enable precheck and the decision cycle both use it.
	ScopeQuery(p *policy.Policy) (port.ScopeQuery, error)
	// Metrics lists the telemetry metrics CollectBatch must fetch for this kind.
	Metrics() []contracts.MetricID
	// Evaluate returns one enabled policy's result: the generic Outcome plus
	// any kind-specific firing metadata the result type carries.
	Evaluate(ctx context.Context, in Input) (Result, error)
}

// Registry dispatches evaluation by policy kind. Kinds without a registered
// evaluator are reported as errors; they are not silently skipped.
type Registry struct {
	evaluators map[policy.Kind]Evaluator
}

// NewRegistry builds a registry from one evaluator per kind. It panics on
// nil evaluators, duplicate kinds, or an empty registry.
func NewRegistry(evaluators ...Evaluator) *Registry {
	if len(evaluators) == 0 {
		panic("evaluation.NewRegistry: at least one evaluator is required")
	}
	r := &Registry{evaluators: make(map[policy.Kind]Evaluator, len(evaluators))}
	for _, e := range evaluators {
		if e == nil {
			panic("evaluation.NewRegistry: evaluator must not be nil")
		}
		if _, dup := r.evaluators[e.Kind()]; dup {
			panic(fmt.Sprintf("evaluation.NewRegistry: duplicate evaluator for kind %q", e.Kind()))
		}
		r.evaluators[e.Kind()] = e
	}
	return r
}

// Evaluate dispatches to the evaluator registered for the policy kind.
func (r *Registry) Evaluate(ctx context.Context, in Input) (Result, error) {
	if r == nil {
		return nil, fmt.Errorf("evaluation: registry is nil")
	}
	if in.Policy == nil {
		return nil, fmt.Errorf("evaluation: policy is required")
	}
	e, ok := r.evaluators[in.Policy.Kind]
	if !ok {
		return nil, fmt.Errorf("evaluation: no evaluator registered for kind %q", in.Policy.Kind)
	}
	return e.Evaluate(ctx, in)
}

// ScopeQuery returns the ResolveScope precheck query for the policy kind.
func (r *Registry) ScopeQuery(p *policy.Policy) (port.ScopeQuery, error) {
	if r == nil {
		return port.ScopeQuery{}, fmt.Errorf("evaluation: registry is nil")
	}
	if p == nil {
		return port.ScopeQuery{}, fmt.Errorf("evaluation: policy is required")
	}
	e, ok := r.evaluators[p.Kind]
	if !ok {
		return port.ScopeQuery{}, fmt.Errorf("evaluation: no evaluator registered for kind %q", p.Kind)
	}
	return e.ScopeQuery(p)
}

// Metrics returns the telemetry metrics collected for the kind.
func (r *Registry) Metrics(kind policy.Kind) ([]contracts.MetricID, error) {
	if r == nil {
		return nil, fmt.Errorf("evaluation: registry is nil")
	}
	e, ok := r.evaluators[kind]
	if !ok {
		return nil, fmt.Errorf("evaluation: no evaluator registered for kind %q", kind)
	}
	return e.Metrics(), nil
}
