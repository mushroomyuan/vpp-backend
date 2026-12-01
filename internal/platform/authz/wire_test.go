package authz

import (
	"context"
	"testing"
)

func testResolved(enabled, sync, register bool) Resolved {
	return Resolve(Options{
		Disabled:               !enabled,
		DisableRegisterCatalog: !register,
	}, ResolveParams{TrustProxyHeaders: true, ServiceName: "testsvc"})
}

func testCatalog() Catalog {
	return Catalog{
		Owner:   "default",
		Model:   "default/vpp-rbac",
		Service: "testsvc",
		Entries: []CatalogEntry{{Object: "resource:sites", Actions: []string{"read"}}},
	}
}

func TestWire_CheckerOnly(t *testing.T) {
	r := testResolved(true, true, false)
	r.Sync = false // snapshot/safety-net-only mode
	w, err := Wire(r, testCatalog(), "testsvc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Checker == nil {
		t.Fatal("checker must be built")
	}
	if w.Syncer != nil || w.Admin != nil {
		t.Fatalf("sync=false, register=false: syncer=%v admin=%v", w.Syncer, w.Admin)
	}
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWire_WithSync(t *testing.T) {
	w, err := Wire(testResolved(true, true, true), testCatalog(), "testsvc", nil)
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

func TestWire_RegisterWithoutSync(t *testing.T) {
	r := testResolved(true, true, true)
	r.Sync = false // register-only mode
	w, err := Wire(r, testCatalog(), "testsvc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Admin == nil {
		t.Fatal("register-only mode still needs the Casdoor admin client")
	}
	if w.Syncer != nil {
		t.Fatal("sync=false must not build a syncer")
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
