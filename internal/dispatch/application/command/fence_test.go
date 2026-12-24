package command

import (
	"context"
	"testing"
	"time"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
)

// A rejected retry does not prove an older in-flight attempt did not accept the
// command. If gateway's abandon fence reports the command active, dispatch must
// keep the task running and proceed from the canonical accepted state.
func TestRejectedAttemptWithOlderAcceptedRequestDoesNotFailTask(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{
		status:  appport.GatewayRejected,
		message: "mapping disabled",
		abandonStatus: &appport.GatewayCommandStatus{
			State: appport.GatewayCommandExecuting,
		},
	}
	pub := &stubPublisher{}
	h := submitTaskHandler{
		helper:                testHelper(repo, gw, pub),
		validator:             service.NewValidator(),
		defaultCommandTimeout: time.Second,
		defaultMaxRetries:     1,
	}

	res, err := h.Handle(context.Background(), sampleSubmit("ten", "ctrl", ""))
	if err != nil {
		t.Fatal(err)
	}
	task := repo.get(res.TaskID)
	if task.Status != model.TaskStatusRunning || pub.failed != 0 {
		t.Fatalf("task must not be failed while older request may be accepted: status=%s failedPub=%d", task.Status, pub.failed)
	}
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending {
		t.Fatalf("canonical gateway executing state must move command to sending, got %s", cmd.Status)
	}
	if gw.abandonCalls != 1 {
		t.Fatalf("abandonCalls=%d, want 1", gw.abandonCalls)
	}
}
