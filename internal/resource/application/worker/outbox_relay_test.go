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
	dropped     map[string]string
	rescheduled map[string]time.Time
	lastErrors  map[string]string
	backlog     model.OutboxBacklog
	backlogErr  error
	claims      int
}

func (s *stubOutboxRepo) ClaimBatch(context.Context, int) ([]model.OutboxEvent, error) {
	s.claims++
	return s.rows, s.claimErr
}

func (s *stubOutboxRepo) MarkPublished(_ context.Context, ids []string) error {
	s.published = append(s.published, ids...)
	return nil
}

func (s *stubOutboxRepo) MarkDropped(_ context.Context, id, lastError string) error {
	if s.dropped == nil {
		s.dropped = map[string]string{}
	}
	s.dropped[id] = lastError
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

func (s *stubOutboxRepo) Backlog(context.Context) (model.OutboxBacklog, error) {
	return s.backlog, s.backlogErr
}

type stubEventPublisher struct {
	disabled        bool
	published       []port.ResourceEvent
	failOn          map[string]bool // transient failure, by EventType
	dropOn          map[string]bool // permanent failure, by EventType
	batchErr        error           // whole batch could not be attempted
	badOutcomeCount bool            // simulate a publisher bug
}

func (s *stubEventPublisher) Enabled() bool { return !s.disabled }

func (s *stubEventPublisher) Publish(ctx context.Context, e port.ResourceEvent) error {
	outcomes, err := s.PublishBatch(ctx, []port.ResourceEvent{e})
	if err != nil {
		return err
	}
	if len(outcomes) == 1 {
		return outcomes[0]
	}
	return nil
}

func (s *stubEventPublisher) PublishBatch(_ context.Context, events []port.ResourceEvent) ([]error, error) {
	if s.batchErr != nil {
		return nil, s.batchErr
	}
	if s.badOutcomeCount {
		return nil, nil
	}
	outcomes := make([]error, len(events))
	for i, e := range events {
		switch {
		case s.dropOn[e.EventType]:
			outcomes[i] = port.Permanent(errors.New("event is 2 MiB, above the producer limit"))
		case s.failOn[e.EventType]:
			outcomes[i] = errors.New("kafka unavailable")
		default:
			s.published = append(s.published, e)
		}
	}
	return outcomes, nil
}

func (s *stubEventPublisher) Close() error { return nil }

type stubMetrics struct {
	claimed   int
	published int
	dropped   int
	failed    int
	pending   int64
	oldestAge time.Duration
}

func (m *stubMetrics) Claimed(n int)   { m.claimed += n }
func (m *stubMetrics) Published(n int) { m.published += n }
func (m *stubMetrics) Dropped(n int)   { m.dropped += n }
func (m *stubMetrics) Failed(n int)    { m.failed += n }
func (m *stubMetrics) SetBacklog(pending int64, oldestAge time.Duration) {
	m.pending = pending
	m.oldestAge = oldestAge
}

func newRelay(t *testing.T, repo *stubOutboxRepo, pub *stubEventPublisher, interval time.Duration) (*OutboxRelay, *stubMetrics) {
	t.Helper()
	metrics := &stubMetrics{}
	return NewOutboxRelay(repo, pub, OutboxRelayConfig{PollInterval: interval, BatchSize: 10}, metrics), metrics
}

func TestOutboxRelayPublishesClaimedRows(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", ResourceID: "cu-1", Payload: []byte(`{"cu_id":"cu-1"}`)},
		{ID: "e2", TenantID: "t1", EventType: "resource.deleted", ResourceID: "cu-2", Payload: []byte(`{"resource_id":"cu-2"}`)},
	}}
	pub := &stubEventPublisher{}
	relay, metrics := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if len(pub.published) != 2 {
		t.Fatalf("expected 2 published events, got %d", len(pub.published))
	}
	if len(repo.published) != 2 {
		t.Fatalf("expected 2 rows marked published, got %d", len(repo.published))
	}
	if metrics.claimed != 2 || metrics.published != 2 {
		t.Fatalf("metrics claimed=%d published=%d", metrics.claimed, metrics.published)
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

func TestOutboxRelayReschedulesTransientFailures(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", ResourceID: "cu-1", Attempts: 1, Payload: []byte(`{}`)},
		{ID: "e2", TenantID: "t1", EventType: "resource.deleted", ResourceID: "cu-2", Attempts: 3, Payload: []byte(`{}`)},
	}}
	pub := &stubEventPublisher{failOn: map[string]bool{"resource.deleted": true}}
	interval := 2 * time.Millisecond
	relay, metrics := newRelay(t, repo, pub, interval)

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
	if metrics.failed != 1 {
		t.Fatalf("expected one failed row in metrics, got %d", metrics.failed)
	}
}

func TestOutboxRelayDropsPermanentFailures(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", Payload: []byte(`{}`)},
	}}
	pub := &stubEventPublisher{dropOn: map[string]bool{"resource.cu.created": true}}
	relay, metrics := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if _, ok := repo.rescheduled["e1"]; ok {
		t.Fatalf("permanent failure must not be retried, got reschedule for e1")
	}
	reason, ok := repo.dropped["e1"]
	if !ok {
		t.Fatalf("expected e1 to be marked dropped")
	}
	if reason == "" {
		t.Fatalf("expected the drop reason to be recorded")
	}
	if len(repo.published) != 0 {
		t.Fatalf("dropped rows must not be marked published, got %v", repo.published)
	}
	if metrics.dropped != 1 {
		t.Fatalf("expected one dropped row in metrics, got %d", metrics.dropped)
	}
}

func TestOutboxRelayBatchFailureReschedulesEveryRow(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", Payload: []byte(`{}`)},
		{ID: "e2", TenantID: "t1", EventType: "resource.cu.updated", Payload: []byte(`{}`)},
	}}
	pub := &stubEventPublisher{batchErr: errors.New("dial tcp: connection refused")}
	relay, _ := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if len(repo.published) != 0 {
		t.Fatalf("nothing was acknowledged, so nothing may be marked published: %v", repo.published)
	}
	if len(repo.rescheduled) != 2 {
		t.Fatalf("expected both rows rescheduled, got %v", repo.rescheduled)
	}
}

func TestOutboxRelayDoesNotTrustMissingOutcomes(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{
		{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", Payload: []byte(`{}`)},
	}}
	pub := &stubEventPublisher{badOutcomeCount: true}
	relay, _ := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if len(repo.published) != 0 {
		t.Fatalf("a publisher bug must never be recorded as delivery: %v", repo.published)
	}
	if _, ok := repo.rescheduled["e1"]; !ok {
		t.Fatalf("expected e1 to be retried after a malformed publish result")
	}
}

func TestOutboxRelaySkipsClaimWhenPublisherDisabled(t *testing.T) {
	repo := &stubOutboxRepo{
		rows: []model.OutboxEvent{{ID: "e1", TenantID: "t1", EventType: "resource.cu.created", Payload: []byte(`{}`)}},
	}
	pub := &stubEventPublisher{disabled: true}
	relay, metrics := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if repo.claims != 0 {
		t.Fatalf("rows must not be claimed while no broker is configured, claims=%d", repo.claims)
	}
	if len(repo.published) != 0 || len(repo.dropped) != 0 {
		t.Fatalf("disabled publisher must not change row state: published=%v dropped=%v", repo.published, repo.dropped)
	}
	if metrics.claimed != 0 {
		t.Fatalf("expected no claims in metrics, got %d", metrics.claimed)
	}
}

func TestOutboxRelayPassesSubjectVersion(t *testing.T) {
	repo := &stubOutboxRepo{rows: []model.OutboxEvent{{
		ID: "e1", TenantID: "t1", EventType: "resource.deleted", ResourceID: "cu-1",
		Payload: []byte(`{}`), SubjectVersion: 4,
	}}}
	pub := &stubEventPublisher{}
	relay, _ := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background())

	if len(pub.published) != 1 {
		t.Fatalf("published = %d", len(pub.published))
	}
	if pub.published[0].Version != 4 {
		t.Fatalf("event version = %d, want 4", pub.published[0].Version)
	}
}

func TestOutboxRelayExportsBacklog(t *testing.T) {
	oldest := time.Now().Add(-5 * time.Minute)
	repo := &stubOutboxRepo{backlog: model.OutboxBacklog{Pending: 42, OldestCreatedAt: &oldest}}
	relay, metrics := newRelay(t, repo, &stubEventPublisher{}, time.Millisecond)

	relay.refreshBacklog(context.Background())

	if metrics.pending != 42 {
		t.Fatalf("pending gauge=%d", metrics.pending)
	}
	if metrics.oldestAge < 5*time.Minute {
		t.Fatalf("oldest age=%v, want >= 5m", metrics.oldestAge)
	}
}

func TestOutboxRelayClaimErrorIsLoggedNotFatal(t *testing.T) {
	repo := &stubOutboxRepo{claimErr: errors.New("db down")}
	pub := &stubEventPublisher{}
	relay, _ := newRelay(t, repo, pub, time.Millisecond)

	relay.processBatch(context.Background()) // must not panic
	if len(pub.published) != 0 {
		t.Fatalf("no events should be published on claim error")
	}
}
