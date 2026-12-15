package worker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
)

type fakeMappings struct {
	mu         sync.Mutex
	tenants    []string
	byTenant   map[string][]*model.DeviceMapping
	tenantsErr error
	listErr    error
	disableErr error
	disabled   []string
}

func (f *fakeMappings) ListActiveTenants(context.Context) ([]string, error) {
	if f.tenantsErr != nil {
		return nil, f.tenantsErr
	}
	return f.tenants, nil
}

func (f *fakeMappings) List(_ context.Context, tenantID string) ([]*model.DeviceMapping, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.byTenant[tenantID], nil
}

func (f *fakeMappings) Disable(_ context.Context, _ string, id string) error {
	if f.disableErr != nil {
		return f.disableErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disabled = append(f.disabled, id)
	return nil
}

func (f *fakeMappings) DisableIfOlder(_ context.Context, _ string, id string, _ int64) error {
	return f.Disable(context.Background(), "", id)
}

func (f *fakeMappings) Create(context.Context, *model.DeviceMapping) error {
	return errors.New("not implemented")
}

func (f *fakeMappings) Delete(context.Context, string, string) error {
	return errors.New("not implemented")
}

func (f *fakeMappings) GetByExternalID(context.Context, string, string, string) (*model.DeviceMapping, error) {
	return nil, domain.ErrMappingNotFound
}

func (f *fakeMappings) GetByCUCode(context.Context, string, string) (*model.DeviceMapping, error) {
	return nil, domain.ErrMappingNotFound
}

type fakeCatalog struct {
	mu     sync.Mutex
	states map[string]port.CUState
	errs   map[string]error
	calls  []string
}

func (f *fakeCatalog) GetCUState(_ context.Context, _ string, cuID string) (port.CUState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cuID)
	if err := f.errs[cuID]; err != nil {
		return port.CUState{}, err
	}
	return f.states[cuID], nil
}

type stubMetrics struct {
	mu       sync.Mutex
	checked  int
	drift    int
	skipped  int
	duration time.Duration
	lastOK   time.Time
}

func (m *stubMetrics) Checked(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checked += n
}

func (m *stubMetrics) Drift(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drift += n
}

func (m *stubMetrics) Skipped(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skipped += n
}

func (m *stubMetrics) ObserveDuration(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.duration = d
}

func (m *stubMetrics) MarkSuccess(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastOK = at
}

func activeMapping(id, cu string) *model.DeviceMapping {
	return &model.DeviceMapping{ID: id, TenantID: "t1", CUCode: cu, Status: model.MappingStatusActive}
}

func newTestReconciler(t *testing.T, mappings *fakeMappings, catalog *fakeCatalog, cfg MappingReconcilerConfig) (*MappingReconciler, *stubMetrics) {
	t.Helper()
	metrics := &stubMetrics{}
	return NewMappingReconciler(mappings, catalog, cfg, metrics), metrics
}

func TestMappingReconcilerDisablesDrift(t *testing.T) {
	mappings := &fakeMappings{
		tenants: []string{"t1"},
		byTenant: map[string][]*model.DeviceMapping{
			"t1": {activeMapping("m1", "cu-active"), activeMapping("m2", "cu-missing"), activeMapping("m3", "cu-disabled")},
		},
	}
	catalog := &fakeCatalog{
		states: map[string]port.CUState{
			"cu-active":   {Exists: true, Active: true},
			"cu-missing":  {Exists: false},
			"cu-disabled": {Exists: true, Active: false},
		},
		errs: map[string]error{},
	}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{})

	relay.ReconcileOnce(context.Background())

	if len(mappings.disabled) != 2 {
		t.Fatalf("expected 2 mappings disabled, got %v", mappings.disabled)
	}
	if metrics.checked != 3 || metrics.drift != 2 || metrics.skipped != 0 {
		t.Fatalf("metrics checked=%d drift=%d skipped=%d", metrics.checked, metrics.drift, metrics.skipped)
	}
	if metrics.lastOK.IsZero() {
		t.Fatal("a sweep without skips must record success")
	}
}

func TestMappingReconcilerDryRunDoesNotWrite(t *testing.T) {
	mappings := &fakeMappings{
		tenants: []string{"t1"},
		byTenant: map[string][]*model.DeviceMapping{
			"t1": {activeMapping("m1", "cu-missing")},
		},
	}
	catalog := &fakeCatalog{states: map[string]port.CUState{"cu-missing": {}}}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{DryRun: true})

	relay.ReconcileOnce(context.Background())

	if len(mappings.disabled) != 0 {
		t.Fatalf("dry-run must not write, got %v", mappings.disabled)
	}
	if metrics.drift != 1 {
		t.Fatalf("dry-run must still report drift, got %d", metrics.drift)
	}
}

func TestMappingReconcilerSkipsTransientFailures(t *testing.T) {
	mappings := &fakeMappings{
		tenants: []string{"t1"},
		byTenant: map[string][]*model.DeviceMapping{
			"t1": {activeMapping("m1", "cu-unavailable"), activeMapping("m2", "cu-missing")},
		},
	}
	catalog := &fakeCatalog{
		states: map[string]port.CUState{"cu-missing": {}},
		errs:   map[string]error{"cu-unavailable": errors.New("unavailable")},
	}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{})

	relay.ReconcileOnce(context.Background())

	if len(mappings.disabled) != 1 || mappings.disabled[0] != "m2" {
		t.Fatalf("only the confirmed drift may be disabled, got %v", mappings.disabled)
	}
	if metrics.skipped != 1 {
		t.Fatalf("expected one skipped check, got %d", metrics.skipped)
	}
	if !metrics.lastOK.IsZero() {
		t.Fatal("a sweep with skips must not record success")
	}
}

func TestMappingReconcilerRotatesAcrossSweeps(t *testing.T) {
	all := []*model.DeviceMapping{
		activeMapping("m1", "cu-1"),
		activeMapping("m2", "cu-2"),
		activeMapping("m3", "cu-3"),
		activeMapping("m4", "cu-4"),
		activeMapping("m5", "cu-5"),
	}
	mappings := &fakeMappings{tenants: []string{"t1"}, byTenant: map[string][]*model.DeviceMapping{"t1": all}}
	catalog := &fakeCatalog{states: map[string]port.CUState{}}
	for _, m := range all {
		catalog.states[m.CUCode] = port.CUState{Exists: true, Active: true}
	}
	relay, _ := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{BatchSize: 2})

	relay.ReconcileOnce(context.Background())
	if len(catalog.calls) != 2 {
		t.Fatalf("first sweep should check 2, got %v", catalog.calls)
	}
	relay.ReconcileOnce(context.Background())
	relay.ReconcileOnce(context.Background())

	seen := map[string]bool{}
	for _, cu := range catalog.calls {
		seen[cu] = true
	}
	if len(seen) != 5 {
		t.Fatalf("three sweeps of 2 (batch capped by 5) must cover all CUs, got %v", seen)
	}
}

func TestMappingReconcilerListTenantsFailureIsSkipped(t *testing.T) {
	mappings := &fakeMappings{tenantsErr: errors.New("db down")}
	catalog := &fakeCatalog{states: map[string]port.CUState{}}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{})

	relay.ReconcileOnce(context.Background())

	if metrics.skipped != 1 || len(mappings.disabled) != 0 {
		t.Fatalf("tenants failure must only count a skip: skipped=%d disabled=%v", metrics.skipped, mappings.disabled)
	}
}

func TestMappingReconcilerDisableFailureCountsAsSkip(t *testing.T) {
	mappings := &fakeMappings{
		tenants:    []string{"t1"},
		byTenant:   map[string][]*model.DeviceMapping{"t1": {activeMapping("m1", "cu-missing")}},
		disableErr: errors.New("db down"),
	}
	catalog := &fakeCatalog{states: map[string]port.CUState{}}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{})

	relay.ReconcileOnce(context.Background())

	if metrics.drift != 1 || metrics.skipped != 1 {
		t.Fatalf("drift=%d skipped=%d", metrics.drift, metrics.skipped)
	}
	if !metrics.lastOK.IsZero() {
		t.Fatal("a failed write must not count as a successful sweep")
	}
}

func TestMappingReconcilerToleratesConcurrentRemoval(t *testing.T) {
	mappings := &fakeMappings{
		tenants:    []string{"t1"},
		byTenant:   map[string][]*model.DeviceMapping{"t1": {activeMapping("m1", "cu-missing")}},
		disableErr: domain.ErrMappingNotFound,
	}
	catalog := &fakeCatalog{states: map[string]port.CUState{}}
	relay, metrics := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{})

	relay.ReconcileOnce(context.Background())

	if metrics.drift != 1 || metrics.skipped != 0 {
		t.Fatalf("drift=%d skipped=%d", metrics.drift, metrics.skipped)
	}
	if metrics.lastOK.IsZero() {
		t.Fatal("a concurrently removed mapping must not poison the sweep")
	}
}

func TestMappingReconcilerStartStopsOnCancel(t *testing.T) {
	mappings := &fakeMappings{tenants: nil}
	catalog := &fakeCatalog{states: map[string]port.CUState{}}
	relay, _ := newTestReconciler(t, mappings, catalog, MappingReconcilerConfig{Interval: time.Hour})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		relay.Start(ctx)
		close(done)
	}()
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reconciler did not stop on context cancellation")
	}
}
