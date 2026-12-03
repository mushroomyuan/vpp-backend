package httpgateway

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	dispatchpb "github.com/mushroomyuan/vpp-backend/api/dispatch/proto/gen"
)

// Handler exposes the dispatch read API to the management console over HTTP.
type Handler struct {
	svc dispatchpb.DispatchServiceServer
}

// NewHandler binds the HTTP read handler to the dispatch service implementation.
func NewHandler(svc dispatchpb.DispatchServiceServer) *Handler {
	return &Handler{svc: svc}
}

// GetTask returns one dispatch task snapshot.
func (h *Handler) GetTask(c *gin.Context) {
	resp, err := h.svc.GetTask(c.Request.Context(), &dispatchpb.GetTaskRequest{
		TenantID: c.Param("tenant_id"),
		TaskID:   c.Param("task_id"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	raw, err := protojson.Marshal(resp)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "encode response"})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

func writeError(c *gin.Context, err error) {
	st := status.Convert(err)
	switch st.Code() {
	case codes.NotFound:
		c.JSON(http.StatusNotFound, gin.H{"error": st.Message()})
	case codes.InvalidArgument:
		c.JSON(http.StatusBadRequest, gin.H{"error": st.Message()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
	}
}
