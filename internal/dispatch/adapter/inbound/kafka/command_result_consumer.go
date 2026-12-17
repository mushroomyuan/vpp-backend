// Package kafka implements Kafka consumer adapters for the dispatch service.
package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/dispatch/application/command"
	dispatchdomain "github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	platEvent "github.com/mushroomyuan/vpp-backend/platform/event"
	gwEvent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

// CommandResultConsumerConfig holds Kafka consumer connection parameters.
type CommandResultConsumerConfig struct {
	Brokers []string
	Topic   string
	GroupID string
	// RetryBackoff is the wait before retrying the same message or a failed
	// fetch; zero uses platform/kafka's default.
	RetryBackoff time.Duration
}

// CommandResultConsumer consumes vpp.command.events and drives HandleCommandResult.
//
// Design:
//   - at-least-once: commit only after the handler reports a Class with Commit
//     set; a transient failure retries the same message in place
//   - Brokers empty → no-op (Run waits on ctx)
type CommandResultConsumer struct {
	cfg     CommandResultConsumerConfig
	reader  *kafka.Reader
	handler command.HandleCommandResultHandler
	metrics platkafka.ConsumerMetrics
}

func NewCommandResultConsumer(
	cfg CommandResultConsumerConfig,
	handler command.HandleCommandResultHandler,
	metrics platkafka.ConsumerMetrics,
) *CommandResultConsumer {
	if cfg.Topic == "" {
		cfg.Topic = gwEvent.TopicCommandEvents
	}
	if cfg.GroupID == "" {
		cfg.GroupID = "vpp-dispatch-command-events"
	}
	c := &CommandResultConsumer{cfg: cfg, handler: handler, metrics: metrics}
	if len(cfg.Brokers) == 0 {
		logrus.Warn("kafka: no brokers configured — command result consumer will not start")
		return c
	}

	c.reader = kafka.NewReader(kafka.ReaderConfig{
		Brokers:        cfg.Brokers,
		Topic:          cfg.Topic,
		GroupID:        cfg.GroupID,
		CommitInterval: 0,
		ErrorLogger: kafka.LoggerFunc(func(msg string, args ...interface{}) {
			logrus.Errorf("[kafka-dispatch-consumer] "+msg, args...)
		}),
	})
	logrus.Infof("kafka: command result consumer initialised, brokers=%v topic=%s group=%s",
		cfg.Brokers, cfg.Topic, cfg.GroupID)
	return c
}

// Run starts the consume loop until ctx is cancelled.
func (c *CommandResultConsumer) Run(ctx context.Context) error {
	return platkafka.RunConsumer(ctx, c.reader, platkafka.ConsumerOptions{
		Component: "CommandResultConsumer",
		Backoff:   c.cfg.RetryBackoff,
		Metrics:   c.metrics,
		Handle:    c.handleMessage,
	})
}

// Close shuts down the underlying Kafka reader.
func (c *CommandResultConsumer) Close() error {
	if c.reader == nil {
		return nil
	}
	if err := c.reader.Close(); err != nil {
		return fmt.Errorf("kafka command result consumer close: %w", err)
	}
	return nil
}

// handleMessage applies a command.completed event. An undecodable message is
// poison and is committed; a handler failure is transient and the same message
// is retried.
func (c *CommandResultConsumer) handleMessage(ctx context.Context, msg kafka.Message) (class platkafka.Class) {
	carrier := platkafka.HeadersToCarrier(msg.Headers)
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
			spanErr = fmt.Errorf("handle command event: %s/%s", class.Result, class.Reason)
		}
		plattelemetry.EndSpan(span, spanErr)
	}()

	var env platEvent.Envelope[json.RawMessage]
	if err := json.Unmarshal(msg.Value, &env); err != nil {
		logging.Warnf(ctx, logrus.Fields{
			"component": "CommandResultConsumer",
			"offset":    msg.Offset,
			"error":     err.Error(),
		}, "kafka: poison command envelope, committing skip")
		return platkafka.Ack(platkafka.ResultPoison, platkafka.ReasonDecode)
	}

	switch env.EventType {
	case gwEvent.TypeCommandCompleted:
		var payload gwEvent.CommandCompletedPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			logging.Warnf(ctx, logrus.Fields{
				"component": "CommandResultConsumer",
				"offset":    msg.Offset,
				"error":     err.Error(),
			}, "kafka: poison command.completed payload, committing skip")
			return platkafka.Ack(platkafka.ResultPoison, platkafka.ReasonDecode)
		}
		result := &model.CommandResult{
			Success:      payload.Success,
			ErrorCode:    payload.ErrorCode,
			ErrorMessage: payload.ErrorMessage,
			AckAt:        payload.AckAt,
		}
		if _, err := c.handler.Handle(ctx, command.HandleCommandResult{
			CommandID: payload.CommandID,
			Result:    result,
		}); err != nil {
			class = classifyHandlerError(err)
			logging.Errorf(ctx, logrus.Fields{
				"component": "CommandResultConsumer",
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
	default:
		logging.Debugf(ctx, logrus.Fields{
			"component":  "CommandResultConsumer",
			"event_type": env.EventType,
		}, "kafka: ignoring unknown command event type")
		return platkafka.Ack(platkafka.ResultDropped, platkafka.ReasonNone)
	}
}

// classifyHandlerError maps a handler failure to a commit/retry decision. A
// malformed result and a rejected domain transition are permanent; everything
// else (DB, transport, publish) is retried.
func classifyHandlerError(err error) platkafka.Class {
	switch {
	case errors.Is(err, command.ErrInvalidCommandResult),
		errors.Is(err, dispatchdomain.ErrTaskNotFound),
		errors.Is(err, dispatchdomain.ErrCommandNotFound),
		errors.Is(err, dispatchdomain.ErrTaskNotRunning),
		errors.Is(err, dispatchdomain.ErrTaskAlreadyDone),
		errors.Is(err, dispatchdomain.ErrIdempotencyConflict),
		errors.Is(err, model.ErrInvalidTransition):
		return platkafka.Ack(platkafka.ResultPoison, platkafka.ReasonInvalid)
	default:
		return platkafka.Retry(platkafka.ResultRetry, platkafka.ReasonHandler)
	}
}
