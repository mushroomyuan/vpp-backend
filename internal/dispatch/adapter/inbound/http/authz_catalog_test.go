package httpgateway

import "testing"

func TestAuthzCatalog(t *testing.T) {
	cat := AuthzCatalog("default", "default/vpp-rbac")
	if cat.Service != "dispatch" || len(cat.Entries) != 1 {
		t.Fatalf("catalog = %+v", cat)
	}
	if e := cat.Entries[0]; e.Object != "dispatch:tasks" || len(e.Actions) != 1 || e.Actions[0] != "read" {
		t.Fatalf("entry = %+v", e)
	}
}

func TestCatalog(t *testing.T) {
	if got, act := Catalog("GET", "/api/tenants/t/tasks/t1"); got != "dispatch:tasks" || act != "read" {
		t.Fatalf("got (%q,%q)", got, act)
	}
	if _, act := Catalog("POST", "/api/tenants/t/tasks"); act != "" {
		t.Fatalf("POST must not map to a read action, got %q", act)
	}
}
