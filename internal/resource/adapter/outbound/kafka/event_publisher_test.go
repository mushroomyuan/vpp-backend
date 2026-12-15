package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

func TestPublisherWithoutBrokersIsDisabled(t *testing.T) {
	p := NewEventPublisher(Config{})

	if p.Enabled() {
		t.Fatal("a publisher without brokers must report Enabled()=false")
	}
	if err := p.Publish(context.Background(), port.ResourceEvent{EventType: "resource.cu.created", TenantID: "t1"}); !errors.Is(err, port.ErrPublisherDisabled) {
		t.Fatalf("Publish error=%v, want ErrPublisherDisabled", err)
	}
	if _, err := p.PublishBatch(context.Background(), []port.ResourceEvent{{EventType: "resource.cu.created", TenantID: "t1"}}); !errors.Is(err, port.ErrPublisherDisabled) {
		t.Fatalf("PublishBatch error=%v, want ErrPublisherDisabled", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestPublisherWithBrokersIsEnabled(t *testing.T) {
	p := NewEventPublisher(Config{Brokers: []string{"127.0.0.1:9092"}, Topic: "vpp.resource.events"})
	defer func() { _ = p.Close() }()

	if !p.Enabled() {
		t.Fatal("a publisher with brokers must report Enabled()=true")
	}
}

func TestPublishBatchRejectsInvalidEvents(t *testing.T) {
	p := NewEventPublisher(Config{Brokers: []string{"127.0.0.1:9092"}, Topic: "vpp.resource.events"})
	defer func() { _ = p.Close() }()

	outcomes, err := p.PublishBatch(context.Background(), []port.ResourceEvent{
		{EventType: "", TenantID: "t1"},                  // missing type
		{EventType: "resource.cu.created", TenantID: ""}, // missing tenant
	})
	if err != nil {
		t.Fatalf("locally rejected events must not fail the batch: %v", err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("expected 2 outcomes, got %d", len(outcomes))
	}
	for i, outcome := range outcomes {
		if !port.IsPermanent(outcome) {
			t.Fatalf("outcome %d = %v, want a permanent failure", i, outcome)
		}
	}
}

func TestPublishBatchRejectsUnmarshalablePayload(t *testing.T) {
	p := NewEventPublisher(Config{Brokers: []string{"127.0.0.1:9092"}, Topic: "vpp.resource.events"})
	defer func() { _ = p.Close() }()

	outcomes, err := p.PublishBatch(context.Background(), []port.ResourceEvent{{
		EventType: "resource.cu.created",
		TenantID:  "t1",
		Payload:   func() {}, // not JSON-marshallable
	}})
	if err != nil {
		t.Fatalf("PublishBatch: %v", err)
	}
	if len(outcomes) != 1 || !port.IsPermanent(outcomes[0]) {
		t.Fatalf("outcomes=%v, want one permanent failure", outcomes)
	}
}

func TestEncodeCarriesSubjectVersion(t *testing.T) {
	p := NewEventPublisher(Config{Topic: "vpp.resource.events"})

	msg, span, err := p.encode(context.Background(), port.ResourceEvent{
		EventType:  "resource.lifecycle.changed",
		TenantID:   "t1",
		ResourceID: "cu-1",
		Payload:    map[string]string{"status": "disabled"},
		Version:    7,
	})
	plattelemetry.EndSpan(span, nil)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var envelope platEvent.Envelope[json.RawMessage]
	if err := json.Unmarshal(msg.Value, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if envelope.Version != resEvent.VersionV1 {
		t.Fatalf("envelope version = %q, want %q (the shared contract)", envelope.Version, resEvent.VersionV1)
	}
	if envelope.SubjectVersion != 7 {
		t.Fatalf("subject_version = %d, want 7", envelope.SubjectVersion)
	}
	if envelope.EventType != "resource.lifecycle.changed" || envelope.TenantID != "t1" {
		t.Fatalf("envelope = %+v", envelope)
	}
	if string(msg.Key) != "t1:cu-1" {
		t.Fatalf("partition key = %q, want t1:cu-1", msg.Key)
	}
}

func TestPublishBatchRejectsOversizeEvent(t *testing.T) {
	p := NewEventPublisher(Config{Brokers: []string{"127.0.0.1:9092"}, Topic: "vpp.resource.events"})
	defer func() { _ = p.Close() }()

	outcomes, err := p.PublishBatch(context.Background(), []port.ResourceEvent{{
		EventType: "resource.import.completed",
		TenantID:  "t1",
		Payload:   strings.Repeat("x", p.maxMessageBytes+1),
	}})
	if err != nil {
		t.Fatalf("PublishBatch: %v", err)
	}
	if len(outcomes) != 1 || !port.IsPermanent(outcomes[0]) {
		t.Fatalf("outcomes=%v, want one permanent failure", outcomes)
	}
	if !strings.Contains(outcomes[0].Error(), "above the") {
		t.Fatalf("expected an oversize error, got %v", outcomes[0])
	}
}
