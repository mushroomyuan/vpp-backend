package httpgateway

import (
	"github.com/gin-gonic/gin"

	dispatchpb "github.com/mushroomyuan/vpp-backend/api/dispatch/proto/gen"
)

// RegisterRoutes mounts the dispatch HTTP read API. Only reads are exposed to
// users; SubmitTask/CancelTask stay gRPC-only (east-west service calls).
func RegisterRoutes(r *gin.Engine, svc dispatchpb.DispatchServiceServer, userAuth gin.HandlerFunc) {
	h := NewHandler(svc)
	read := r.Group("/api/tenants/:tenant_id")
	if userAuth != nil {
		read.Use(userAuth)
	}
	read.GET("/tasks/:task_id", h.GetTask)
}
