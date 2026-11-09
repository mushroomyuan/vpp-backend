package policy

import (
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/decision/domain/port"
)

// The per-kind scope precheck lives with the kind's evaluator in domain/evaluation,
// so enable precheck and the decision cycle resolve scope the same way.

// SOCScopeQueryFor is the ResolveScope request for a SOC objective.
// Enable precheck and plan execution both use it, so a revision check sees the same members.
func SOCScopeQueryFor(tenantID string, scope TargetScope) (port.ScopeQuery, error) {
	if err := scope.Validate(); err != nil {
		return port.ScopeQuery{}, err
	}
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return port.ScopeQuery{}, fmt.Errorf("policy: tenant_id is required")
	}
	return port.ScopeQuery{
		TenantID:  tenantID,
		ScopeType: scope.Type,
		ScopeID:   scope.ID,
		RequiredCapabilityIDs: []contracts.CapabilityID{
			contracts.CapabilityEnergyStorage,
		},
		RequiredMetrics: []port.MetricRequirement{
			{MetricID: contracts.MetricEnergyStorageStateOfCharge, Access: port.MetricAccessRead},
			{MetricID: contracts.MetricElectricalActivePowerSetpoint, Access: port.MetricAccessWrite},
		},
	}, nil
}
