package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/alarm/application/command"
	"github.com/mushroomyuan/vpp-backend/alarm/domain/model"
	"github.com/mushroomyuan/vpp-backend/alarm/metrics"
	telEvent "github.com/mushroomyuan/vpp-backend/platform/event/telemetry"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

const DefaultSOEGroupID = "vpp-alarm-soe-events"

type SOEConsumerConfig struct {
	Brokers []string
	Topic   string
	GroupID string
	// RetryBackoff is the wait before retrying the same message or a failed
	// fetch; zero uses platform/kafka's default.
	RetryBackoff time.Duration
}

type SOEConsumer struct {
	cfg             SOEConsumerConfig
	reader          *kafka.Reader
	handler         command.IngestEventHandler
	metrics         *metrics.Metrics
	consumerMetrics platkafka.ConsumerMetrics
}

func NewSOEConsumer(cfg SOEConsumerConfig, handler command.IngestEventHandler, m *metrics.Metrics, consumerMetrics platkafka.ConsumerMetrics) *SOEConsumer {
	if handler == nil {
		panic("NewSOEConsumer: handler is required")
	}
	if cfg.Topic == "" {
		cfg.Topic = telEvent.TopicSOEEvents
	}
	if cfg.GroupID == "" {
		cfg.GroupID = DefaultSOEGroupID
	}
	c := &SOEConsumer{cfg: cfg, handler: handler, metrics: m, consumerMetrics: consumerMetrics}
	if len(cfg.Brokers) == 0 {
		logrus.Warn("kafka: no brokers configured — alarm SOE consumer will not start")
		return c
	}
	c.reader = kafka.NewReader(kafka.ReaderConfig{
		Brokers:        cfg.Brokers,
		Topic:          cfg.Topic,
		GroupID:        cfg.GroupID,
		CommitInterval: 0,
		ErrorLogger: kafka.LoggerFunc(func(msg string, args ...interface{}) {
			logrus.Errorf("[kafka-alarm-soe] "+msg, args...)
		}),
	})
	logrus.Infof("kafka: alarm SOE consumer initialised, brokers=%v topic=%s group=%s",
		cfg.Brokers, cfg.Topic, cfg.GroupID)
	return c
}

func (c *SOEConsumer) Run(ctx context.Context) error {
	return platkafka.RunConsumer(ctx, c.reader, platkafka.ConsumerOptions{
		Component: "AlarmSOEConsumer",
		Source:    metrics.SourceSOE,
		Backoff:   c.cfg.RetryBackoff,
		Metrics:   c.consumerMetrics,
		Handle:    c.handleMessage,
	})
}

func (c *SOEConsumer) Close() error {
	if c.reader == nil {
		return nil
	}
	if err := c.reader.Close(); err != nil {
		return fmt.Errorf("kafka alarm SOE consumer close: %w", err)
	}
	return nil
}

func (c *SOEConsumer) handleMessage(ctx context.Context, msg kafka.Message) (class Class) {
	start := time.Now()
	defer func() {
		c.metrics.ObserveIngest(metrics.SourceSOE, class.Result, class.Reason, time.Since(start))
	}()

	carrier := platkafka.HeadersToCarrier(msg.Headers)
	ctx, span := plattelemetry.StartKafkaConsumer(ctx, carrier, plattelemetry.KafkaConsumeInfo{
		Topic:     msg.Topic,
		GroupID:   c.cfg.GroupID,
		Key:       string(msg.Key),
		EventType: "soe",
		Partition: msg.Partition,
		Offset:    msg.Offset,
	})
	defer func() {
		var spanErr error
		if !class.Commit {
			spanErr = fmt.Errorf("ingest %s/%s", class.Result, class.Reason)
		}
		plattelemetry.EndSpan(span, spanErr)
	}()

	var payload telEvent.SOEPayload
	if err := json.Unmarshal(msg.Value, &payload); err != nil {
		logging.Warnf(ctx, logrus.Fields{
			"component": "AlarmSOEConsumer",
			"error":     err.Error(),
		}, "kafka: poison SOE payload, committing skip")
		return DecodePoison()
	}
	if payload.SchemaVersion != telEvent.SchemaVersionV2 {
		logging.Warnf(ctx, logrus.Fields{
			"component":      "AlarmSOEConsumer",
			"schema_version": payload.SchemaVersion,
		}, "kafka: unsupported SOE schema, committing skip")
		return DecodePoison()
	}

	res, err := c.handler.Handle(ctx, command.IngestEvent{Incoming: model.IncomingEvent{
		Source:        model.SourceSOE,
		TenantID:      payload.TenantID,
		OccurredAt:    payload.ObservedAt,
		CUCode:        payload.CUCode,
		MetricID:      payload.MetricID,
		Kind:          payload.Kind,
		Quality:       payload.Quality,
		Value:         payload.Value,
		PreviousValue: payload.PreviousValue,
	}})
	class = Classify(res, err)
	if class.Result == ResultPoison || class.Result == ResultRetry {
		fields := logrus.Fields{
			"component": "AlarmSOEConsumer",
			"result":    class.Result,
			"reason":    class.Reason,
		}
		if err != nil {
			fields["error"] = err.Error()
		}
		logging.Warnf(ctx, fields, "kafka: SOE ingest %s", class.Result)
	}
	return class
}
