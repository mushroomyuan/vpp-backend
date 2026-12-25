package command

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain/model"
	"github.com/mushroomyuan/vpp-backend/telemetry/domain/port"
)

const defaultCULockStripes = 256

// stripedMutex serializes snapshot Read-Modify-Write operations per CU within
// a single service instance, preventing concurrent ingests for the same CU
// from clobbering each other's metric updates or emitting duplicate SOEs.
type stripedMutex struct {
	stripes []sync.Mutex
}

func newStripedMutex(n int) *stripedMutex {
	if n <= 0 {
		n = defaultCULockStripes
	}
	return &stripedMutex{stripes: make([]sync.Mutex, n)}
}

func (m *stripedMutex) lock(tenantID, cuCode string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(tenantID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(cuCode))
	mu := &m.stripes[int(h.Sum32())%len(m.stripes)]
	mu.Lock()
	return mu.Unlock
}

// MetricInput is the application-layer DTO for a single metric reading.
// Using domain value types (MetricType, QualityStatus) is intentional:
// they carry no infrastructure coupling and are safe to expose here.
type MetricInput struct {
	MetricID string
	Value    float64
	Type     model.MetricType
	Quality  model.QualityStatus
}

// IngestTelemetry carries one push from a single CU: one timestamp, N metrics.
// One command = one CU push = one TelemetryRecord. Batch ingestion across
// multiple CUs is handled by the inbound adapter calling this handler in a loop.
type IngestTelemetry struct {
	TenantID  string
	CUCode    string
	Timestamp time.Time
	Metrics   []MetricInput
}

type IngestTelemetryResult struct {
	SOECount int
}

type IngestTelemetryHandler = decorator.CommandHandler[IngestTelemetry, *IngestTelemetryResult]

type ingestTelemetryHandler struct {
	telemetryRepo port.TelemetryRepository
	snapshotRepo  port.SnapshotRepository
	publisher     port.EventPublisher
	metrics       decorator.MetricsClient
	staleAge      time.Duration
	cuLocks       *stripedMutex
}

func (h ingestTelemetryHandler) lockCU(tenantID, cuCode string) func() {
	if h.cuLocks == nil {
		return func() {}
	}
	return h.cuLocks.lock(tenantID, cuCode)
}

func NewIngestTelemetryHandler(
	telemetryRepo port.TelemetryRepository,
	snapshotRepo port.SnapshotRepository,
	publisher port.EventPublisher,
	metricsClient decorator.MetricsClient,
	staleAge time.Duration,
	opts ...decorator.Option[IngestTelemetry, *IngestTelemetryResult],
) IngestTelemetryHandler {
	if telemetryRepo == nil {
		panic("NewIngestTelemetryHandler: telemetryRepo is required")
	}
	if snapshotRepo == nil {
		panic("NewIngestTelemetryHandler: snapshotRepo is required")
	}
	if publisher == nil {
		panic("NewIngestTelemetryHandler: publisher is required")
	}
	if staleAge <= 0 {
		staleAge = model.DefaultMetricStaleAge
	}
	return decorator.ApplyCommandDecorators[IngestTelemetry, *IngestTelemetryResult](
		ingestTelemetryHandler{
			telemetryRepo: telemetryRepo,
			snapshotRepo:  snapshotRepo,
			publisher:     publisher,
			metrics:       metricsClient,
			staleAge:      staleAge,
			cuLocks:       newStripedMutex(defaultCULockStripes),
		},
		metricsClient,
		opts...,
	)
}

func (h ingestTelemetryHandler) Handle(ctx context.Context, cmd IngestTelemetry) (*IngestTelemetryResult, error) {
	// Step 1: build and validate the domain record.
	metrics := make([]model.Metric, 0, len(cmd.Metrics))
	for _, m := range cmd.Metrics {
		metrics = append(metrics, model.NewMetricWithQuality(m.MetricID, m.Value, m.Type, m.Quality))
	}
	record, err := model.NewTelemetryRecord(cmd.TenantID, cmd.CUCode, cmd.Timestamp, metrics)
	if err != nil {
		return nil, fmt.Errorf("build telemetry record: %w", err)
	}

	// Step 2: persist to time-series store.
	// This is the hard gate: if TimescaleDB is unavailable the ingest must fail
	// so the caller can retry and the data is not silently lost.
	if err := h.telemetryRepo.SaveBatch(ctx, []*model.TelemetryRecord{record}); err != nil {
		return nil, fmt.Errorf("save telemetry record: %w", err)
	}

	// Step 3–4: serialize snapshot Find → Apply → Save per CU within this
	// instance so concurrent ingests for the same CU do not lose updates or
	// evaluate SOE transitions against a stale baseline.
	unlock := h.lockCU(cmd.TenantID, cmd.CUCode)
	snapshot, err := h.snapshotRepo.Find(ctx, cmd.TenantID, cmd.CUCode)
	if err != nil {
		if !errors.Is(err, domain.ErrSnapshotNotFound) {
			logging.Errorf(ctx, logrus.Fields{
				"component": "IngestTelemetry",
				"tenant_id": cmd.TenantID,
				"cu_code":   cmd.CUCode,
				"error":     err.Error(),
			}, "snapshot read failed — using empty baseline for this cycle")
			h.countMetric("snapshot", "read", "failure")
		}
		snapshot = model.NewSnapshot(cmd.TenantID, cmd.CUCode)
	}
	soeEvents := snapshot.Apply(record, h.staleAge)

	// Redis write failure does NOT abort the handler. The original record is
	// already durable in TimescaleDB. Returning an error would cause the
	// caller to retry, which would produce a duplicate SOE publish (the
	// Apply() above already calculated the events). Instead, we log at Error
	// level (triggering alert rules on Error-rate dashboards) and continue so
	// that SOE events are published and the caller receives a success response.
	if err := h.snapshotRepo.Save(ctx, snapshot); err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "IngestTelemetry",
			"tenant_id": cmd.TenantID,
			"cu_code":   cmd.CUCode,
			"error":     err.Error(),
		}, "snapshot write failed — snapshot stale until next successful ingest")
		h.countMetric("snapshot", "write", "failure")
	}
	unlock()

	// Step 5: publish SOE events (best-effort).
	// A publish failure must not roll back the already-persisted record or
	// snapshot; downstream consumers are eventually consistent. Synchronous
	// errors (marshal/context) are still logged and counted for observability.
	for _, event := range soeEvents {
		if err := h.publisher.PublishSOE(ctx, event); err != nil {
			logging.Errorf(ctx, logrus.Fields{
				"component": "IngestTelemetry",
				"tenant_id": event.TenantID,
				"cu_code":   event.CUCode,
				"metric_id": event.MetricID,
				"kind":      event.Kind,
				"error":     err.Error(),
			}, "SOE publish failed")
			h.countMetric("soe", "publish", "failure")
		}
	}

	return &IngestTelemetryResult{SOECount: len(soeEvents)}, nil
}

// countMetric is a nil-safe wrapper around the metrics client.
func (h ingestTelemetryHandler) countMetric(kind, action, status string) {
	if h.metrics != nil {
		h.metrics.Count(kind, action, status)
	}
}
