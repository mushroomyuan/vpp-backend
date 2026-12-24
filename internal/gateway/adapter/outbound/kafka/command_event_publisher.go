package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	segkafka "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	platevent "github.com/mushroomyuan/vpp-backend/platform/event"
	gwevent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

const (
	commandRelayBatchTimeout = 50 * time.Millisecond
	commandEnvelopeOverhead  = 256
	commandPublishAttempts   = 3
)

type CommandEventPublisherConfig struct {
	Brokers                []string
	Topic                  string
	AllowAutoTopicCreation bool
	MaxMessageBytes        int
}

type CommandEventPublisher struct {
	cfg             CommandEventPublisherConfig
	writer          *segkafka.Writer
	maxMessageBytes int
}

var _ port.CommandEventPublisher = (*CommandEventPublisher)(nil)

func NewCommandEventPublisher(cfg CommandEventPublisherConfig) *CommandEventPublisher {
	if cfg.Topic == "" {
		cfg.Topic = gwevent.TopicCommandEvents
	}
	clientCfg := platkafka.Config{
		Brokers:                cfg.Brokers,
		Topic:                  cfg.Topic,
		AllowAutoTopicCreation: cfg.AllowAutoTopicCreation,
		MaxMessageBytes:        cfg.MaxMessageBytes,
		BatchTimeout:           commandRelayBatchTimeout,
		MaxAttempts:            commandPublishAttempts,
		LogPrefix:              "kafka-gateway-command",
	}
	return &CommandEventPublisher{
		cfg:             cfg,
		writer:          platkafka.NewWriter(clientCfg, platkafka.WriterOptions{Sync: true}),
		maxMessageBytes: clientCfg.EffectiveMaxMessageBytes(),
	}
}

func (p *CommandEventPublisher) Enabled() bool { return p.writer != nil }

func (p *CommandEventPublisher) PublishBatch(ctx context.Context, events []model.CommandOutboxEvent) ([]error, error) {
	if len(events) == 0 {
		return nil, nil
	}
	if p.writer == nil {
		return nil, port.ErrCommandPublisherDisabled
	}
	outcomes := make([]error, len(events))
	spans := make([]trace.Span, len(events))
	msgs := make([]segkafka.Message, 0, len(events))
	eventIndex := make([]int, 0, len(events))
	for i, event := range events {
		msg, span, err := p.encode(ctx, event)
		if err != nil {
			outcomes[i] = port.NewCommandPublishPermanentError(err)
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
	perMessage, fatal := classifyCommandWriteResult(writeErr, msgs)
	for pos, eventPos := range eventIndex {
		outcome := fatal
		if fatal == nil && perMessage != nil {
			outcome = perMessage[pos]
		}
		outcomes[eventPos] = outcome
		plattelemetry.EndSpan(spans[eventPos], outcome)
	}
	if fatal != nil {
		return nil, fatal
	}
	return outcomes, nil
}

func (p *CommandEventPublisher) encode(ctx context.Context, event model.CommandOutboxEvent) (segkafka.Message, trace.Span, error) {
	if _, err := uuid.Parse(event.ID); err != nil {
		return segkafka.Message{}, nil, fmt.Errorf("invalid command event id: %w", err)
	}
	if event.EventType != gwevent.TypeCommandCompleted {
		return segkafka.Message{}, nil, fmt.Errorf("unsupported command event type %q", event.EventType)
	}
	if strings.TrimSpace(event.TenantID) == "" || strings.TrimSpace(event.CommandID) == "" {
		return segkafka.Message{}, nil, errors.New("command event tenant_id and command_id are required")
	}
	if event.OccurredAt.IsZero() {
		return segkafka.Message{}, nil, errors.New("command event occurred_at is required")
	}
	if !json.Valid(event.Payload) {
		return segkafka.Message{}, nil, errors.New("command event payload is not valid JSON")
	}
	var payload gwevent.CommandCompletedPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return segkafka.Message{}, nil, fmt.Errorf("decode command completed payload: %w", err)
	}
	if payload.TenantID != event.TenantID || payload.CommandID != event.CommandID {
		return segkafka.Message{}, nil, errors.New("command event payload does not match outbox row")
	}
	envelope := platevent.Envelope[json.RawMessage]{
		EventID:    event.ID,
		EventType:  event.EventType,
		Version:    gwevent.VersionV1,
		TenantID:   event.TenantID,
		OccurredAt: event.OccurredAt,
		Payload:    json.RawMessage(event.Payload),
	}
	msgBytes, err := json.Marshal(envelope)
	if err != nil {
		return segkafka.Message{}, nil, fmt.Errorf("marshal command completed envelope: %w", err)
	}
	key := fmt.Sprintf("%s:%s", event.TenantID, event.CommandID)
	spanCtx, span := plattelemetry.StartKafkaProducer(ctx, plattelemetry.KafkaPublishInfo{
		Topic: p.cfg.Topic, Key: key, EventType: event.EventType,
	})
	headers := platkafka.MapToHeaders(plattelemetry.InjectToMap(spanCtx))
	if size := len(msgBytes) + len(key) + commandHeadersSize(headers) + commandEnvelopeOverhead; size > p.maxMessageBytes {
		err := fmt.Errorf("command event is %d bytes, above the %d-byte producer limit", size, p.maxMessageBytes)
		plattelemetry.EndSpan(span, err)
		return segkafka.Message{}, nil, err
	}
	return segkafka.Message{Key: []byte(key), Value: msgBytes, Headers: headers}, span, nil
}

func classifyCommandWriteResult(err error, msgs []segkafka.Message) (perMessage []error, fatal error) {
	if err == nil {
		return nil, nil
	}
	var writeErrors segkafka.WriteErrors
	if errors.As(err, &writeErrors) {
		outcomes := make([]error, len(msgs))
		for i := range outcomes {
			if i < len(writeErrors) && writeErrors[i] != nil {
				outcomes[i] = classifyCommandMessageError(writeErrors[i])
			}
		}
		return outcomes, nil
	}
	var tooLarge segkafka.MessageTooLargeError
	if errors.As(err, &tooLarge) {
		outcomes := make([]error, len(msgs))
		for i := range msgs {
			if bytes.Equal(msgs[i].Value, tooLarge.Message.Value) {
				outcomes[i] = port.NewCommandPublishPermanentError(tooLarge)
			} else {
				outcomes[i] = fmt.Errorf("batch aborted by an oversized event: %w", err)
			}
		}
		return outcomes, nil
	}
	return nil, err
}

func classifyCommandMessageError(err error) error {
	if errors.Is(err, segkafka.MessageSizeTooLarge) {
		return port.NewCommandPublishPermanentError(err)
	}
	return err
}

func commandHeadersSize(headers []segkafka.Header) int {
	size := 0
	for _, h := range headers {
		size += len(h.Key) + len(h.Value) + 16
	}
	return size
}

func (p *CommandEventPublisher) Close() error {
	if p.writer == nil {
		return nil
	}
	if err := p.writer.Close(); err != nil {
		return fmt.Errorf("kafka command event publisher close: %w", err)
	}
	return nil
}
