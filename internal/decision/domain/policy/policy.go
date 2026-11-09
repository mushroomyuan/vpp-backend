// Package policy holds a decision policy and the scope it applies to.
// Policies describe when to act. They do not list CUs, metric bindings, or commands.
package policy

import (
	"fmt"
	"strings"
	"time"

	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

// Kind identifies the typed spec stored with a policy.
type Kind string

const (
	// KindSOCThreshold compares state of charge with a low and a high threshold.
	KindSOCThreshold Kind = "soc_threshold"
)

// Direction is one side of a threshold policy.
// Cooldown is tracked per direction so a charge does not suppress a later discharge.
type Direction string

const (
	DirectionCharge    Direction = "charge"
	DirectionDischarge Direction = "discharge"
)

// TargetScope is the site, asset, or CU a policy or objective applies to.
// Point is not a scope: the metric contract decides which binding is written.
type TargetScope struct {
	Type port.ScopeType
	ID   string
}

// Policy is one tenant-scoped decision policy.
// Cooldown zero means the caller supplies the process default. It does not disable cooldown.
type Policy struct {
	ID        string
	TenantID  string
	Name      string
	Kind      Kind
	Scope     TargetScope
	Enabled   bool
	Cooldown  time.Duration
	Version   int64
	Spec      Spec
	CreatedAt time.Time
	UpdatedAt time.Time
	CreatedBy string
	UpdatedBy string
}

// NewPolicyParams are the inputs for a new policy. Version starts at 1.
type NewPolicyParams struct {
	ID       string
	TenantID string
	Name     string
	Kind     Kind
	Scope    TargetScope
	Enabled  bool
	Cooldown time.Duration
	Spec     Spec
}

// NewPolicy trims identifiers, copies the spec, and validates the result.
func NewPolicy(params NewPolicyParams) (*Policy, error) {
	p := &Policy{
		ID:       strings.TrimSpace(params.ID),
		TenantID: strings.TrimSpace(params.TenantID),
		Name:     strings.TrimSpace(params.Name),
		Kind:     params.Kind,
		Scope: TargetScope{
			Type: params.Scope.Type,
			ID:   strings.TrimSpace(params.Scope.ID),
		},
		Enabled:  params.Enabled,
		Cooldown: params.Cooldown,
		Version:  1,
	}
	if params.Spec != nil {
		p.Spec = params.Spec.Clone()
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// Clone returns a deep copy. Repositories return clones so callers cannot
// mutate the stored spec.
func (p *Policy) Clone() *Policy {
	if p == nil {
		return nil
	}
	out := *p
	if p.Spec != nil {
		out.Spec = p.Spec.Clone()
	}
	return &out
}

// Validate checks the policy envelope and the spec required by its kind.
func (p *Policy) Validate() error {
	if p == nil {
		return fmt.Errorf("policy: policy is nil")
	}
	if p.ID == "" {
		return fmt.Errorf("policy: id is required")
	}
	if p.TenantID == "" {
		return fmt.Errorf("policy: tenant_id is required")
	}
	if p.Name == "" {
		return fmt.Errorf("policy: name is required")
	}
	if err := p.Scope.Validate(); err != nil {
		return err
	}
	if p.Cooldown < 0 {
		return fmt.Errorf("policy: cooldown must be zero or positive")
	}
	if p.Version <= 0 {
		return fmt.Errorf("policy: version must be positive")
	}
	if p.Spec == nil {
		return fmt.Errorf("policy: spec is required")
	}
	if p.Spec.Kind() != p.Kind {
		return fmt.Errorf("policy: spec kind %q does not match policy kind %q", p.Spec.Kind(), p.Kind)
	}
	return p.Spec.Validate()
}

// Validate accepts only a site, asset, or CU scope with an id.
func (s TargetScope) Validate() error {
	switch s.Type {
	case port.ScopeSite, port.ScopeAsset, port.ScopeCU:
	default:
		return fmt.Errorf("policy: scope type %q is not site, asset, or cu", s.Type)
	}
	if strings.TrimSpace(s.ID) == "" {
		return fmt.Errorf("policy: scope id is required")
	}
	return nil
}

// Validate accepts charge and discharge only.
func (d Direction) Validate() error {
	switch d {
	case DirectionCharge, DirectionDischarge:
		return nil
	default:
		return fmt.Errorf("policy: unknown direction %q", d)
	}
}
