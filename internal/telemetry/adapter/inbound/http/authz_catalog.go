package httpgateway

import "github.com/mushroomyuan/vpp-backend/platform/authz"

// AuthzCatalog is the telemetry-service permission inventory.
func AuthzCatalog(owner, model string) authz.Catalog {
	return authz.Catalog{
		Owner:   owner,
		Model:   model,
		Service: "telemetry",
		Entries: []authz.CatalogEntry{
			{Object: "telemetry:telemetry", Actions: []string{authz.ActionRead}},
			{Object: "telemetry:snapshots", Actions: []string{authz.ActionRead}},
			{Object: "telemetry:aggregation", Actions: []string{authz.ActionRead}},
		},
	}
}
