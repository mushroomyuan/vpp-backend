// Package kafka provides a Kafka-backed implementation of
// port.ResourceEventPublisher. It wires platform/kafka's writer in synchronous,
// acknowledged mode: Publish returns nil only after the broker has the batch,
// which is what lets the transactional outbox mark a row 'published'
// truthfully. When no brokers are configured the publisher reports
// Enabled() == false and the OutboxRelay leaves rows pending instead of
// pretending they were delivered.
package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	segkafka "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel/trace"

	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
	"github.com/mushroomyuan/vpp-backend/resource/domain/port"
)

// Producer tuning owned by this adapter. Client-level knobs — acknowledgement,
// batch size, retry count, timeouts — live in platform/kafka, because they must
// mean the same thing in every service.
const (
	// relayBatchTimeout keeps a partially filled per-partition batch from
	// stalling the relay tick while still allowing one produce request per
	// partition. It is owned here because it follows the relay's poll interval,
	// not the Kafka client.
	relayBatchTimeout = 50 * time.Millisecond
	// envelopeOverhead covers the record key, headers, and protocol framing the
	// writer adds on top of the JSON value.
	envelopeOverhead = 256
	// publishAttempts bounds kafka-go's internal retries before an error reaches
	// the outbox, which then applies its own (capped, persistent) backoff.
	publishAttempts = 3
)

// Config holds Kafka producer connection parameters for the resource event bus.
type Config struct {
	Brokers []string
	Topic   string
	// AllowAutoTopicCreation lets the broker create Topic on first produce.
	// Off unless the environment says otherwise: a mistyped topic must fail
	// loudly instead of silently creating one nobody consumes.
	AllowAutoTopicCreation bool
	// MaxMessageBytes overrides the largest single event this producer accepts.
	// Zero means one batch minus framing headroom (about 1 MiB - 64 KiB). An
	// event above this limit is a permanent failure and the relay marks it
	// 'dropped'.
	MaxMessageBytes int
}

// EventPublisher publishes resource lifecycle events to a Kafka topic.
//
// With no brokers configured (Enabled() == false) it is inert: nothing is
// silently dropped, because the relay never claims a row it cannot deliver.
type EventPublisher struct {
	cfg             Config
	writer          *segkafka.Writer // nil when Brokers is empty
	maxMessageBytes int
}

// NewEventPublisher constructs the publisher. If cfg.Brokers is empty a disabled
// publisher is returned; otherwise a synchronously written Kafka writer is
// created (no connection is made until the first publish).
func NewEventPublisher(cfg Config) *EventPublisher {
	clientCfg := platkafka.Config{
		Brokers:                cfg.Brokers,
		Topic:                  cfg.Topic,
		AllowAutoTopicCreation: cfg.AllowAutoTopicCreation,
		MaxMessageBytes:        cfg.MaxMessageBytes,
		BatchTimeout:           relayBatchTimeout,
		MaxAttempts:            publishAttempts,
		LogPrefix:              "kafka-resource",
	}
	return &EventPublisher{
		cfg: cfg,
		// Sync: the relay records a row as published only after an ack. An async
		// write would buffer, return nil, and report a delivery that never
		// happened.
		writer:          platkafka.NewWriter(clientCfg, platkafka.WriterOptions{Sync: true}),
		maxMessageBytes: clientCfg.EffectiveMaxMessageBytes(),
	}
}

// Enabled reports whether this publisher can actually deliver events.
func (p *EventPublisher) Enabled() bool { return p.writer != nil }

// Publish delivers a single event and returns nil only after broker
// acknowledgement.
func (p *EventPublisher) Publish(ctx context.Context, event port.ResourceEvent) error {
	outcomes, err := p.PublishBatch(ctx, []port.ResourceEvent{event})
	if err != nil {
		return err
	}
	if len(outcomes) == 1 && outcomes[0] != nil {
		return outcomes[0]
	}
	return nil
}

// PublishBatch serialises every event into an Envelope and writes them in one
// produce request per partition, returning one outcome per event (aligned by
// index). Events rejected locally (unmarshalable payload, oversize record) are
// reported as permanent failures; a non-nil error means nothing was attempted
// and every event must be retried.
func (p *EventPublisher) PublishBatch(ctx context.Context, events []port.ResourceEvent) ([]error, error) {
	if len(events) == 0 {
		return nil, nil
	}
	if p.writer == nil {
		return nil, port.ErrPublisherDisabled
	}

	outcomes := make([]error, len(events))
	spans := make([]trace.Span, len(events))
	msgs := make([]segkafka.Message, 0, len(events))
	// eventIndex[i] is the event position of msgs[i], so per-message write
	// results can be mapped back onto the caller's slice.
	eventIndex := make([]int, 0, len(events))

	for i, event := range events {
		msg, span, err := p.encode(ctx, event)
		if err != nil {
			// Encoding only fails for data problems, which retrying cannot fix.
			outcomes[i] = port.Permanent(err)
			continue
		}
		spans[i] = span
		msgs = append(msgs, msg)
		eventIndex = append(eventIndex, i)
	}

	if len(msgs) == 0 {
		return outcomes, nil
	}

	writeErr := p.writer.WriteMessages(ctx, msgs...)
	perMessage, fatal := classifyWriteResult(writeErr, msgs)

	for pos, eventPos := range eventIndex {
		outcome := fatal
		if fatal == nil {
			if perMessage != nil {
				outcome = perMessage[pos]
			}
		}
		outcomes[eventPos] = outcome
		plattelemetry.EndSpan(spans[eventPos], outcome)
	}

	if fatal != nil {
		// Nothing was acknowledged: report the batch as not attempted so the
		// relay retries every event instead of marking any of them published.
		return nil, fatal
	}
	return outcomes, nil
}

// encode builds the Kafka message and producer span for one event.
func (p *EventPublisher) encode(ctx context.Context, event port.ResourceEvent) (segkafka.Message, trace.Span, error) {
	if err := event.Validate(); err != nil {
		return segkafka.Message{}, nil, err
	}

	payloadBytes, err := json.Marshal(event.Payload)
	if err != nil {
		return segkafka.Message{}, nil, fmt.Errorf("marshal %s payload: %w", event.EventType, err)
	}

	envelope := platEvent.Envelope[json.RawMessage]{
		EventID:   idgen.Must(),
		EventType: event.EventType,
		// The payload schema version comes from the shared contract; a literal
		// here would silently drift when the contract is bumped.
		Version:        resEvent.VersionV1,
		TenantID:       event.TenantID,
		OccurredAt:     time.Now(),
		Payload:        json.RawMessage(payloadBytes),
		SubjectVersion: event.Version,
	}
	msgBytes, err := json.Marshal(envelope)
	if err != nil {
		return segkafka.Message{}, nil, fmt.Errorf("marshal %s envelope: %w", event.EventType, err)
	}

	// Partition key: "tenantID:resourceID" ensures ordering per resource.
	key := event.TenantID
	if event.ResourceID != "" {
		key = fmt.Sprintf("%s:%s", event.TenantID, event.ResourceID)
	}

	spanCtx, span := plattelemetry.StartKafkaProducer(ctx, plattelemetry.KafkaPublishInfo{
		Topic:     p.cfg.Topic,
		Key:       key,
		EventType: event.EventType,
	})
	headers := platkafka.MapToHeaders(plattelemetry.InjectToMap(spanCtx))

	if size := len(msgBytes) + len(key) + headersSize(headers) + envelopeOverhead; size > p.maxMessageBytes {
		err := fmt.Errorf("%s event is %d bytes, above the %d-byte producer limit", event.EventType, size, p.maxMessageBytes)
		plattelemetry.EndSpan(span, err)
		return segkafka.Message{}, nil, err
	}

	return segkafka.Message{Key: []byte(key), Value: msgBytes, Headers: headers}, span, nil
}

// classifyWriteResult splits a kafka-go write error into per-message outcomes.
// writeErrors is returned when the batch was attempted and individual messages
// failed; fatal is returned when nothing was written and every event must be
// retried.
func classifyWriteResult(err error, msgs []segkafka.Message) (perMessage []error, fatal error) {
	if err == nil {
		return nil, nil
	}
	var writeErrors segkafka.WriteErrors
	if errors.As(err, &writeErrors) {
		outcomes := make([]error, len(msgs))
		for i := range outcomes {
			if i < len(writeErrors) && writeErrors[i] != nil {
				outcomes[i] = classifyMessageError(writeErrors[i])
			}
		}
		return outcomes, nil
	}
	var tooLarge segkafka.MessageTooLargeError
	if errors.As(err, &tooLarge) {
		outcomes := make([]error, len(msgs))
		for i := range msgs {
			if bytes.Equal(msgs[i].Value, tooLarge.Message.Value) {
				outcomes[i] = port.Permanent(tooLarge)
				continue
			}
			outcomes[i] = fmt.Errorf("batch aborted by an oversized event: %w", err)
		}
		return outcomes, nil
	}
	return nil, err
}

// classifyMessageError marks failures that retrying can never fix as permanent.
func classifyMessageError(err error) error {
	if errors.Is(err, segkafka.MessageSizeTooLarge) {
		return port.Permanent(err)
	}
	return err
}

func headersSize(headers []segkafka.Header) int {
	size := 0
	for _, h := range headers {
		size += len(h.Key) + len(h.Value) + 16
	}
	return size
}

// Close flushes any buffered messages and closes the underlying Kafka writer.
// Must be called during graceful shutdown.
func (p *EventPublisher) Close() error {
	if p.writer == nil {
		return nil
	}
	if err := p.writer.Close(); err != nil {
		return fmt.Errorf("kafka resource event writer close: %w", err)
	}
	return nil
}

var _ port.ResourceEventPublisher = (*EventPublisher)(nil)
