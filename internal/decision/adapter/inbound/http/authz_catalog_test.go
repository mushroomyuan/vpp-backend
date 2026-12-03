package httpgateway

import "testing"

func TestAuthzCatalog(t *testing.T) {
	cat := AuthzCatalog("default", "default/vpp-rbac")
	if cat.Service != "decision" || len(cat.Entries) != 1 || cat.Entries[0].Object != "decision:policies" {
		t.Fatalf("catalog = %+v", cat)
	}
}
