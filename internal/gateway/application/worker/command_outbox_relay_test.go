package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	gwevent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
)

type stubCommandOutboxRepo struct {
	rows         []model.CommandOutboxEvent
	claims       int
	claimErr     error
	published    []string
	publishErr   error
	dropped      map[string]string
	rescheduled  map[string]time.Time
	lastErrors   map[string]string
	backlog      model.CommandOutboxBacklog
	backlogCalls int
}

func (s *stubCommandOutboxRepo) ClaimBatch(context.Context, int) ([]model.CommandOutboxEvent, error) {
	s.claims++
	return s.rows, s.claimErr
}
func (s *stubCommandOutboxRepo) MarkPublished(_ context.Context, ids []string) error {
	if s.publishErr != nil {
		return s.publishErr
	}
	s.published = append(s.published, ids...)
	return nil
}
func (s *stubCommandOutboxRepo) MarkDropped(_ context.Context, id, lastError string) error {
	if s.dropped == nil {
		s.dropped = map[string]string{}
	}
	s.dropped[id] = lastError
	return nil
}
func (s *stubCommandOutboxRepo) Reschedule(_ context.Context, id string, next time.Time, lastError string) error {
	if s.rescheduled == nil {
		s.rescheduled = map[string]time.Time{}
		s.lastErrors = map[string]string{}
	}
	s.rescheduled[id] = next
	s.lastErrors[id] = lastError
	return nil
}
func (s *stubCommandOutboxRepo) Backlog(context.Context) (model.CommandOutboxBacklog, error) {
	s.backlogCalls++
	return s.backlog, nil
}

type stubCommandPublisher struct {
	disabled        bool
	events          []model.CommandOutboxEvent
	batchErr        error
	badOutcomeCount bool
	transient       map[string]error
	permanent       map[string]error
}

func (s *stubCommandPublisher) Enabled() bool { return !s.disabled }
func (s *stubCommandPublisher) Close() error  { return nil }
func (s *stubCommandPublisher) PublishBatch(_ context.Context, events []model.CommandOutboxEvent) ([]error, error) {
	if s.batchErr != nil {
		return nil, s.batchErr
	}
	if s.badOutcomeCount {
		return nil, nil
	}
	s.events = append(s.events, events...)
	outcomes := make([]error, len(events))
	for i, event := range events {
		if err := s.permanent[event.ID]; err != nil {
			outcomes[i] = port.NewCommandPublishPermanentError(err)
		} else {
			outcomes[i] = s.transient[event.ID]
		}
	}
	return outcomes, nil
}

type stubCommandOutboxMetrics struct {
	claimed, published, dropped, failed int
	pending                             int64
	age                                 time.Duration
}

func (m *stubCommandOutboxMetrics) Claimed(n int)   { m.claimed += n }
func (m *stubCommandOutboxMetrics) Published(n int) { m.published += n }
func (m *stubCommandOutboxMetrics) Dropped(n int)   { m.dropped += n }
func (m *stubCommandOutboxMetrics) Failed(n int)    { m.failed += n }
func (m *stubCommandOutboxMetrics) SetBacklog(pending int64, age time.Duration) {
	m.pending, m.age = pending, age
}

func commandOutboxFixture(id string) model.CommandOutboxEvent {
	return model.CommandOutboxEvent{
		ID: id, CommandID: "cmd-" + id, TenantID: "tenant", EventType: gwevent.TypeCommandCompleted,
		Payload:    []byte(`{"tenant_id":"tenant","command_id":"cmd-` + id + `","cu_code":"cu-1","success":true}`),
		OccurredAt: time.Unix(1700000000, 0).UTC(), Attempts: 1, CreatedAt: time.Now(),
	}
}

func TestCommandOutboxRelayPublishesStoredEventUnchanged(t *testing.T) {
	rows := []model.CommandOutboxEvent{commandOutboxFixture("e1"), commandOutboxFixture("e2")}
	repo := &stubCommandOutboxRepo{rows: rows}
	publisher := &stubCommandPublisher{}
	metrics := &stubCommandOutboxMetrics{}
	relay := NewCommandOutboxRelay(repo, publisher, CommandOutboxRelayConfig{PollInterval: time.Millisecond, BatchSize: 10}, metrics)

	relay.processBatch(context.Background())

	if len(repo.published) != 2 || len(publisher.events) != 2 {
		t.Fatalf("published=%v events=%d", repo.published, len(publisher.events))
	}
	for i := range rows {
		if publisher.events[i].ID != rows[i].ID || !publisher.events[i].OccurredAt.Equal(rows[i].OccurredAt) ||
			string(publisher.events[i].Payload) != string(rows[i].Payload) {
			t.Fatalf("stored event changed: got=%+v want=%+v", publisher.events[i], rows[i])
		}
	}
	if metrics.claimed != 2 || metrics.published != 2 {
		t.Fatalf("metrics=%+v", metrics)
	}
}

func TestCommandOutboxRelayHandlesPerEventOutcomes(t *testing.T) {
	temporary := commandOutboxFixture("retry")
	temporary.Attempts = 3
	permanent := commandOutboxFixture("drop")
	repo := &stubCommandOutboxRepo{rows: []model.CommandOutboxEvent{temporary, permanent}}
	publisher := &stubCommandPublisher{
		transient: map[string]error{"retry": errors.New("broker unavailable")},
		permanent: map[string]error{"drop": errors.New("message too large")},
	}
	metrics := &stubCommandOutboxMetrics{}
	interval := 2 * time.Millisecond
	relay := NewCommandOutboxRelay(repo, publisher, CommandOutboxRelayConfig{PollInterval: interval, BatchSize: 10}, metrics)

	before := time.Now()
	relay.processBatch(context.Background())

	if next := repo.rescheduled["retry"]; next.Before(before.Add(interval << 3)) {
		t.Fatalf("backoff=%v, want at least %v", next, before.Add(interval<<3))
	}
	if repo.lastErrors["retry"] == "" || repo.dropped["drop"] == "" {
		t.Fatalf("errors not recorded: retry=%q drop=%q", repo.lastErrors["retry"], repo.dropped["drop"])
	}
	if len(repo.published) != 0 || metrics.failed != 1 || metrics.dropped != 1 {
		t.Fatalf("published=%v metrics=%+v", repo.published, metrics)
	}
}

func TestCommandOutboxRelayRejectsUnacknowledgedResults(t *testing.T) {
	for _, tc := range []struct {
		name      string
		publisher *stubCommandPublisher
	}{
		{name: "batch error", publisher: &stubCommandPublisher{batchErr: errors.New("write failed")}},
		{name: "missing outcomes", publisher: &stubCommandPublisher{badOutcomeCount: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &stubCommandOutboxRepo{rows: []model.CommandOutboxEvent{commandOutboxFixture("e1"), commandOutboxFixture("e2")}}
			relay := NewCommandOutboxRelay(repo, tc.publisher, CommandOutboxRelayConfig{}, nil)
			relay.processBatch(context.Background())
			if len(repo.published) != 0 || len(repo.rescheduled) != 2 {
				t.Fatalf("published=%v rescheduled=%v", repo.published, repo.rescheduled)
			}
		})
	}
}

func TestCommandOutboxRelayDisabledPublisherDoesNotClaim(t *testing.T) {
	repo := &stubCommandOutboxRepo{rows: []model.CommandOutboxEvent{commandOutboxFixture("e1")}}
	relay := NewCommandOutboxRelay(repo, &stubCommandPublisher{disabled: true}, CommandOutboxRelayConfig{}, nil)
	relay.processBatch(context.Background())
	if repo.claims != 0 || len(repo.published) != 0 || len(repo.dropped) != 0 {
		t.Fatalf("claims=%d published=%v dropped=%v", repo.claims, repo.published, repo.dropped)
	}
}

func TestCommandOutboxRelayMarkPublishedFailureIsNotCounted(t *testing.T) {
	repo := &stubCommandOutboxRepo{rows: []model.CommandOutboxEvent{commandOutboxFixture("e1")}, publishErr: errors.New("db down")}
	metrics := &stubCommandOutboxMetrics{}
	relay := NewCommandOutboxRelay(repo, &stubCommandPublisher{}, CommandOutboxRelayConfig{}, metrics)
	relay.processBatch(context.Background())
	if metrics.published != 0 || len(repo.published) != 0 {
		t.Fatalf("published=%v metric=%d", repo.published, metrics.published)
	}
}

func TestCommandOutboxRelayStartExportsBacklogAndStops(t *testing.T) {
	oldest := time.Now().Add(-5 * time.Minute)
	repo := &stubCommandOutboxRepo{backlog: model.CommandOutboxBacklog{Pending: 3, OldestCreatedAt: &oldest}}
	metrics := &stubCommandOutboxMetrics{}
	relay := NewCommandOutboxRelay(repo, &stubCommandPublisher{disabled: true}, CommandOutboxRelayConfig{PollInterval: time.Hour}, metrics)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		relay.Start(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not stop after context cancellation")
	}
	if repo.backlogCalls != 1 || metrics.pending != 3 || metrics.age < 5*time.Minute {
		t.Fatalf("backlogCalls=%d metrics=%+v", repo.backlogCalls, metrics)
	}
}
