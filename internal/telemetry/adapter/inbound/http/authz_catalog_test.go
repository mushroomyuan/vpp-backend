package httpgateway

import "testing"

func TestAuthzCatalog(t *testing.T) {
	cat := AuthzCatalog("default", "default/vpp-rbac")
	if cat.Service != "telemetry" || len(cat.Entries) != 3 {
		t.Fatalf("catalog = %+v", cat)
	}
}

func TestCatalog(t *testing.T) {
	cases := []struct {
		path, obj string
	}{
		{"/api/tenants/t/cus/c1/telemetry", "telemetry:telemetry"},
		{"/api/tenants/t/cus/c1/snapshot", "telemetry:snapshots"},
		{"/api/tenants/t/snapshots:batch", "telemetry:snapshots"},
		{"/api/tenants/t/snapshots", "telemetry:snapshots"},
		{"/api/tenants/t/cus/c1/aggregation", "telemetry:aggregation"},
	}
	for _, tc := range cases {
		if got, _ := Catalog("GET", tc.path); got != tc.obj {
			t.Fatalf("%s: got %q want %q", tc.path, got, tc.obj)
		}
	}
	if _, act := Catalog("POST", "/api/tenants/t/cus/c1/telemetry"); act != "" {
		t.Fatalf("POST must not map to a read action, got %q", act)
	}
}
