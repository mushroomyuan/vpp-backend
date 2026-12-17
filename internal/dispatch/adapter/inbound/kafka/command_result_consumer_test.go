package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"

	"github.com/mushroomyuan/vpp-backend/dispatch/application/command"
	dispatchdomain "github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	gwEvent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

type stubResultHandler struct {
	calls []command.HandleCommandResult
	err   error
}

func (h *stubResultHandler) Handle(_ context.Context, cmd command.HandleCommandResult) (any, error) {
	h.calls = append(h.calls, cmd)
	return nil, h.err
}

func TestHandleMessage_CommandCompleted(t *testing.T) {
	t.Parallel()
	h := &stubResultHandler{}
	c := &CommandResultConsumer{handler: h}
	ack := time.Unix(100, 0).UTC()
	env := platEvent.Envelope[gwEvent.CommandCompletedPayload]{
		EventType: gwEvent.TypeCommandCompleted, TenantID: "ten",
		OccurredAt: time.Now(),
		Payload: gwEvent.CommandCompletedPayload{
			CommandID: "cmd-1", Success: true, AckAt: &ack,
		},
	}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(h.calls) != 1 || h.calls[0].CommandID != "cmd-1" || !h.calls[0].Result.Success {
		t.Fatalf("%+v", h.calls)
	}
}

func TestHandleMessage_UnknownAndBadJSON(t *testing.T) {
	t.Parallel()
	h := &stubResultHandler{}
	c := &CommandResultConsumer{handler: h}

	class := c.handleMessage(context.Background(), kafka.Message{Value: []byte(`not-json`)})
	if !class.Commit || class.Result != platkafka.ResultPoison || class.Reason != platkafka.ReasonDecode {
		t.Fatalf("class = %+v, want committed poison/decode", class)
	}

	env := platEvent.Envelope[map[string]any]{
		EventType: "other.event", Payload: map[string]any{},
	}
	body, _ := json.Marshal(env)
	if class := c.handleMessage(context.Background(), kafka.Message{Value: body}); !class.Commit {
		t.Fatalf("class = %+v", class)
	}
	if len(h.calls) != 0 {
		t.Fatal("unknown should not call handler")
	}
}

func TestHandleMessage_HandlerError(t *testing.T) {
	t.Parallel()
	h := &stubResultHandler{err: errors.New("boom")}
	c := &CommandResultConsumer{handler: h}
	env := platEvent.Envelope[gwEvent.CommandCompletedPayload]{
		EventType: gwEvent.TypeCommandCompleted,
		Payload:   gwEvent.CommandCompletedPayload{CommandID: "c", Success: false},
	}
	body, _ := json.Marshal(env)
	class := c.handleMessage(context.Background(), kafka.Message{Value: body})
	if class.Commit || class.Result != platkafka.ResultRetry {
		t.Fatalf("class = %+v, want retry without commit", class)
	}
}

func TestHandleMessage_PermanentHandlerErrorsCommitPoison(t *testing.T) {
	t.Parallel()

	for _, handlerErr := range []error{
		dispatchdomain.ErrTaskNotFound,
		fmt.Errorf("wrap: %w", dispatchdomain.ErrCommandNotFound),
		fmt.Errorf("wrap: %w", command.ErrInvalidCommandResult),
		fmt.Errorf("wrap: %w", model.ErrInvalidTransition),
	} {
		c := &CommandResultConsumer{handler: &stubResultHandler{err: handlerErr}}
		env := platEvent.Envelope[gwEvent.CommandCompletedPayload]{
			EventType: gwEvent.TypeCommandCompleted,
			Payload:   gwEvent.CommandCompletedPayload{CommandID: "c", Success: true},
		}
		body, _ := json.Marshal(env)
		class := c.handleMessage(context.Background(), kafka.Message{Value: body})
		if !class.Commit || class.Result != platkafka.ResultPoison {
			t.Fatalf("%v: class = %+v, want committed poison", handlerErr, class)
		}
	}
}
