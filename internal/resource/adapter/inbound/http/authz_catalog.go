package httpgateway

import "github.com/mushroomyuan/vpp-backend/platform/authz"

// AuthzCatalog is the resource-service permission inventory (§7.1).
// Actions match what actionOf / resourceOf can emit for each obj.
func AuthzCatalog(owner, model string) authz.Catalog {
	return authz.Catalog{
		Owner:   owner,
		Model:   model,
		Service: "resource",
		Entries: []authz.CatalogEntry{
			{Object: "resource:sites", Actions: []string{authz.ActionRead, "write"}},
			{Object: "resource:assets", Actions: []string{authz.ActionRead, "write", "delete"}},
			{Object: "resource:cus", Actions: []string{authz.ActionRead, "write"}},
			{Object: "resource:points", Actions: []string{authz.ActionRead, "write", "delete"}},
			{Object: "resource:tree", Actions: []string{authz.ActionRead, "write", "change-lifecycle"}},
		},
	}
}
