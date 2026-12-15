package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	kafkago "github.com/segmentio/kafka-go"

	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// TestPublishBatchAgainstRealBroker is an opt-in end-to-end check of the
// synchronous, acknowledged publish path. It is skipped unless
// KAFKA_SMOKE_BROKERS is set, e.g.
//
//	KAFKA_SMOKE_BROKERS=127.0.0.1:9092 go test ./adapter/outbound/kafka/ -run RealBroker -v
//
// It creates a throwaway topic, publishes two events, and reads them back
// through a consumer group: PublishBatch must only report success for events the
// broker actually stored, with the documented partition key and envelope.
func TestPublishBatchAgainstRealBroker(t *testing.T) {
	brokers := os.Getenv("KAFKA_SMOKE_BROKERS")
	if brokers == "" {
		t.Skip("set KAFKA_SMOKE_BROKERS to run against a real broker")
	}
	topic := fmt.Sprintf("vpp.resource.events.smoke.%d", time.Now().UnixNano())

	// Topics are pre-created in every real deployment. Auto-creation is
	// asynchronous, so a topic created implicitly by the first metadata request
	// can still be leader-less and fail the first produce; create it explicitly
	// and wait for a leader before publishing.
	conn, err := kafkago.Dial("tcp", brokers)
	if err != nil {
		t.Fatalf("dial broker: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.CreateTopics(kafkago.TopicConfig{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	t.Cleanup(func() {
		cleanupConn, err := kafkago.Dial("tcp", brokers)
		if err != nil {
			return
		}
		defer func() { _ = cleanupConn.Close() }()
		_ = cleanupConn.DeleteTopics(topic)
	})
	if err := waitForLeader(conn, topic); err != nil {
		t.Fatalf("wait for topic leader: %v", err)
	}

	pub := NewEventPublisher(Config{Brokers: []string{brokers}, Topic: topic})
	defer func() { _ = pub.Close() }()
	if !pub.Enabled() {
		t.Fatal("publisher with brokers must be enabled")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	outcomes, err := pub.PublishBatch(ctx, []port.ResourceEvent{
		{EventType: "resource.cu.updated", TenantID: "tenant-smoke", ResourceID: "cu-1", Payload: map[string]string{"cu_id": "cu-1"}},
		{EventType: "resource.deleted", TenantID: "tenant-smoke", ResourceID: "cu-2", Payload: map[string]string{"resource_id": "cu-2"}},
	})
	if err != nil {
		t.Fatalf("PublishBatch: %v", err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("expected 2 outcomes, got %d", len(outcomes))
	}
	for i, outcome := range outcomes {
		if outcome != nil {
			t.Fatalf("outcome %d must be nil after broker ack, got %v", i, outcome)
		}
	}

	reader := kafkago.NewReader(kafkago.ReaderConfig{
		Brokers:     []string{brokers},
		Topic:       topic,
		GroupID:     fmt.Sprintf("smoke-%d", time.Now().UnixNano()),
		StartOffset: kafkago.FirstOffset,
		MinBytes:    1,
		MaxBytes:    1 << 20,
	})
	defer func() { _ = reader.Close() }()

	wantKey := map[string]string{
		"resource.cu.updated": "tenant-smoke:cu-1",
		"resource.deleted":    "tenant-smoke:cu-2",
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		msg, err := reader.ReadMessage(ctx)
		if err != nil {
			t.Fatalf("read message (%d seen): %v", len(seen), err)
		}
		var envelope platEvent.Envelope[json.RawMessage]
		if err := json.Unmarshal(msg.Value, &envelope); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		if envelope.TenantID != "tenant-smoke" {
			t.Fatalf("tenant_id=%q", envelope.TenantID)
		}
		if envelope.Version != resEvent.VersionV1 {
			t.Fatalf("version=%q", envelope.Version)
		}
		if envelope.EventID == "" || envelope.OccurredAt.IsZero() {
			t.Fatalf("envelope missing event_id/occurred_at: %+v", envelope)
		}
		if got, ok := wantKey[envelope.EventType]; !ok || string(msg.Key) != got {
			t.Fatalf("partition key=%q for %s, want %q", msg.Key, envelope.EventType, got)
		}
		if !strings.Contains(string(envelope.Payload), "cu-") {
			t.Fatalf("payload lost: %s", envelope.Payload)
		}
		seen[envelope.EventType] = true
	}
}

func waitForLeader(conn *kafkago.Conn, topic string) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		partitions, err := conn.ReadPartitions(topic)
		if err == nil {
			for _, partition := range partitions {
				if partition.Leader.Host != "" {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("topic %s has no leader yet: %v", topic, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
