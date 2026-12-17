// Package kafka implements Kafka consumer adapters for the gateway service.
// The LifecycleConsumer subscribes to vpp.resource.events and translates
// resource lifecycle events into gateway mapping state changes.
package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/gateway/application/command"
	gatewaydomain "github.com/mushroomyuan/vpp-backend/gateway/domain"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

// LifecycleConsumerConfig holds the Kafka consumer connection parameters.
type LifecycleConsumerConfig struct {
	Brokers []string
	Topic   string
	GroupID string
	// RetryBackoff is the wait before retrying the same message or a failed
	// fetch; zero uses platform/kafka's default.
	RetryBackoff time.Duration
}

// BindingInvalidator drops cached point bindings. Event handling must not
// load a replacement; the next reader lists the CU from Resource.
type BindingInvalidator interface {
	InvalidateCU(tenantID, cuID string)
	InvalidatePoint(tenantID, pointID string)
	InvalidateTenant(tenantID string)
}

// LifecycleConsumer consumes resource lifecycle events and drives gateway
// mapping state changes. Point and CU events also drop the binding cache.
//
// Design decisions:
//   - at-least-once delivery: the offset is committed only after the handler
//     reports a Class with Commit set.
//   - On a transient handler failure the same message is retried in place after
//     the configured backoff; poison and permanently rejected messages are
//     committed and skipped.
//   - When Brokers is empty the consumer is not started (no-op degradation).
type LifecycleConsumer struct {
	cfg      LifecycleConsumerConfig
	reader   *kafka.Reader
	handler  command.DisableMappingByCUCodeHandler
	bindings BindingInvalidator
	metrics  platkafka.ConsumerMetrics
}

// NewLifecycleConsumer constructs the consumer. If cfg.Brokers is empty
// the returned consumer will be a no-op (Run returns immediately).
func NewLifecycleConsumer(
	cfg LifecycleConsumerConfig,
	handler command.DisableMappingByCUCodeHandler,
	bindings BindingInvalidator,
	metrics platkafka.ConsumerMetrics,
) *LifecycleConsumer {
	c := &LifecycleConsumer{cfg: cfg, handler: handler, bindings: bindings, metrics: metrics}
	if len(cfg.Brokers) == 0 {
		logrus.Warn("kafka: no brokers configured — lifecycle consumer will not start")
		return c
	}

	c.reader = kafka.NewReader(kafka.ReaderConfig{
		Brokers: cfg.Brokers,
		Topic:   cfg.Topic,
		GroupID: cfg.GroupID,
		// CommitInterval 0 means explicit manual commit after each message.
		CommitInterval: 0,
		// Errors are surfaced via ErrorLogger.
		ErrorLogger: kafka.LoggerFunc(func(msg string, args ...interface{}) {
			logrus.Errorf("[kafka-gateway-consumer] "+msg, args...)
		}),
	})

	logrus.Infof("kafka: lifecycle consumer initialised, brokers=%v topic=%s group=%s",
		cfg.Brokers, cfg.Topic, cfg.GroupID)
	return c
}

// Run starts the consume loop. It blocks until ctx is cancelled.
// Designed to be launched in a goroutine / errgroup.
func (c *LifecycleConsumer) Run(ctx context.Context) error {
	return platkafka.RunConsumer(ctx, c.reader, platkafka.ConsumerOptions{
		Component: "LifecycleConsumer",
		Backoff:   c.cfg.RetryBackoff,
		Metrics:   c.metrics,
		Handle:    c.handleMessage,
	})
}

// Close shuts down the underlying Kafka reader.
func (c *LifecycleConsumer) Close() error {
	if c.reader == nil {
		return nil
	}
	if err := c.reader.Close(); err != nil {
		return fmt.Errorf("kafka lifecycle consumer close: %w", err)
	}
	return nil
}

// handleMessage deserialises the envelope and dispatches to the appropriate
// domain handler based on EventType. An undecodable envelope is poison and is
// committed; a handler failure is transient and the same message is retried.
func (c *LifecycleConsumer) handleMessage(ctx context.Context, msg kafka.Message) (class platkafka.Class) {
	carrier := platkafka.HeadersToCarrier(msg.Headers)

	// Peek event type for span attrs (best-effort; full parse follows).
	eventType := platkafka.PeekEventType(msg.Value)

	ctx, span := plattelemetry.StartKafkaConsumer(ctx, carrier, plattelemetry.KafkaConsumeInfo{
		Topic:     msg.Topic,
		GroupID:   c.cfg.GroupID,
		Key:       string(msg.Key),
		EventType: eventType,
		Partition: msg.Partition,
		Offset:    msg.Offset,
	})
	defer func() {
		var spanErr error
		if !class.Commit {
			spanErr = fmt.Errorf("handle resource event: %s/%s", class.Result, class.Reason)
		}
		plattelemetry.EndSpan(span, spanErr)
	}()

	var env platEvent.Envelope[json.RawMessage]
	if err := json.Unmarshal(msg.Value, &env); err != nil {
		// Unparseable message — poison, committed so it cannot block the partition.
		logging.Warnf(ctx, logrus.Fields{
			"component": "LifecycleConsumer",
			"offset":    msg.Offset,
			"error":     err.Error(),
		}, "kafka: failed to deserialise envelope, skipping message")
		return platkafka.Ack(platkafka.ResultPoison, platkafka.ReasonDecode)
	}

	var err error
	switch env.EventType {
	case resEvent.TypeResourceDeleted:
		err = c.handleResourceDeleted(ctx, env)

	case resEvent.TypeLifecycleChanged:
		err = c.handleLifecycleChanged(ctx, env)

	case resEvent.TypePointCreated:
		err = c.handlePointCreated(ctx, env)

	case resEvent.TypePointUpdated:
		err = c.handlePointUpdated(ctx, env)

	case resEvent.TypePointDeleted:
		err = c.handlePointDeleted(ctx, env)

	case resEvent.TypeCUUpdated:
		err = c.handleCUUpdated(ctx, env)

	case resEvent.TypeImportCompleted:
		err = c.handleImportCompleted(ctx, env)

	default:
		// Site, asset, and rename events do not change a CU's point bindings.
		return platkafka.Ack(platkafka.ResultDropped, platkafka.ReasonNone)
	}
	if err != nil {
		class = classifyHandlerError(err)
		logging.Errorf(ctx, logrus.Fields{
			"component": "LifecycleConsumer",
			"topic":     msg.Topic,
			"partition": msg.Partition,
			"offset":    msg.Offset,
			"error":     err.Error(),
			"result":    class.Result,
			"reason":    class.Reason,
		}, "kafka: message handling failed")
		return class
	}
	return platkafka.Ack(platkafka.ResultOK, platkafka.ReasonNone)
}

// classifyHandlerError maps a handler failure to a commit/retry decision. A
// mapping that disappeared between lookup and update is already converged, and
// a malformed command is permanent; everything else (DB, transport) is retried.
func classifyHandlerError(err error) platkafka.Class {
	switch {
	case errors.Is(err, command.ErrInvalidDisableMapping):
		return platkafka.Ack(platkafka.ResultPoison, platkafka.ReasonInvalid)
	case errors.Is(err, gatewaydomain.ErrMappingNotFound):
		return platkafka.Ack(platkafka.ResultOK, platkafka.ReasonNone)
	default:
		return platkafka.Retry(platkafka.ResultRetry, platkafka.ReasonHandler)
	}
}

func (c *LifecycleConsumer) handleResourceDeleted(
	ctx context.Context,
	env platEvent.Envelope[json.RawMessage],
) error {
	var payload resEvent.ResourceDeletedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		logging.Warnf(ctx, logrus.Fields{
			"component": "LifecycleConsumer",
			"event_id":  env.EventID,
			"error":     err.Error(),
		}, "kafka: failed to deserialise ResourceDeletedPayload, skipping")
		return nil
	}

	tenantID := env.TenantID
	if tenantID == "" {
		tenantID = payload.TenantID
	}

	if payload.IncludeDescendants {
		c.invalidateTenant(tenantID)
	} else {
		c.invalidateCU(tenantID, payload.ResourceID)
	}

	_, err := c.handler.Handle(ctx, command.DisableMappingByCUCode{
		TenantID:        tenantID,
		CUCode:          payload.ResourceID,
		ResourceVersion: env.SubjectVersion,
	})
	if err != nil {
		return fmt.Errorf("disable mapping on resource.deleted (resource_id=%s): %w", payload.ResourceID, err)
	}
	return nil
}

func (c *LifecycleConsumer) handleLifecycleChanged(
	ctx context.Context,
	env platEvent.Envelope[json.RawMessage],
) error {
	var payload resEvent.LifecycleChangedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		logging.Warnf(ctx, logrus.Fields{
			"component": "LifecycleConsumer",
			"event_id":  env.EventID,
			"error":     err.Error(),
		}, "kafka: failed to deserialise LifecycleChangedPayload, skipping")
		return nil
	}

	// Only react to disabling/archiving lifecycle transitions.
	if !isInactiveStatus(payload.Status) {
		return nil
	}

	tenantID := env.TenantID
	if tenantID == "" {
		tenantID = payload.TenantID
	}

	c.invalidateCU(tenantID, payload.ResourceID)

	_, err := c.handler.Handle(ctx, command.DisableMappingByCUCode{
		TenantID:        tenantID,
		CUCode:          payload.ResourceID,
		ResourceVersion: env.SubjectVersion,
	})
	if err != nil {
		return fmt.Errorf("disable mapping on lifecycle.changed (resource_id=%s, status=%s): %w",
			payload.ResourceID, payload.Status, err)
	}
	return nil
}

func (c *LifecycleConsumer) handlePointCreated(ctx context.Context, env platEvent.Envelope[json.RawMessage]) error {
	var payload resEvent.PointCreatedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		c.warnBadPayload(ctx, env.EventID, err)
		return nil
	}
	c.invalidateCUOrPoint(tenantIDOf(env.TenantID, payload.TenantID), payload.CUID, payload.PointID)
	return nil
}

func (c *LifecycleConsumer) handlePointUpdated(ctx context.Context, env platEvent.Envelope[json.RawMessage]) error {
	var payload resEvent.PointUpdatedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		c.warnBadPayload(ctx, env.EventID, err)
		return nil
	}
	c.invalidateCUOrPoint(tenantIDOf(env.TenantID, payload.TenantID), payload.CUID, payload.PointID)
	return nil
}

func (c *LifecycleConsumer) handlePointDeleted(ctx context.Context, env platEvent.Envelope[json.RawMessage]) error {
	var payload resEvent.PointDeletedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		c.warnBadPayload(ctx, env.EventID, err)
		return nil
	}
	c.invalidateCUOrPoint(tenantIDOf(env.TenantID, payload.TenantID), payload.CUID, payload.PointID)
	return nil
}

func (c *LifecycleConsumer) handleCUUpdated(ctx context.Context, env platEvent.Envelope[json.RawMessage]) error {
	var payload resEvent.CUUpdatedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		c.warnBadPayload(ctx, env.EventID, err)
		return nil
	}
	c.invalidateCU(tenantIDOf(env.TenantID, payload.TenantID), payload.CUID)
	return nil
}

func (c *LifecycleConsumer) handleImportCompleted(ctx context.Context, env platEvent.Envelope[json.RawMessage]) error {
	var payload resEvent.ImportCompletedPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		c.warnBadPayload(ctx, env.EventID, err)
		return nil
	}
	switch payload.TargetType {
	case "point", "cu":
		c.invalidateTenant(tenantIDOf(env.TenantID, payload.TenantID))
	}
	return nil
}

func (c *LifecycleConsumer) invalidateCUOrPoint(tenantID, cuID, pointID string) {
	if cuID != "" {
		c.invalidateCU(tenantID, cuID)
		return
	}
	c.invalidatePoint(tenantID, pointID)
}

func (c *LifecycleConsumer) invalidateCU(tenantID, cuID string) {
	if c.bindings == nil {
		return
	}
	c.bindings.InvalidateCU(tenantID, cuID)
}

func (c *LifecycleConsumer) invalidatePoint(tenantID, pointID string) {
	if c.bindings == nil {
		return
	}
	c.bindings.InvalidatePoint(tenantID, pointID)
}

func (c *LifecycleConsumer) invalidateTenant(tenantID string) {
	if c.bindings == nil {
		return
	}
	c.bindings.InvalidateTenant(tenantID)
}

func tenantIDOf(envelopeTenant, payloadTenant string) string {
	if envelopeTenant != "" {
		return envelopeTenant
	}
	return payloadTenant
}

func (c *LifecycleConsumer) warnBadPayload(ctx context.Context, eventID string, err error) {
	logging.Warnf(ctx, logrus.Fields{
		"component": "LifecycleConsumer",
		"event_id":  eventID,
		"error":     err.Error(),
	}, "kafka: failed to deserialise resource payload, skipping")
}

// isInactiveStatus returns true for lifecycle states that should cause the
// gateway mapping to be disabled.
func isInactiveStatus(status string) bool {
	switch status {
	case "disabled", "archived":
		return true
	default:
		return false
	}
}
