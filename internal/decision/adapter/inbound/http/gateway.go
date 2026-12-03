package httpgateway

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"

	decisionpb "github.com/mushroomyuan/vpp-backend/api/decision/proto/gen"
)

// Mount exposes DecisionService RPCs over HTTP using the in-process
// grpc-gateway bridge. /healthz stays on the Gin engine; unmatched paths go to
// the gateway. The bridge calls svc directly, so no gRPC port is served.
func Mount(ctx context.Context, r *gin.Engine, svc decisionpb.DecisionServiceServer) error {
	mux := runtime.NewServeMux()
	if err := decisionpb.RegisterDecisionServiceHandlerServer(ctx, mux, svc); err != nil {
		return err
	}
	// Gin marks NoRoute as 404 before the handler runs. The gateway writes a
	// success body without calling WriteHeader, which would keep that 404.
	// Error paths still call WriteHeader and replace this provisional 200.
	r.NoRoute(func(c *gin.Context) {
		c.Writer.WriteHeader(http.StatusOK)
		mux.ServeHTTP(c.Writer, c.Request)
	})
	return nil
}
