package policy

import (
	"fmt"
	"math"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
)

// SOCThresholdSpec is the typed body of a SOC threshold policy.
// Powers are positive scope totals in canonical kW. The signed setpoint is
// chosen later, when a power objective is created.
type SOCThresholdSpec struct {
	MinSOC           float64
	MaxSOC           float64
	ChargePowerKW    float64
	DischargePowerKW float64
}

// Kind returns the policy kind this spec belongs to.
func (s *SOCThresholdSpec) Kind() Kind { return KindSOCThreshold }

// Clone returns a deep copy.
func (s *SOCThresholdSpec) Clone() Spec {
	if s == nil {
		return nil
	}
	copied := *s
	return &copied
}

// Validate checks the spec fields.
func (s *SOCThresholdSpec) Validate() error {
	if s == nil {
		return fmt.Errorf("policy: soc threshold spec is required")
	}
	minBound, maxBound := socBounds()
	if err := inSOCRange("min_soc", s.MinSOC, minBound, maxBound); err != nil {
		return err
	}
	if err := inSOCRange("max_soc", s.MaxSOC, minBound, maxBound); err != nil {
		return err
	}
	if s.MinSOC >= s.MaxSOC {
		return fmt.Errorf("policy: min_soc must be less than max_soc")
	}
	if err := positivePower("charge_power_kw", s.ChargePowerKW); err != nil {
		return err
	}
	return positivePower("discharge_power_kw", s.DischargePowerKW)
}

func socBounds() (float64, float64) {
	desc, ok := contracts.LookupMetric(contracts.MetricEnergyStorageStateOfCharge)
	if !ok || desc.MinValue == nil || desc.MaxValue == nil {
		return 0, 100
	}
	return *desc.MinValue, *desc.MaxValue
}

func inSOCRange(name string, value, minBound, maxBound float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Errorf("policy: %s must be finite", name)
	}
	if value < minBound || value > maxBound {
		return fmt.Errorf("policy: %s must be between %g and %g", name, minBound, maxBound)
	}
	return nil
}

func positivePower(name string, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return fmt.Errorf("policy: %s must be finite and positive", name)
	}
	return nil
}
