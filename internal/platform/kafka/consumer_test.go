package kafka

import (
	"context"
	"errors"
	"testing"
	"time"

	segkafka "github.com/segmentio/kafka-go"
)

type fakeReader struct {
	messages  []segkafka.Message
	fetchErrs []error
	committed []segkafka.Message
	stats     segkafka.ReaderStats
}

func (r *fakeReader) FetchMessage(ctx context.Context) (segkafka.Message, error) {
	if len(r.fetchErrs) > 0 {
		err := r.fetchErrs[0]
		r.fetchErrs = r.fetchErrs[1:]
		return segkafka.Message{}, err
	}
	if len(r.messages) == 0 {
		<-ctx.Done()
		return segkafka.Message{}, ctx.Err()
	}
	msg := r.messages[0]
	r.messages = r.messages[1:]
	return msg, nil
}

func (r *fakeReader) CommitMessages(_ context.Context, msgs ...segkafka.Message) error {
	r.committed = append(r.committed, msgs...)
	return nil
}

func (r *fakeReader) Stats() segkafka.ReaderStats { return r.stats }

type fakeMetrics struct {
	sources   []string
	messages  int
	errors    int
	poison    []string
	processed int
	lags      []int64
}

func (m *fakeMetrics) IncConsumerMessages(source string) {
	m.sources = append(m.sources, source)
	m.messages++
}

func (m *fakeMetrics) IncConsumerHandlerErrors(source string) {
	m.sources = append(m.sources, source)
	m.errors++
}

func (m *fakeMetrics) SetConsumerLag(_ string, lag int64) {
	m.lags = append(m.lags, lag)
}

func (m *fakeMetrics) IncConsumerPoison(_ string, reason string) {
	m.poison = append(m.poison, reason)
}

func (m *fakeMetrics) MarkConsumerProcessed(string) {
	m.processed++
}

func TestRunConsumerRetriesSameMessageUntilAck(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := &fakeReader{messages: []segkafka.Message{{Topic: "t", Partition: 1, Offset: 42}}}
	var handled []int64
	var once bool
	opts := ConsumerOptions{
		Component: "TestConsumer",
		Backoff:   time.Millisecond,
		Handle: func(_ context.Context, msg segkafka.Message) Class {
			handled = append(handled, msg.Offset)
			if !once {
				once = true
				return Retry(ResultRetry, ReasonHandler)
			}
			cancel()
			return Ack(ResultOK, ReasonNone)
		},
	}

	if err := runConsumer(ctx, reader, opts); err != nil {
		t.Fatalf("runConsumer: %v", err)
	}
	if len(handled) != 2 || handled[0] != 42 || handled[1] != 42 {
		t.Fatalf("handled offsets = %v, want the same message twice", handled)
	}
	if len(reader.committed) != 1 || reader.committed[0].Offset != 42 {
		t.Fatalf("committed = %+v, want the retried message once", reader.committed)
	}
}

func TestRunConsumerCommitsPoisonAndMovesOn(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := &fakeReader{messages: []segkafka.Message{
		{Topic: "t", Offset: 1},
		{Topic: "t", Offset: 2},
	}}
	m := &fakeMetrics{}
	var handled []int64
	opts := ConsumerOptions{
		Component: "TestConsumer",
		Backoff:   time.Millisecond,
		Metrics:   m,
		Handle: func(_ context.Context, msg segkafka.Message) Class {
			handled = append(handled, msg.Offset)
			if msg.Offset == 2 {
				cancel()
			}
			return Ack(ResultPoison, ReasonDecode)
		},
	}

	if err := runConsumer(ctx, reader, opts); err != nil {
		t.Fatalf("runConsumer: %v", err)
	}
	if len(handled) != 2 || handled[0] != 1 || handled[1] != 2 {
		t.Fatalf("handled offsets = %v, want [1 2]", handled)
	}
	if len(reader.committed) != 2 {
		t.Fatalf("committed = %d messages, want 2", len(reader.committed))
	}
	if len(m.poison) != 2 || m.poison[0] != ReasonDecode || m.poison[1] != ReasonDecode {
		t.Fatalf("poison = %v, want two decode poison messages", m.poison)
	}
	if m.processed != 2 {
		t.Fatalf("processed = %d, want 2", m.processed)
	}
}

func TestRunConsumerRetriesFetchError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := &fakeReader{
		fetchErrs: []error{errors.New("broker down")},
		messages:  []segkafka.Message{{Offset: 7}},
	}
	calls := 0
	opts := ConsumerOptions{
		Component: "TestConsumer",
		Backoff:   time.Millisecond,
		Handle: func(_ context.Context, _ segkafka.Message) Class {
			calls++
			cancel()
			return Ack(ResultOK, ReasonNone)
		},
	}

	if err := runConsumer(ctx, reader, opts); err != nil {
		t.Fatalf("runConsumer: %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler calls = %d, want 1", calls)
	}
	if len(reader.committed) != 1 || reader.committed[0].Offset != 7 {
		t.Fatalf("committed = %+v", reader.committed)
	}
}

func TestRunConsumerStopsWhenContextCancelledDuringBackoff(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := &fakeReader{messages: []segkafka.Message{{Offset: 9}}}
	calls := 0
	opts := ConsumerOptions{
		Component: "TestConsumer",
		Backoff:   time.Hour,
		Handle: func(_ context.Context, _ segkafka.Message) Class {
			calls++
			cancel()
			return Retry(ResultRetry, ReasonHandler)
		},
	}

	if err := runConsumer(ctx, reader, opts); err != nil {
		t.Fatalf("runConsumer: %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler calls = %d, want 1", calls)
	}
	if len(reader.committed) != 0 {
		t.Fatalf("committed = %+v, want none", reader.committed)
	}
}

func TestRunConsumerReportsMetrics(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := &fakeReader{
		messages: []segkafka.Message{{Offset: 3}},
		stats:    segkafka.ReaderStats{Lag: 11},
	}
	m := &fakeMetrics{}
	var once bool
	opts := ConsumerOptions{
		Component: "TestConsumer",
		Source:    "test",
		Backoff:   time.Millisecond,
		Metrics:   m,
		Handle: func(_ context.Context, _ segkafka.Message) Class {
			if !once {
				once = true
				return Retry(ResultRetry, ReasonHandler)
			}
			cancel()
			return Ack(ResultOK, ReasonNone)
		},
	}

	if err := runConsumer(ctx, reader, opts); err != nil {
		t.Fatalf("runConsumer: %v", err)
	}
	if m.messages != 1 {
		t.Fatalf("messages = %d, want 1", m.messages)
	}
	if m.errors != 1 {
		t.Fatalf("handler errors = %d, want 1", m.errors)
	}
	if len(m.lags) != 1 || m.lags[0] != 11 {
		t.Fatalf("lags = %v, want [11]", m.lags)
	}
	if len(m.poison) != 0 {
		t.Fatalf("poison = %v, want none", m.poison)
	}
	if m.processed != 1 {
		t.Fatalf("processed = %d, want 1", m.processed)
	}
	for _, s := range m.sources {
		if s != "test" {
			t.Fatalf("metric source = %q, want test", s)
		}
	}
}

func TestRunConsumerRequiresHandler(t *testing.T) {
	t.Parallel()

	err := runConsumer(context.Background(), &fakeReader{}, ConsumerOptions{Component: "TestConsumer"})
	if err == nil {
		t.Fatal("want error when Handle is nil")
	}
}

func TestRunConsumerDisabledWithoutReader(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunConsumer(ctx, nil, ConsumerOptions{Component: "TestConsumer"}); err != nil {
		t.Fatalf("RunConsumer(nil reader): %v", err)
	}
}
