package httpgateway

import "github.com/mushroomyuan/vpp-backend/platform/authz"

// AuthzCatalog is the dispatch-service permission inventory.
func AuthzCatalog(owner, model string) authz.Catalog {
	return authz.Catalog{
		Owner:   owner,
		Model:   model,
		Service: "dispatch",
		Entries: []authz.CatalogEntry{
			{Object: "dispatch:tasks", Actions: []string{"submit", authz.ActionRead, "cancel"}},
		},
	}
}
