package model

import (
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
)

// AggFunction specifies which statistical function to compute over a time window.
type AggFunction string

const (
	AggAvg   AggFunction = "AVG"
	AggMax   AggFunction = "MAX"
	AggMin   AggFunction = "MIN"
	AggSum   AggFunction = "SUM"   // useful for energy (kWh) accumulation
	AggCount AggFunction = "COUNT" // useful for discrete state transition counts
	AggLast  AggFunction = "LAST"  // most recent sample in the window
)

// AggregationQuery is the value object for requesting downsampled time-series data.
// It is distinct from QueryCondition (raw records): the Step and Functions fields
// express the downsampling policy, which a TSDB (e.g. TimescaleDB continuous
// aggregates, InfluxDB FLUX) can push down natively.
type AggregationQuery struct {
	TenantID  string
	CUCode    string
	MetricID  string
	StartTime time.Time
	EndTime   time.Time
	// Step is the downsampling window size, e.g. time.Minute, 15*time.Minute.
	Step      time.Duration
	Functions []AggFunction
}

// IsValid reports whether f is a recognized aggregation function.
func (f AggFunction) IsValid() bool {
	switch f {
	case AggAvg, AggMax, AggMin, AggSum, AggCount, AggLast:
		return true
	default:
		return false
	}
}

func (q AggregationQuery) Validate() error {
	if q.TenantID == "" || q.CUCode == "" {
		return fmt.Errorf("domain: %w: aggregation query must specify tenant_id and cu_code", domain.ErrInvalidArgument)
	}
	if err := RequireNumericMetricID(q.MetricID); err != nil {
		return err
	}
	if q.StartTime.IsZero() || q.EndTime.IsZero() {
		return fmt.Errorf("domain: %w: aggregation query time range cannot be zero", domain.ErrInvalidArgument)
	}
	if q.StartTime.After(q.EndTime) {
		return fmt.Errorf("domain: %w: start_time cannot be after end_time", domain.ErrInvalidArgument)
	}
	if q.Step < time.Second {
		return fmt.Errorf("domain: %w: aggregation step must be at least 1s", domain.ErrInvalidArgument)
	}
	if len(q.Functions) == 0 {
		return fmt.Errorf("domain: %w: aggregation query must specify at least one function", domain.ErrInvalidArgument)
	}
	for _, fn := range q.Functions {
		if !fn.IsValid() {
			return fmt.Errorf("domain: %w: unsupported aggregation function %q", domain.ErrInvalidArgument, fn)
		}
	}
	return nil
}

// AggregatedPoint holds the result of applying one or more AggFunctions over a
// single Step-sized window. Fields are nil when the corresponding function was
// not requested or when the window contained no samples.
type AggregatedPoint struct {
	CUCode    string
	MetricID  string
	StartTime time.Time
	EndTime   time.Time
	Avg       *float64
	Max       *float64
	Min       *float64
	Sum       *float64
	Count     *int64
	Last      *float64
}
