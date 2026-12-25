package httpgateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"

	telemetrypb "github.com/mushroomyuan/vpp-backend/api/telemetry/proto/gen"
)

// Mount exposes the telemetry read RPCs over HTTP using the in-process
// grpc-gateway bridge. IngestTelemetry also carries an HTTP annotation, but it
// is a machine write path that must stay gRPC-only, so its path is shadowed.
func Mount(ctx context.Context, r *gin.Engine, svc telemetrypb.TelemetryServiceServer) error {
	mux := runtime.NewServeMux()
	if err := telemetrypb.RegisterTelemetryServiceHandlerServer(ctx, mux, svc); err != nil {
		return err
	}
	r.NoRoute(func(c *gin.Context) {
		if strings.HasSuffix(c.Request.URL.Path, ":ingest") {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		// Gin marks NoRoute as 404 before the handler runs. The gateway writes a
		// success body without calling WriteHeader, which would keep that 404.
		c.Writer.WriteHeader(http.StatusOK)
		mux.ServeHTTP(c.Writer, c.Request)
	})
	return nil
}
