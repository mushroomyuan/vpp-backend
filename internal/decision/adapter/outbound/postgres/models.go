package postgres

import (
	"time"

	"github.com/mushroomyuan/vpp-backend/decision/domain/policy"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

// PolicyModel is the decision_policies row. The typed spec body lives in the
// per-kind spec tables, loaded through the spec store registry.
type PolicyModel struct {
	ID         string     `gorm:"column:id;primaryKey;type:uuid"`
	TenantID   string     `gorm:"column:tenant_id;not null"`
	Name       string     `gorm:"column:name;not null"`
	Kind       string     `gorm:"column:kind;not null"`
	ScopeType  string     `gorm:"column:scope_type;not null"`
	ScopeID    string     `gorm:"column:scope_id;not null"`
	Enabled    bool       `gorm:"column:enabled;not null"`
	CooldownNs int64      `gorm:"column:cooldown_ns;not null"`
	Version    int64      `gorm:"column:version;not null"`
	CreatedBy  string     `gorm:"column:created_by;not null"`
	UpdatedBy  string     `gorm:"column:updated_by;not null"`
	CreatedAt  time.Time  `gorm:"column:created_at;not null"`
	UpdatedAt  time.Time  `gorm:"column:updated_at;not null"`
	DeletedAt  *time.Time `gorm:"column:deleted_at"`
	DeletedBy  *string    `gorm:"column:deleted_by"`
}

func (PolicyModel) TableName() string { return "decision_policies" }

func policyToModel(p *policy.Policy) PolicyModel {
	return PolicyModel{
		ID:         p.ID,
		TenantID:   p.TenantID,
		Name:       p.Name,
		Kind:       string(p.Kind),
		ScopeType:  string(p.Scope.Type),
		ScopeID:    p.Scope.ID,
		Enabled:    p.Enabled,
		CooldownNs: int64(p.Cooldown),
		Version:    p.Version,
		CreatedBy:  p.CreatedBy,
		UpdatedBy:  p.UpdatedBy,
		CreatedAt:  p.CreatedAt,
		UpdatedAt:  p.UpdatedAt,
	}
}

func modelsToPolicy(row PolicyModel, spec policy.Spec) (*policy.Policy, error) {
	p := &policy.Policy{
		ID:       row.ID,
		TenantID: row.TenantID,
		Name:     row.Name,
		Kind:     policy.Kind(row.Kind),
		Scope: policy.TargetScope{
			Type: port.ScopeType(row.ScopeType),
			ID:   row.ScopeID,
		},
		Enabled:   row.Enabled,
		Cooldown:  time.Duration(row.CooldownNs),
		Version:   row.Version,
		Spec:      spec,
		CreatedAt: row.CreatedAt.UTC(),
		UpdatedAt: row.UpdatedAt.UTC(),
		CreatedBy: row.CreatedBy,
		UpdatedBy: row.UpdatedBy,
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}
