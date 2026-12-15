// Package kafka provides a Kafka-backed implementation of
// domain/port.TaskEventPublisher for DispatchTask lifecycle events.
package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	segkafka "github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	dispEvent "github.com/mushroomyuan/vpp-backend/platform/event/dispatch"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

// Config holds Kafka producer connection parameters for dispatch task events.
type Config struct {
	Brokers []string
	Topic   string // default: vpp.dispatch.events
	// AllowAutoTopicCreation lets the broker create the topic on first produce.
	// Off unless an environment opts in.
	AllowAutoTopicCreation bool
}

// EventPublisher publishes task lifecycle events to Kafka.
// When Brokers is empty, events are logged at Debug and dropped (no-op).
type EventPublisher struct {
	cfg    Config
	writer *segkafka.Writer
}

var _ port.TaskEventPublisher = (*EventPublisher)(nil)

func NewEventPublisher(cfg Config) *EventPublisher {
	if cfg.Topic == "" {
		cfg.Topic = dispEvent.TopicDispatchEvents
	}
	return &EventPublisher{
		cfg: cfg,
		// Async: task lifecycle events are best-effort observability, and the
		// submit/cancel paths must not block on Kafka. Failures surface through
		// the writer's ErrorLogger.
		writer: platkafka.NewWriter(platkafka.Config{
			Brokers:                cfg.Brokers,
			Topic:                  cfg.Topic,
			AllowAutoTopicCreation: cfg.AllowAutoTopicCreation,
			LogPrefix:              "kafka-dispatch",
		}, platkafka.WriterOptions{Sync: false}),
	}
}

func (p *EventPublisher) PublishTaskStarted(ctx context.Context, task *model.DispatchTask) error {
	return p.publish(ctx, dispEvent.TypeTaskStarted, task)
}

func (p *EventPublisher) PublishTaskCompleted(ctx context.Context, task *model.DispatchTask) error {
	return p.publish(ctx, dispEvent.TypeTaskCompleted, task)
}

func (p *EventPublisher) PublishTaskFailed(ctx context.Context, task *model.DispatchTask) error {
	return p.publish(ctx, dispEvent.TypeTaskFailed, task)
}

func (p *EventPublisher) PublishTaskCancelled(ctx context.Context, task *model.DispatchTask) error {
	return p.publish(ctx, dispEvent.TypeTaskCancelled, task)
}

func newTaskLifecyclePayload(task *model.DispatchTask) dispEvent.TaskLifecyclePayload {
	return dispEvent.TaskLifecyclePayload{
		TaskID:      task.ID,
		TenantID:    task.TenantID,
		Name:        task.Name,
		Status:      string(task.Status),
		TriggerType: string(task.TriggerType),
	}
}

func (p *EventPublisher) publish(ctx context.Context, eventType string, task *model.DispatchTask) error {
	payload := newTaskLifecyclePayload(task)

	if p.writer == nil {
		logging.Debugf(ctx, logrus.Fields{
			"component":    "DispatchEventPublisher",
			"event_type":   eventType,
			"tenant_id":    task.TenantID,
			"task_id":      task.ID,
			"trigger_type": payload.TriggerType,
		}, "kafka not configured — dispatch event dropped")
		return nil
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal task event payload: %w", err)
	}

	envelope := platEvent.Envelope[json.RawMessage]{
		EventID:    idgen.Must(),
		EventType:  eventType,
		Version:    dispEvent.VersionV1,
		TenantID:   task.TenantID,
		OccurredAt: time.Now(),
		Payload:    json.RawMessage(payloadBytes),
	}
	msgBytes, err := json.Marshal(envelope)
	if err != nil {
		return fmt.Errorf("marshal task event envelope: %w", err)
	}

	key := fmt.Sprintf("%s:%s", task.TenantID, task.ID)
	return p.writer.WriteMessages(ctx, segkafka.Message{
		Key:   []byte(key),
		Value: msgBytes,
	})
}

// Close flushes buffered messages and closes the writer.
func (p *EventPublisher) Close() error {
	if p.writer == nil {
		return nil
	}
	if err := p.writer.Close(); err != nil {
		return fmt.Errorf("kafka dispatch event publisher close: %w", err)
	}
	return nil
}
