package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"

	"github.com/mushroomyuan/vpp-backend/gateway/application/command"
	gatewaydomain "github.com/mushroomyuan/vpp-backend/gateway/domain"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

type stubDisableHandler struct {
	calls []command.DisableMappingByCUCode
	err   error
}

func (h *stubDisableHandler) Handle(_ context.Context, cmd command.DisableMappingByCUCode) (struct{}, error) {
	h.calls = append(h.calls, cmd)
	return struct{}{}, h.err
}

func TestIsInactiveStatus(t *testing.T) {
	t.Parallel()
	if !isInactiveStatus("disabled") || !isInactiveStatus("archived") {
		t.Fatal("want inactive true")
	}
	if isInactiveStatus("active") || isInactiveStatus("enabled") || isInactiveStatus("") {
		t.Fatal("want inactive false")
	}
}

func TestHandleMessage_ResourceDeleted(t *testing.T) {
	t.Parallel()
	h := &stubDisableHandler{}
	c := &LifecycleConsumer{handler: h}

	env := platEvent.Envelope[resEvent.ResourceDeletedPayload]{
		EventID: "e1", EventType: resEvent.TypeResourceDeleted, TenantID: "tenant-env",
		OccurredAt: time.Now(),
		Payload:    resEvent.ResourceDeletedPayload{ResourceID: "cu-99", TenantID: "tenant-payload"},
	}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(h.calls) != 1 || h.calls[0].TenantID != "tenant-env" || h.calls[0].CUCode != "cu-99" {
		t.Fatalf("calls = %+v", h.calls)
	}
}

func TestHandleMessage_ResourceDeleted_TenantFallback(t *testing.T) {
	t.Parallel()
	h := &stubDisableHandler{}
	c := &LifecycleConsumer{handler: h}

	env := platEvent.Envelope[resEvent.ResourceDeletedPayload]{
		EventType: resEvent.TypeResourceDeleted,
		Payload:   resEvent.ResourceDeletedPayload{ResourceID: "cu-1", TenantID: "from-payload"},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if h.calls[0].TenantID != "from-payload" {
		t.Fatalf("tenant = %q", h.calls[0].TenantID)
	}
}

func TestHandleMessage_LifecycleChanged(t *testing.T) {
	t.Parallel()

	t.Run("active skipped", func(t *testing.T) {
		t.Parallel()
		h := &stubDisableHandler{}
		c := &LifecycleConsumer{handler: h}
		env := platEvent.Envelope[resEvent.LifecycleChangedPayload]{
			EventType: resEvent.TypeLifecycleChanged, TenantID: "t",
			Payload: resEvent.LifecycleChangedPayload{ResourceID: "cu", Status: "active"},
		}
		body, _ := json.Marshal(env)
		if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
			t.Fatalf("class = %+v", class)
		}
		if len(h.calls) != 0 {
			t.Fatal("should skip active")
		}
	})

	t.Run("disabled triggers", func(t *testing.T) {
		t.Parallel()
		h := &stubDisableHandler{}
		c := &LifecycleConsumer{handler: h}
		env := platEvent.Envelope[resEvent.LifecycleChangedPayload]{
			EventType: resEvent.TypeLifecycleChanged, TenantID: "t",
			Payload: resEvent.LifecycleChangedPayload{ResourceID: "cu-2", Status: "disabled"},
		}
		body, _ := json.Marshal(env)
		if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
			t.Fatalf("class = %+v", class)
		}
		if len(h.calls) != 1 || h.calls[0].CUCode != "cu-2" {
			t.Fatalf("calls = %+v", h.calls)
		}
	})
}

func TestHandleMessage_SkipUnknownAndBadJSON(t *testing.T) {
	t.Parallel()
	h := &stubDisableHandler{}
	c := &LifecycleConsumer{handler: h}

	if class := c.handleMessage(context.Background(), kafka.Message{Value: []byte(`not-json`)}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	env := platEvent.Envelope[map[string]any]{
		EventType: "resource.created", TenantID: "t", Payload: map[string]any{},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(h.calls) != 0 {
		t.Fatal("unknown/bad should not call handler")
	}
}

type recordInvalidator struct {
	cus     []string
	points  []string
	tenants []string
}

func (r *recordInvalidator) InvalidateCU(tenantID, cuID string) {
	r.cus = append(r.cus, tenantID+"/"+cuID)
}

func (r *recordInvalidator) InvalidatePoint(tenantID, pointID string) {
	r.points = append(r.points, tenantID+"/"+pointID)
}

func (r *recordInvalidator) InvalidateTenant(tenantID string) {
	r.tenants = append(r.tenants, tenantID)
}

func TestHandleMessage_PointUpdatedInvalidatesCUAndDoesNotDisable(t *testing.T) {
	t.Parallel()
	h := &stubDisableHandler{}
	inv := &recordInvalidator{}
	c := &LifecycleConsumer{handler: h, bindings: inv}
	env := platEvent.Envelope[resEvent.PointUpdatedPayload]{
		EventType: resEvent.TypePointUpdated, TenantID: "tenant",
		Payload: resEvent.PointUpdatedPayload{PointID: "pt-1", CUID: "cu-1", MetricID: "m"},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(h.calls) != 0 {
		t.Fatal("point update must not disable a mapping")
	}
	if len(inv.cus) != 1 || inv.cus[0] != "tenant/cu-1" || len(inv.points) != 0 {
		t.Fatalf("invalidations cus=%v points=%v", inv.cus, inv.points)
	}
}

func TestHandleMessage_DeletedForwardsSubjectVersion(t *testing.T) {
	t.Parallel()
	handler := &stubDisableHandler{}
	c := &LifecycleConsumer{handler: handler, bindings: &recordInvalidator{}}
	env := platEvent.Envelope[resEvent.ResourceDeletedPayload]{
		EventType:      resEvent.TypeResourceDeleted,
		TenantID:       "tenant",
		SubjectVersion: 7,
		Payload:        resEvent.ResourceDeletedPayload{ResourceID: "cu-1", TenantID: "tenant"},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(handler.calls) != 1 {
		t.Fatalf("calls = %d", len(handler.calls))
	}
	if got := handler.calls[0]; got.ResourceVersion != 7 || got.CUCode != "cu-1" || got.TenantID != "tenant" {
		t.Fatalf("command = %+v", got)
	}
}

func TestHandleMessage_PointUpdatedWithoutCUUsesPointID(t *testing.T) {
	t.Parallel()
	inv := &recordInvalidator{}
	c := &LifecycleConsumer{handler: &stubDisableHandler{}, bindings: inv}
	env := platEvent.Envelope[resEvent.PointUpdatedPayload]{
		EventType: resEvent.TypePointUpdated,
		Payload:   resEvent.PointUpdatedPayload{PointID: "pt-9", TenantID: "from-payload"},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(inv.points) != 1 || inv.points[0] != "from-payload/pt-9" {
		t.Fatalf("points=%v", inv.points)
	}
}

func TestHandleMessage_ImportPointDropsTenant(t *testing.T) {
	t.Parallel()
	inv := &recordInvalidator{}
	c := &LifecycleConsumer{handler: &stubDisableHandler{}, bindings: inv}
	env := platEvent.Envelope[resEvent.ImportCompletedPayload]{
		EventType: resEvent.TypeImportCompleted, TenantID: "tenant",
		Payload: resEvent.ImportCompletedPayload{TargetType: "point"},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(inv.tenants) != 1 || inv.tenants[0] != "tenant" {
		t.Fatalf("tenants=%v", inv.tenants)
	}
}

func TestHandleMessage_HandlerError(t *testing.T) {
	t.Parallel()
	h := &stubDisableHandler{err: errors.New("disable failed")}
	c := &LifecycleConsumer{handler: h}
	env := platEvent.Envelope[resEvent.ResourceDeletedPayload]{
		EventType: resEvent.TypeResourceDeleted, TenantID: "t",
		Payload: resEvent.ResourceDeletedPayload{ResourceID: "cu"},
	}
	body, _ := json.Marshal(env)
	class := c.handleMessage(context.Background(), kafka.Message{Value: body})
	if class.Commit || class.Result != platkafka.ResultRetry {
		t.Fatalf("class = %+v, want retry without commit", class)
	}
}

func TestHandleMessage_HandlerErrorsClassified(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		err    error
		commit bool
		result string
	}{
		{
			name:   "missing mapping is already converged",
			err:    fmt.Errorf("disable mapping on lifecycle.changed: %w", gatewaydomain.ErrMappingNotFound),
			commit: true,
			result: platkafka.ResultOK,
		},
		{
			name:   "malformed command is poison",
			err:    fmt.Errorf("disable mapping: %w", command.ErrInvalidDisableMapping),
			commit: true,
			result: platkafka.ResultPoison,
		},
		{
			name:   "db failure retries",
			err:    errors.New("db down"),
			commit: false,
			result: platkafka.ResultRetry,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &LifecycleConsumer{handler: &stubDisableHandler{err: tc.err}}
			env := platEvent.Envelope[resEvent.ResourceDeletedPayload]{
				EventType: resEvent.TypeResourceDeleted,
				TenantID:  "t",
				Payload:   resEvent.ResourceDeletedPayload{ResourceID: "cu"},
			}
			body, _ := json.Marshal(env)
			class := c.handleMessage(context.Background(), kafka.Message{Value: body})
			if class.Commit != tc.commit || class.Result != tc.result {
				t.Fatalf("class = %+v, want commit=%v result=%s", class, tc.commit, tc.result)
			}
		})
	}
}
