package httpgateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	dispatchpb "github.com/mushroomyuan/vpp-backend/api/dispatch/proto/gen"
)

type fakeDispatch struct {
	dispatchpb.UnimplementedDispatchServiceServer
	resp *dispatchpb.GetTaskResponse
	err  error
}

func (f *fakeDispatch) GetTask(context.Context, *dispatchpb.GetTaskRequest) (*dispatchpb.GetTaskResponse, error) {
	return f.resp, f.err
}

func TestHandler_GetTask(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterRoutes(r, &fakeDispatch{resp: &dispatchpb.GetTaskResponse{TaskID: "t1", Status: "running"}}, nil)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/tasks/t1", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHandler_NotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterRoutes(r, &fakeDispatch{err: status.Error(codes.NotFound, "task not found")}, nil)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tenants/default/tasks/nope", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code=%d", w.Code)
	}
}
