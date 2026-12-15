package worker

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const (
	defaultReconcileInterval  = 5 * time.Minute
	defaultReconcileBatchSize = 200
)

// MappingReconciler repairs DeviceMappings that no longer agree with the
// resource catalog.
//
// Why it exists: the consumer path (Kafka -> DisableMappingByCUCode) is the fast
// path, and events can be lost or delayed. Mapping status is durable derived
// state, so without a convergence loop a lost event leaves a mapping active
// forever. This worker is that loop: it is independent of Kafka, uses the
// authoritative read API, and only ever disables — re-enabling stays an explicit
// operator action, consistent with the rest of the gateway.
//
// Safety rules:
//   - a CU that is absent or not active is drift -> disable the mapping;
//   - any read failure is a skip, never a disable, so a resource-service hiccup
//     cannot wipe out mappings;
//   - work is bounded per cycle and rotates across cycles, so a large tenant is
//     covered eventually instead of stalling the loop.
type MappingReconciler struct {
	mappings  port.MappingRepository
	catalog   port.CUStateReader
	metrics   Metrics
	interval  time.Duration
	batchSize int
	dryRun    bool

	// cursor remembers, per tenant, where the previous sweep stopped.
	cursor map[string]int
}

type MappingReconcilerConfig struct {
	// Interval between sweeps. Defaults to 5 minutes when zero.
	Interval time.Duration
	// BatchSize caps mappings checked per tenant per sweep. Defaults to 200.
	BatchSize int
	// DryRun only reports drift; it never writes. Use it for the first rollout.
	DryRun bool
}

func NewMappingReconciler(
	mappings port.MappingRepository,
	catalog port.CUStateReader,
	cfg MappingReconcilerConfig,
	metrics Metrics,
) *MappingReconciler {
	if mappings == nil {
		panic("NewMappingReconciler parameter mappings is nil")
	}
	if catalog == nil {
		panic("NewMappingReconciler parameter catalog is nil")
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = defaultReconcileInterval
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultReconcileBatchSize
	}
	if metrics == nil {
		metrics = noopMetrics{}
	}
	return &MappingReconciler{
		mappings:  mappings,
		catalog:   catalog,
		metrics:   metrics,
		interval:  interval,
		batchSize: batchSize,
		dryRun:    cfg.DryRun,
		cursor:    map[string]int{},
	}
}

// Start runs one sweep immediately, then one per interval until ctx is
// cancelled. It blocks, so launch it in a goroutine or an errgroup.
func (r *MappingReconciler) Start(ctx context.Context) {
	logging.Infof(ctx, logrus.Fields{
		"component":  "MappingReconciler",
		"interval":   r.interval.String(),
		"batch_size": r.batchSize,
		"dry_run":    r.dryRun,
	}, "mapping reconciler started")

	r.ReconcileOnce(ctx)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logging.Infof(ctx, logrus.Fields{"component": "MappingReconciler"}, "mapping reconciler stopped")
			return
		case <-ticker.C:
			r.ReconcileOnce(ctx)
		}
	}
}

// ReconcileOnce performs one sweep. It is exported for tests and for a future
// manual trigger.
func (r *MappingReconciler) ReconcileOnce(ctx context.Context) {
	started := time.Now()

	tenants, err := r.mappings.ListActiveTenants(ctx)
	if err != nil {
		r.metrics.Skipped(1)
		logging.Errorf(ctx, logrus.Fields{
			"component": "MappingReconciler",
			"error":     err.Error(),
		}, "mapping reconciler: list tenants failed")
		return
	}

	var checked, drift, skipped int
	var firstSkip error
	for _, tenant := range tenants {
		if ctx.Err() != nil {
			break
		}
		checkedTenant, driftTenant, skippedTenant, skipErr := r.reconcileTenant(ctx, tenant)
		checked += checkedTenant
		drift += driftTenant
		skipped += skippedTenant
		if skipErr != nil && firstSkip == nil {
			firstSkip = skipErr
		}
	}

	r.metrics.Checked(checked)
	r.metrics.Drift(drift)
	r.metrics.Skipped(skipped)
	r.metrics.ObserveDuration(time.Since(started))
	if skipped == 0 {
		r.metrics.MarkSuccess(time.Now())
	}

	fields := logrus.Fields{
		"component": "MappingReconciler",
		"tenants":   len(tenants),
		"checked":   checked,
		"drift":     drift,
		"skipped":   skipped,
		"dry_run":   r.dryRun,
	}
	if drift > 0 || skipped > 0 {
		if firstSkip != nil {
			fields["first_error"] = firstSkip.Error()
		}
		logging.Warnf(ctx, fields, "mapping reconciler: sweep finished with findings")
		return
	}
	logging.Infof(ctx, fields, "mapping reconciler: sweep finished")
}

// reconcileTenant checks one tenant's active mappings starting at the rotating
// cursor. It returns per-tenant counters plus the first error encountered.
func (r *MappingReconciler) reconcileTenant(ctx context.Context, tenant string) (checked, drift, skipped int, firstErr error) {
	all, err := r.mappings.List(ctx, tenant)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component": "MappingReconciler",
			"tenant_id": tenant,
			"error":     err.Error(),
		}, "mapping reconciler: list mappings failed")
		return 0, 0, 1, err
	}

	active := make([]*model.DeviceMapping, 0, len(all))
	for _, m := range all {
		if m.IsActive() {
			active = append(active, m)
		}
	}
	if len(active) == 0 {
		return 0, 0, 0, nil
	}

	// Deterministic order: List() is ordered by created_at, which shifts as
	// mappings are disabled. Sorting by ID keeps the rotation stable.
	sort.Slice(active, func(i, j int) bool { return active[i].ID < active[j].ID })

	startIdx := r.cursor[tenant] % len(active)
	limit := min(r.batchSize, len(active))
	for i := 0; i < limit; i++ {
		mapping := active[(startIdx+i)%len(active)]
		checked++
		state, err := r.catalog.GetCUState(ctx, tenant, mapping.CUCode)
		if err != nil {
			skipped++
			if firstErr == nil {
				firstErr = err
			}
			logging.Debugf(ctx, logrus.Fields{
				"component":  "MappingReconciler",
				"tenant_id":  tenant,
				"mapping_id": mapping.ID,
				"cu_code":    mapping.CUCode,
				"error":      err.Error(),
			}, "mapping reconciler: cu state unavailable, skipping")
			continue
		}
		if state.Exists && state.Active {
			continue
		}

		drift++
		if r.dryRun {
			logging.Warnf(ctx, logrus.Fields{
				"component":  "MappingReconciler",
				"tenant_id":  tenant,
				"mapping_id": mapping.ID,
				"cu_code":    mapping.CUCode,
				"exists":     state.Exists,
				"active":     state.Active,
			}, "mapping reconciler: dry-run, mapping would be disabled")
			continue
		}
		if err := r.mappings.Disable(ctx, tenant, mapping.ID); err != nil {
			if errors.Is(err, domain.ErrMappingNotFound) {
				// Deleted concurrently (manual API or another replica): the drift
				// is already gone, nothing to repair and nothing skipped.
				continue
			}
			skipped++
			if firstErr == nil {
				firstErr = err
			}
			logging.Errorf(ctx, logrus.Fields{
				"component":  "MappingReconciler",
				"tenant_id":  tenant,
				"mapping_id": mapping.ID,
				"error":      err.Error(),
			}, "mapping reconciler: disable mapping failed")
			continue
		}
		logging.Warnf(ctx, logrus.Fields{
			"component":  "MappingReconciler",
			"tenant_id":  tenant,
			"mapping_id": mapping.ID,
			"cu_code":    mapping.CUCode,
			"exists":     state.Exists,
			"active":     state.Active,
		}, "mapping reconciler: disabled mapping whose CU is missing or inactive")
	}

	r.cursor[tenant] = (startIdx + limit) % len(active)
	return checked, drift, skipped, firstErr
}
