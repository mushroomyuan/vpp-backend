package command

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type stubMetrics struct{}

func (stubMetrics) Count(kind, action, status string)             {}
func (stubMetrics) CountN(kind, action, status string, n float64) {}
func (stubMetrics) Observe(kind, action string, d time.Duration)  {}
func (stubMetrics) TrackInFlight(kind, action string) func()      { return func() {} }

// ── stub repositories ───────────────────────────────────────────────────────

type stubAssetRepo struct {
	existing map[string]bool // IDs treated as already present (idempotent replay)
	gotIDs   []string
	events   []port.ResourceEvent
}

func (s *stubAssetRepo) Create(ctx context.Context, a *model.Asset, events ...port.ResourceEvent) (*model.Asset, error) {
	return a, nil
}
func (s *stubAssetRepo) BatchCreate(ctx context.Context, assets []*model.Asset, events ...port.ResourceEvent) ([]string, error) {
	s.events = events
	var ids []string
	for _, a := range assets {
		s.gotIDs = append(s.gotIDs, a.ID)
		if !s.existing[a.ID] {
			ids = append(ids, a.ID)
		}
	}
	return ids, nil
}
func (s *stubAssetRepo) Update(ctx context.Context, a *model.Asset, events ...port.ResourceEvent) error {
	return nil
}
func (s *stubAssetRepo) FindByID(ctx context.Context, tenantID, id string) (*model.Asset, error) {
	return nil, errors.New("not found")
}
func (s *stubAssetRepo) List(ctx context.Context, f port.AssetFilter) (*port.PageResult[*model.Asset], error) {
	return nil, nil
}

type stubCURepo struct {
	gotIDs []string
}

func (s *stubCURepo) Create(ctx context.Context, cu *model.CU, events ...port.ResourceEvent) (*model.CU, error) {
	return cu, nil
}
func (s *stubCURepo) BatchCreate(ctx context.Context, cus []*model.CU, events ...port.ResourceEvent) ([]string, error) {
	var ids []string
	for _, cu := range cus {
		s.gotIDs = append(s.gotIDs, cu.ID)
		ids = append(ids, cu.ID)
	}
	return ids, nil
}
func (s *stubCURepo) Update(ctx context.Context, cu *model.CU, events ...port.ResourceEvent) error {
	return nil
}
func (s *stubCURepo) FindByID(ctx context.Context, tenantID, id string) (*model.CU, error) {
	return nil, errors.New("not found")
}
func (s *stubCURepo) List(ctx context.Context, f port.CUFilter) (*port.PageResult[*model.CU], error) {
	return nil, nil
}

type stubPointRepo struct{}

func (s *stubPointRepo) Create(ctx context.Context, p *model.Point, events ...port.ResourceEvent) (*model.Point, error) {
	return p, nil
}
func (s *stubPointRepo) BatchCreate(ctx context.Context, points []*model.Point, events ...port.ResourceEvent) ([]string, error) {
	ids := make([]string, 0, len(points))
	for _, p := range points {
		ids = append(ids, p.ID)
	}
	return ids, nil
}
func (s *stubPointRepo) Update(ctx context.Context, p *model.Point, events ...port.ResourceEvent) error {
	return nil
}
func (s *stubPointRepo) FindByID(ctx context.Context, tenantID, id string) (*model.Point, error) {
	return nil, errors.New("not found")
}
func (s *stubPointRepo) List(ctx context.Context, f port.PointFilter) (*port.PageResult[*model.Point], error) {
	return nil, nil
}
func (s *stubPointRepo) ListActiveByCUIDs(ctx context.Context, tenantID string, cuIDs []string) ([]*model.Point, error) {
	return nil, nil
}
func (s *stubPointRepo) SoftDelete(ctx context.Context, tenantID, id string, events ...port.ResourceEvent) error {
	return nil
}

// ── tests ───────────────────────────────────────────────────────────────────

func validCUImportItem(name string) CUImportItem {
	return CUImportItem{Name: name, Type: "gateway"}
}

func TestImportCUs_TooLarge(t *testing.T) {
	cuRepo := &stubCURepo{}
	h := NewImportCUsHandler(cuRepo, decorator.MetricsClient(stubMetrics{}))

	items := make([]CUImportItem, MaxImportItems+1)
	for i := range items {
		items[i] = validCUImportItem("cu")
	}
	_, err := h.Handle(context.Background(), ImportCUs{TenantID: "t", AssetID: "asset-1", Items: items})
	if !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("expected ErrImportTooLarge, got %v", err)
	}
	if len(cuRepo.gotIDs) != 0 {
		t.Fatalf("repo must not be called on oversized import")
	}
}

func TestImportCUs_ValidationAggregates(t *testing.T) {
	cuRepo := &stubCURepo{}
	h := NewImportCUsHandler(cuRepo, decorator.MetricsClient(stubMetrics{}))

	res, err := h.Handle(context.Background(), ImportCUs{
		TenantID: "t",
		AssetID:  "asset-1",
		Items:    []CUImportItem{validCUImportItem("ok"), validCUImportItem(""), {Name: "no-type"}},
	})
	if !errors.Is(err, ErrImportValidation) {
		t.Fatalf("expected ErrImportValidation, got %v", err)
	}
	if len(res.FailedItems) != 2 {
		t.Fatalf("expected 2 failed items, got %d", len(res.FailedItems))
	}
	if len(cuRepo.gotIDs) != 0 {
		t.Fatalf("repo must not be called when validation fails")
	}
}

func TestImportCUs_DefaultParentFromAssetID(t *testing.T) {
	cuRepo := &stubCURepo{}
	h := NewImportCUsHandler(cuRepo, decorator.MetricsClient(stubMetrics{}))

	res, err := h.Handle(context.Background(), ImportCUs{
		TenantID: "t",
		AssetID:  "asset-1",
		Items:    []CUImportItem{validCUImportItem("cu1")},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.CreatedIDs) != 1 {
		t.Fatalf("created=%d", len(res.CreatedIDs))
	}
}

func TestImportAssets_SuccessAndEvent(t *testing.T) {
	assetRepo := &stubAssetRepo{}
	h := NewImportAssetsHandler(assetRepo, decorator.MetricsClient(stubMetrics{}))

	res, err := h.Handle(context.Background(), ImportAssets{
		TenantID: "t",
		SiteID:   "site-1",
		Items:    []AssetImportItem{{Name: "a1"}, {Name: "a2"}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.CreatedIDs) != 2 || res.SkippedCount != 0 {
		t.Fatalf("created=%d skipped=%d", len(res.CreatedIDs), res.SkippedCount)
	}
	if len(assetRepo.events) != 1 {
		t.Fatalf("expected 1 import.completed event, got %d", len(assetRepo.events))
	}
}

func TestImportAssets_IdempotencyKeyDeterministicIDs(t *testing.T) {
	cmd := func() ImportAssets {
		return ImportAssets{
			TenantID:       "t",
			SiteID:         "site-1",
			IdempotencyKey: "import-2026-11-28",
			Items:          []AssetImportItem{{Name: "a1"}, {Name: "a2"}},
		}
	}

	// First run: nothing exists, all inserted.
	assetRepo := &stubAssetRepo{}
	h := NewImportAssetsHandler(assetRepo, decorator.MetricsClient(stubMetrics{}))
	res, err := h.Handle(context.Background(), cmd())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.CreatedIDs) != 2 || res.SkippedCount != 0 {
		t.Fatalf("first run: created=%d skipped=%d", len(res.CreatedIDs), res.SkippedCount)
	}
	firstIDs := append([]string(nil), assetRepo.gotIDs...)

	// Replay with the same key: IDs must be identical and all skipped.
	assetRepo.existing = map[string]bool{firstIDs[0]: true, firstIDs[1]: true}
	assetRepo.gotIDs = nil
	res, err = h.Handle(context.Background(), cmd())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.CreatedIDs) != 0 || res.SkippedCount != 2 {
		t.Fatalf("replay: created=%d skipped=%d", len(res.CreatedIDs), res.SkippedCount)
	}
	for i, id := range assetRepo.gotIDs {
		if id != firstIDs[i] {
			t.Fatalf("id %d not deterministic: %s vs %s", i, id, firstIDs[i])
		}
	}

	// A different key must derive different IDs.
	cmd2 := cmd()
	cmd2.IdempotencyKey = "other"
	assetRepo.gotIDs = nil
	if _, err := h.Handle(context.Background(), cmd2); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for i, id := range assetRepo.gotIDs {
		if id == firstIDs[i] {
			t.Fatalf("id %d identical across different keys", i)
		}
	}
}

func TestImportPoints_EmptyAndMissingScope(t *testing.T) {
	h := NewImportPointsHandler(&stubPointRepo{}, decorator.MetricsClient(stubMetrics{}))

	if _, err := h.Handle(context.Background(), ImportPoints{TenantID: "t"}); err == nil {
		t.Fatalf("expected error for empty items")
	}
	if _, err := h.Handle(context.Background(), ImportPoints{
		TenantID: "t",
		Items:    []PointImportItem{{MetricID: "soc", ExternalAddress: "soc"}},
	}); err == nil {
		t.Fatalf("expected error for missing asset_id")
	}
}
