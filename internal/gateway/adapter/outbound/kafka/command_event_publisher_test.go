package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	segkafka "github.com/segmentio/kafka-go"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	platevent "github.com/mushroomyuan/vpp-backend/platform/event"
	gwevent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

func validCommandOutboxEvent() model.CommandOutboxEvent {
	return model.CommandOutboxEvent{
		ID: "018f6f42-3f6a-7c4a-b1f2-3f0b0d8f6a11", CommandID: "cmd-1", TenantID: "tenant",
		EventType: gwevent.TypeCommandCompleted, OccurredAt: time.Unix(1700000000, 123).UTC(),
		Payload: []byte(`{"tenant_id":"tenant","command_id":"cmd-1","cu_code":"cu-1","success":true}`),
	}
}

func TestCommandEventPublisherDisabled(t *testing.T) {
	publisher := NewCommandEventPublisher(CommandEventPublisherConfig{})
	if publisher.Enabled() {
		t.Fatal("publisher without brokers must be disabled")
	}
	if _, err := publisher.PublishBatch(context.Background(), []model.CommandOutboxEvent{validCommandOutboxEvent()}); !errors.Is(err, port.ErrCommandPublisherDisabled) {
		t.Fatalf("PublishBatch error=%v", err)
	}
	if err := publisher.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCommandEventPublisherUsesSynchronousAllAcksWriter(t *testing.T) {
	publisher := NewCommandEventPublisher(CommandEventPublisherConfig{Brokers: []string{"localhost:9092"}})
	defer func() {
		if err := publisher.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if publisher.writer.Async || publisher.writer.RequiredAcks != segkafka.RequireAll {
		t.Fatalf("async=%v acks=%v", publisher.writer.Async, publisher.writer.RequiredAcks)
	}
	if publisher.writer.BatchTimeout != commandRelayBatchTimeout || publisher.writer.MaxAttempts != commandPublishAttempts {
		t.Fatalf("batchTimeout=%v attempts=%d", publisher.writer.BatchTimeout, publisher.writer.MaxAttempts)
	}
}

func TestCommandEventPublisherEncodePreservesStoredEnvelope(t *testing.T) {
	publisher := NewCommandEventPublisher(CommandEventPublisherConfig{Brokers: []string{"localhost:9092"}})
	defer func() {
		if err := publisher.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	event := validCommandOutboxEvent()
	msg, span, err := publisher.encode(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}
	plattelemetry.EndSpan(span, nil)
	if string(msg.Key) != "tenant:cmd-1" {
		t.Fatalf("key=%q", msg.Key)
	}
	var envelope platevent.Envelope[json.RawMessage]
	if err := json.Unmarshal(msg.Value, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.EventID != event.ID || envelope.EventType != gwevent.TypeCommandCompleted || envelope.Version != gwevent.VersionV1 ||
		!envelope.OccurredAt.Equal(event.OccurredAt) || string(envelope.Payload) != string(event.Payload) {
		t.Fatalf("envelope=%+v payload=%s", envelope, envelope.Payload)
	}
	var payload gwevent.CommandCompletedPayload
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Success || payload.CUCode != "cu-1" {
		t.Fatalf("payload=%+v", payload)
	}
}

func TestCommandEventPublisherRejectsPermanentDataFailures(t *testing.T) {
	publisher := NewCommandEventPublisher(CommandEventPublisherConfig{Brokers: []string{"localhost:9092"}, MaxMessageBytes: 1})
	defer func() {
		if err := publisher.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	invalidJSON := validCommandOutboxEvent()
	invalidJSON.Payload = []byte(`{`)
	mismatch := validCommandOutboxEvent()
	mismatch.Payload = []byte(`{"tenant_id":"other","command_id":"cmd-1","cu_code":"cu-1","success":false,"error_code":"offline"}`)
	unknownType := validCommandOutboxEvent()
	unknownType.EventType = "command.unknown"
	oversize := validCommandOutboxEvent()

	outcomes, err := publisher.PublishBatch(context.Background(), []model.CommandOutboxEvent{invalidJSON, mismatch, unknownType, oversize})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 4 {
		t.Fatalf("outcomes=%d", len(outcomes))
	}
	for i, outcome := range outcomes {
		if !port.IsPermanentCommandPublishError(outcome) {
			t.Fatalf("outcome[%d]=%v, want permanent", i, outcome)
		}
	}
}

func TestClassifyCommandWriteResult(t *testing.T) {
	transient := errors.New("broker unavailable")
	if _, fatal := classifyCommandWriteResult(transient, []segkafka.Message{{}}); !errors.Is(fatal, transient) {
		t.Fatalf("fatal=%v", fatal)
	}
	writeErrors := segkafka.WriteErrors{nil, segkafka.MessageSizeTooLarge}
	outcomes, fatal := classifyCommandWriteResult(writeErrors, []segkafka.Message{{}, {}})
	if fatal != nil || len(outcomes) != 2 || outcomes[0] != nil || !port.IsPermanentCommandPublishError(outcomes[1]) {
		t.Fatalf("fatal=%v outcomes=%v", fatal, outcomes)
	}
}
