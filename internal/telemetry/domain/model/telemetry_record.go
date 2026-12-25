package model

import (
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
)

// TelemetryRecord is the primary ingestion unit: one batch of metric readings
// from a single CU at a single point in time.
type TelemetryRecord struct {
	TenantID  string
	CUCode    string
	Timestamp time.Time
	Metrics   []Metric
}

// NewTelemetryRecord creates a validated TelemetryRecord.
func NewTelemetryRecord(tenantID, cuCode string, ts time.Time, metrics []Metric) (*TelemetryRecord, error) {
	r := &TelemetryRecord{
		TenantID:  tenantID,
		CUCode:    cuCode,
		Timestamp: ts,
		Metrics:   metrics,
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return r, nil
}

func (t *TelemetryRecord) Validate() error {
	if t.TenantID == "" {
		return fmt.Errorf("domain: %w: missing tenant_id", domain.ErrInvalidArgument)
	}
	if t.CUCode == "" {
		return fmt.Errorf("domain: %w: missing cu_code", domain.ErrInvalidArgument)
	}
	if t.Timestamp.IsZero() {
		return fmt.Errorf("domain: %w: timestamp cannot be zero", domain.ErrInvalidArgument)
	}
	if len(t.Metrics) == 0 {
		return fmt.Errorf("domain: %w: telemetry record must contain at least one metric", domain.ErrInvalidArgument)
	}
	for _, m := range t.Metrics {
		if err := m.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// MetricByID returns the first metric with the given canonical metric ID, or nil.
func (t *TelemetryRecord) MetricByID(metricID string) *Metric {
	for i := range t.Metrics {
		if t.Metrics[i].MetricID == metricID {
			return &t.Metrics[i]
		}
	}
	return nil
}

// GoodMetrics returns only the metrics with QualityGood status.
func (t *TelemetryRecord) GoodMetrics() []Metric {
	result := make([]Metric, 0, len(t.Metrics))
	for _, m := range t.Metrics {
		if m.IsGood() {
			result = append(result, m)
		}
	}
	return result
}
