package query

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain/model"
)

// validateKeySegment ensures tenantID / cuCode is non-empty and free of Redis
// key separators or glob wildcards that could alter SCAN patterns.
func validateKeySegment(val, field string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fmt.Errorf("%w: %s is required", domain.ErrInvalidArgument, field)
	}
	if trimmed != val || strings.ContainsAny(val, ":*?[]\\ \t\r\n") {
		return fmt.Errorf("%w: %s contains disallowed characters", domain.ErrInvalidArgument, field)
	}
	return nil
}

func validateStaleAge(age time.Duration) error {
	if age < 0 {
		return fmt.Errorf("%w: stale_age must be non-negative", domain.ErrInvalidArgument)
	}
	return nil
}

// defaultStaleAge is the deployment default for snapshot staleness checks.
// Snapshot reads use this when no StaleAge is provided.
const defaultStaleAge = 5 * time.Minute

// MetricStateView is one metric's current value, observation time, and quality.
type MetricStateView struct {
	MetricID   string
	Value      float64
	ObservedAt time.Time
	Quality    model.QualityStatus
}

// SnapshotView is the application-layer read model for a CU's real-time state.
// Stale is derived from UpdatedAt and the requested age. Per-metric freshness
// is ObservedAt; callers compare that themselves.
type SnapshotView struct {
	TenantID  string
	CUCode    string
	Metrics   []MetricStateView
	UpdatedAt time.Time
	Stale     bool
}

// snapshotToView converts a domain Snapshot to a SnapshotView.
// metricIDs, when non-empty, keeps only those metrics and preserves that order.
// Missing requested metrics are omitted. Pass staleAge == 0 to skip the CU staleness check.
func snapshotToView(s *model.Snapshot, metricIDs []string, staleAge time.Duration) *SnapshotView {
	return &SnapshotView{
		TenantID:  s.TenantID,
		CUCode:    s.CUCode,
		Metrics:   metricStates(s, metricIDs),
		UpdatedAt: s.UpdatedAt,
		Stale:     staleAge > 0 && s.IsStale(staleAge),
	}
}

func metricStates(s *model.Snapshot, metricIDs []string) []MetricStateView {
	ids := orderedMetricIDs(s.Metrics, metricIDs)
	out := make([]MetricStateView, 0, len(ids))
	for _, id := range ids {
		state := s.Metrics[id]
		out = append(out, MetricStateView{
			MetricID:   state.MetricID,
			Value:      state.Value,
			ObservedAt: state.ObservedAt,
			Quality:    state.Quality,
		})
	}
	return out
}

func orderedMetricIDs(metrics map[string]model.MetricState, filter []string) []string {
	if len(filter) == 0 {
		ids := make([]string, 0, len(metrics))
		for id := range metrics {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids
	}
	out := make([]string, 0, len(filter))
	seen := make(map[string]struct{}, len(filter))
	for _, id := range filter {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := metrics[id]; ok {
			out = append(out, id)
		}
	}
	return out
}
