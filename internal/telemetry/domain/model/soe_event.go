package model

import (
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
)

// SOE kinds published on vpp.soe.events. Strings match platform/event/telemetry.
const (
	SOEKindDiscreteChange   = "discrete_change"
	SOEKindQualityBad       = "quality_bad"
	SOEKindQualityUncertain = "quality_uncertain"
	SOEKindStale            = "stale"
	SOEKindRecovery         = "recovery"
)

// DefaultMetricStaleAge is the gap after which the previous sample of a metric
// is no longer current health. Decision uses the same 90s default.
const DefaultMetricStaleAge = 90 * time.Second

// SOEEvent is one canonical fact about a metric: a discrete change, a quality
// fault, a stale observation, or a recovery. MetricID is a contract ID.
type SOEEvent struct {
	TenantID      string
	CUCode        string
	MetricID      string
	Kind          string
	Quality       QualityStatus
	Value         float64
	PreviousValue *float64
	ObservedAt    time.Time
}

// NewSOEEvent copies previous so later mutations of the caller's float cannot
// change an event already built.
func NewSOEEvent(tenantID, cuCode, metricID, kind string, quality QualityStatus, value float64, previous *float64, observedAt time.Time) *SOEEvent {
	return &SOEEvent{
		TenantID:      tenantID,
		CUCode:        cuCode,
		MetricID:      metricID,
		Kind:          kind,
		Quality:       quality,
		Value:         value,
		PreviousValue: copyFloat(previous),
		ObservedAt:    observedAt,
	}
}

func (e *SOEEvent) Validate() error {
	if e.TenantID == "" {
		return fmt.Errorf("domain: %w: soe event missing tenant_id", domain.ErrInvalidArgument)
	}
	if e.CUCode == "" {
		return fmt.Errorf("domain: %w: soe event missing cu_code", domain.ErrInvalidArgument)
	}
	if err := RequireNumericMetricID(e.MetricID); err != nil {
		return fmt.Errorf("domain: %w: soe event missing metric_id", domain.ErrInvalidArgument)
	}
	switch e.Kind {
	case SOEKindDiscreteChange, SOEKindQualityBad, SOEKindQualityUncertain, SOEKindStale, SOEKindRecovery:
	default:
		return fmt.Errorf("domain: %w: soe event invalid kind", domain.ErrInvalidArgument)
	}
	switch e.Quality {
	case QualityGood, QualityBad, QualityUncertain:
	default:
		return fmt.Errorf("domain: %w: soe event invalid quality", domain.ErrInvalidArgument)
	}
	if e.ObservedAt.IsZero() {
		return fmt.Errorf("domain: %w: soe event observed_at cannot be zero", domain.ErrInvalidArgument)
	}
	return nil
}

func copyFloat(v *float64) *float64 {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}
