package kafka

import (
	"testing"
	"time"

	segkafka "github.com/segmentio/kafka-go"
)

func TestNewWriterDisabledWithoutBrokers(t *testing.T) {
	t.Parallel()

	if w := NewWriter(Config{Topic: "t"}, WriterOptions{Sync: true}); w != nil {
		t.Fatalf("NewWriter without brokers = %v, want nil", w)
	}
}

func TestNewWriterDefaults(t *testing.T) {
	t.Parallel()

	w := NewWriter(Config{
		Brokers: []string{"127.0.0.1:9092"},
		Topic:   "vpp.resource.events",
	}, WriterOptions{Sync: true})
	if w == nil {
		t.Fatal("NewWriter with brokers returned nil")
	}
	t.Cleanup(func() { _ = w.Close() })

	if w.Async {
		t.Error("Sync=true must produce an async=false writer")
	}
	if w.RequiredAcks != segkafka.RequireAll {
		t.Errorf("RequiredAcks = %v, want RequireAll", w.RequiredAcks)
	}
	if _, ok := w.Balancer.(*segkafka.Hash); !ok {
		t.Errorf("Balancer = %T, want *kafka.Hash", w.Balancer)
	}
	if w.BatchBytes != int64(DefaultBatchBytes) {
		t.Errorf("BatchBytes = %d, want %d", w.BatchBytes, DefaultBatchBytes)
	}
	if w.BatchTimeout != DefaultBatchTimeout {
		t.Errorf("BatchTimeout = %v, want %v", w.BatchTimeout, DefaultBatchTimeout)
	}
	if w.MaxAttempts != DefaultMaxAttempts {
		t.Errorf("MaxAttempts = %d, want %d", w.MaxAttempts, DefaultMaxAttempts)
	}
	if w.WriteTimeout != DefaultWriteTimeout || w.ReadTimeout != DefaultReadTimeout {
		t.Errorf("timeouts = (%v, %v), want (%v, %v)",
			w.WriteTimeout, w.ReadTimeout, DefaultWriteTimeout, DefaultReadTimeout)
	}
	if w.AllowAutoTopicCreation {
		t.Error("AllowAutoTopicCreation must default to false")
	}
	if w.ErrorLogger == nil {
		t.Error("ErrorLogger must be set so async failures are visible")
	}
}

func TestNewWriterAsyncAndOverrides(t *testing.T) {
	t.Parallel()

	w := NewWriter(Config{
		Brokers:                []string{"127.0.0.1:9092"},
		Topic:                  "vpp.soe.events",
		AllowAutoTopicCreation: true,
		BatchBytes:             2 << 20,
		BatchTimeout:           50 * time.Millisecond,
		MaxAttempts:            5,
	}, WriterOptions{Sync: false})
	if w == nil {
		t.Fatal("NewWriter with brokers returned nil")
	}
	t.Cleanup(func() { _ = w.Close() })

	if !w.Async {
		t.Error("Sync=false must produce an async=true writer")
	}
	if w.RequiredAcks != segkafka.RequireAll {
		t.Errorf("RequiredAcks = %v, want RequireAll even for async writers", w.RequiredAcks)
	}
	if !w.AllowAutoTopicCreation {
		t.Error("AllowAutoTopicCreation override was not applied")
	}
	if w.BatchBytes != int64(2<<20) {
		t.Errorf("BatchBytes = %d, want %d", w.BatchBytes, 2<<20)
	}
	if w.BatchTimeout != 50*time.Millisecond {
		t.Errorf("BatchTimeout = %v", w.BatchTimeout)
	}
	if w.MaxAttempts != 5 {
		t.Errorf("MaxAttempts = %d, want 5", w.MaxAttempts)
	}
}
