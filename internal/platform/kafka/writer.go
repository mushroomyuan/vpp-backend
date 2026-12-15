package kafka

import (
	segkafka "github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"
)

// WriterOptions selects the delivery semantics of a writer. Everything else a
// writer needs comes from Config.
type WriterOptions struct {
	// Sync makes WriteMessages block until the broker has acknowledged the
	// batch, and report a failure that the caller can retry. Use it when a
	// successful return is recorded as "delivered" (transactional outbox). Leave
	// it false for best-effort streams where blocking the caller on Kafka is
	// worse than a lost message.
	Sync bool
}

// NewWriter builds a producer for cfg.Topic and returns nil when no brokers are
// configured. Callers treat a nil writer as a disabled publisher and degrade —
// never as "publish succeeded".
//
// The returned writer is not connected until the first write. Callers own Close.
func NewWriter(cfg Config, opts WriterOptions) *segkafka.Writer {
	prefix := cfg.LogPrefixOrDefault()
	if !cfg.Enabled() {
		logrus.Warnf("%s: no brokers configured — publisher is disabled", prefix)
		return nil
	}

	w := &segkafka.Writer{
		Addr:  segkafka.TCP(cfg.Brokers...),
		Topic: cfg.Topic,
		// Hash on the caller's key so events for one resource always land in the
		// same partition and therefore arrive in order.
		Balancer: &segkafka.Hash{},
		// Async is the inverse of Sync: an async write returns as soon as the
		// message is buffered and surfaces failures only through ErrorLogger.
		Async: !opts.Sync,
		// RequireAll waits for the full in-sync replica set, so an acknowledged
		// event survives the loss of the partition leader. Note that a struct
		// literal without this field means acks=0, which is fire-and-forget.
		RequiredAcks:           segkafka.RequireAll,
		BatchBytes:             int64(cfg.EffectiveBatchBytes()),
		BatchTimeout:           cfg.batchTimeout(),
		MaxAttempts:            cfg.maxAttempts(),
		AllowAutoTopicCreation: cfg.AllowAutoTopicCreation,
		WriteTimeout:           cfg.writeTimeout(),
		ReadTimeout:            cfg.readTimeout(),
		ErrorLogger: segkafka.LoggerFunc(func(msg string, args ...interface{}) {
			logrus.Errorf("["+prefix+"] "+msg, args...)
		}),
	}

	logrus.Infof("%s: publisher connected to %v, topic=%s (sync=%t, acks=all, auto-topic-creation=%t)",
		prefix, cfg.Brokers, cfg.Topic, opts.Sync, cfg.AllowAutoTopicCreation)
	return w
}
