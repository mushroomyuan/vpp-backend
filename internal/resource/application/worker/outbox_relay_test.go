package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

type stubOutboxRepo struct {
	rows        []model.OutboxEvent
	claimErr    error
	published   []string
	rescheduled map[string]time.Time
	lastErrors  map[string]string
}

func (s *stubOutboxRepo) ClaimBatch(context.Context, int) ([]model.OutboxEvent, error) {
	return s.rows, s.claimErr
}

func (s *stubOutboxRepo) MarkPublished(_ context.Context, ids []string) error {
	s.published = append(s.published, ids...)
	return nil
}

func (s *stubOutboxRepo) Reschedule(_ context.Context, id string, nextAttemptAt time.Time, lastError string) error {
	if s.rescheduled == nil {
		s.rescheduled = map[string]time.Time{}
		s.lastErrors = map[string]string{}
	}
	s.rescheduled[id] = nextAttemptAt
	s.lastErrors[id] = lastError
	return nil
}

type stubEventPublisher struct {
	published []port.ResourceEvent
	failOn    map[string]bool // by EventType
}

func (s *stubEventPublisher) Publish(_ context.Context, e port.ResourceEvent) error {
	if s.failOn[e.EventType] {
		return errors.New("kafka unavailable")
	}
	s.published = append(s.published, e)
	return nil
}

func (s *stubEventPublisher) Close() error { return nil }

func TestOutboxRelayPublishesClaimedRows(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", ResourceID: "cu-1", Payload: []byte(`{"cu_id":"cu-1"}`)},
		{ID: "e2", TenantID: "t1", EventType: "resource.deleted", ResourceID: "cu-2", Payload: []byte(`{"resource_id":"cu-2"}`)},
	}}
	pub := &stubEventPublisher{failOn: map[string]bool{}}
	relay := NewOutboxRelay(repo, pub, OutboxRelayConfig{PollInterval: time.Millisecond, BatchSize: 10})

	relay.processBatch(context.Background())

	if len(pub.published) != 2 {
		t.Fatalf("expected 2 published events, got %d", len(pub.published))
	}
	if len(repo.published) != 2 {
		t.Fatalf("expected 2 rows marked published, got %d", len(repo.published))
	}
	payload, ok := pub.published[0].Payload.(interface{ MarshalJSON() ([]byte, error) })
	if !ok {
		t.Fatalf("payload should stay JSON-marshallable, got %T", pub.published[0].Payload)
	}
	raw, err := payload.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if string(raw) != `{"cu_id":"cu-1"}` {
		t.Fatalf("payload should pass through verbatim, got %s", raw)
	}
}

func TestOutboxRelayReschedulesFailedRows(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", ResourceID: "cu-1", Attempts: 1, Payload: []byte(`{}`)},
		{ID: "e2", TenantID: "t1", EventType: "resource.deleted", ResourceID: "cu-2", Attempts: 3, Payload: []byte(`{}`)},
	}}
	pub := &stubEventPublisher{failOn: map[string]bool{"resource.deleted": true}}
	interval := 2 * time.Millisecond
	relay := NewOutboxRelay(repo, pub, OutboxRelayConfig{PollInterval: interval, BatchSize: 10})

	before := time.Now()
	relay.processBatch(context.Background())

	// e1 succeeded, e2 must be rescheduled with backoff 2^attempts * interval.
	if len(repo.published) != 1 || repo.published[0] != "e1" {
		t.Fatalf("expected only e1 marked published, got %v", repo.published)
	}
	next, ok := repo.rescheduled["e2"]
	if !ok {
		t.Fatalf("expected e2 to be rescheduled")
	}
	wantMin := before.Add(interval << 3)
	if next.Before(wantMin) {
		t.Fatalf("backoff too small: got %v, want >= %v", next, wantMin)
	}
	if repo.lastErrors["e2"] == "" {
		t.Fatalf("expected last error recorded for e2")
	}
}

func TestOutboxRelayClaimErrorIsLoggedNotFatal(t *testing.T) {
	repo := &stubOutboxRepo{claimErr: errors.New("db down")}
	pub := &stubEventPublisher{failOn: map[string]bool{}}
	relay := NewOutboxRelay(repo, pub, OutboxRelayConfig{PollInterval: time.Millisecond, BatchSize: 10})

	relay.processBatch(context.Background()) // must not panic
	if len(pub.published) != 0 {
		t.Fatalf("no events should be published on claim error")
	}
}
