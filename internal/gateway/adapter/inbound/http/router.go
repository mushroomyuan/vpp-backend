package http

import (
	"github.com/gin-gonic/gin"

	"github.com/mushroomyuan/vpp-backend/gateway/application"
)

// RegisterRoutes mounts gateway HTTP endpoints.
// userAuth is applied only to mappings routes (human console → user JWT);
// externalAuth is applied only to external-system routes (EMS ingest → API key).
// Each trust domain authenticates with its own PEP.
func RegisterRoutes(r *gin.Engine, app application.Application, userAuth, externalAuth gin.HandlerFunc) {
	h := NewHandler(app)
	v1 := r.Group("/api/v1/tenants/:tenant_id")
	{
		external := v1.Group("")
		if externalAuth != nil {
			external.Use(externalAuth)
		}
		external.POST("/telemetry:ingest", h.IngestTelemetry)

		mappings := v1.Group("")
		if userAuth != nil {
			mappings.Use(userAuth)
		}
		mappings.POST("/mappings", h.CreateMapping)
		mappings.GET("/mappings", h.ListMappings)
		mappings.DELETE("/mappings/:id", h.DeleteMapping)
		mappings.PATCH("/mappings/:id/disable", h.DisableMapping)
	}
}
