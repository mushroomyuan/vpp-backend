package authz

import (
	"context"
	"testing"
)

func testResolved(enabled, register bool) Resolved {
	return Resolve(Options{
		RegisterCatalog: boolPtr(register),
	}, ResolveParams{AuthEnabled: enabled})
}

func testCatalog() Catalog {
	return Catalog{
		Owner:   "default",
		Model:   "default/vpp-rbac",
		Service: "testsvc",
		Entries: []CatalogEntry{{Object: "resource:sites", Actions: []string{ActionRead}}},
	}
}

func TestWire_CheckerOnly(t *testing.T) {
	r := testResolved(false, false)
	w, err := Wire(r, testCatalog(), "testsvc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Checker == nil {
		t.Fatal("checker must be built")
	}
	if w.Syncer != nil || w.Admin != nil {
		t.Fatalf("auth disabled: syncer=%v admin=%v", w.Syncer, w.Admin)
	}
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWire_WithSync(t *testing.T) {
	w, err := Wire(testResolved(true, true), testCatalog(), "testsvc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Checker == nil || w.Syncer == nil || w.Admin == nil {
		t.Fatalf("checker=%v syncer=%v admin=%v", w.Checker, w.Syncer, w.Admin)
	}
	if !w.RegisterCatalog {
		t.Fatal("RegisterCatalog flag must mirror Resolved")
	}
}

func TestWire_SyncWithRegisterDisabled(t *testing.T) {
	w, err := Wire(testResolved(true, false), testCatalog(), "testsvc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Checker == nil || w.Syncer == nil || w.Admin == nil {
		t.Fatalf("checker=%v syncer=%v admin=%v", w.Checker, w.Syncer, w.Admin)
	}
	if w.RegisterCatalog {
		t.Fatal("register-catalog=false must only clear registration, not the syncer")
	}
}

func TestWiring_StartRegistersCatalog(t *testing.T) {
	admin := newMemAdmin()
	w := &Wiring{
		Admin:           admin,
		Catalog:         testCatalog(),
		RegisterCatalog: true,
	}
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := admin.perms["catalog-resource-sites-read"]; !ok {
		t.Fatalf("catalog permission not registered: %v", admin.perms)
	}
}

func TestWiring_StartNil(t *testing.T) {
	var w *Wiring
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}
