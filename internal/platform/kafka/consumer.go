package kafka

import (
	"context"
	"fmt"
	"time"

	segkafka "github.com/segmentio/kafka-go"
	"github.com/sirupsen/logrus"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
)

const (
	// DefaultRetryBackoff is the wait before retrying the same message (or a
	// failed fetch) when a service does not configure one.
	DefaultRetryBackoff = 2 * time.Second

	// ResultOK marks a message that was handled and whose offset is committed.
	ResultOK = "ok"
	// ResultDropped marks a message that was deliberately ignored (unknown
	// event type, retired schema) and whose offset is committed.
	ResultDropped = "dropped"
	// ResultPoison marks a message that can never be handled (undecodable or
	// rejected); its offset is committed so it cannot block the partition.
	ResultPoison = "poison"
	// ResultRetry marks a transient failure; the same message is retried.
	ResultRetry = "retry"

	// ReasonNone accompanies an expected outcome that needs no explanation.
	ReasonNone = "none"
	// ReasonDecode marks a message that could not be deserialised.
	ReasonDecode = "decode"
	// ReasonHandler marks a failure returned by the service command handler.
	ReasonHandler = "handler"
	// ReasonInvalid marks a message whose content is permanently unusable
	// (missing required fields, rejected state transition).
	ReasonInvalid = "invalid"
)

// Class is a consumer handler's decision about one message. Commit true means
// the offset is committed and the loop moves on; Commit false means the same
// message is retried after the backoff. Result and Reason label the outcome for
// logs and metrics.
type Class struct {
	Result string
	Reason string
	Commit bool
}

// Ack returns a Class that commits the message: it was handled, dropped, or
// found to be poison.
func Ack(result, reason string) Class {
	return Class{Result: result, Reason: reason, Commit: true}
}

// Retry returns a Class that keeps the message for a retry after the backoff.
func Retry(result, reason string) Class {
	return Class{Result: result, Reason: reason}
}

// ConsumerMetrics is the optional metrics hook a consume loop reports to.
// Services pass kafka.NewMetrics(service) or nil (metrics disabled).
type ConsumerMetrics interface {
	// IncConsumerMessages counts one message fetched.
	IncConsumerMessages(source string)
	// IncConsumerHandlerErrors counts a fetch/commit failure or a transient
	// handler retry.
	IncConsumerHandlerErrors(source string)
	// SetConsumerLag records the last-fetch lag snapshot.
	SetConsumerLag(source string, lag int64)
	// IncConsumerPoison counts a message classified as poison (permanently
	// unprocessable) that the loop committed to unblock its partition.
	IncConsumerPoison(source, reason string)
	// MarkConsumerProcessed records that a message offset was committed.
	MarkConsumerProcessed(source string)
}

// ConsumerOptions describes one consume loop.
type ConsumerOptions struct {
	// Component names this consumer in log fields, e.g. "LifecycleConsumer".
	Component string
	// Source is the metrics label passed to Metrics; ignored when Metrics is nil.
	Source string
	// Backoff is the wait before a retry (the same message or a failed fetch).
	// Zero means DefaultRetryBackoff.
	Backoff time.Duration
	// Metrics is optional; nil disables per-message metrics.
	Metrics ConsumerMetrics
	// Handle must report a Class for every message.
	Handle func(ctx context.Context, msg segkafka.Message) Class
}

// RunConsumer drives reader until ctx is cancelled. A nil reader means the
// consumer is disabled (no brokers): it blocks until ctx is done and returns
// nil, so the service can still start.
//
// The loop fetches one message at a time, asks Handle for its Class, and
// commits only when the class says Commit. A class with Commit false retries
// the same message after Backoff instead of fetching the next offset: skipping
// ahead would fold the failed offset into the next offset commit and silently
// drop the message. A fetch error retries the fetch after Backoff so a broker
// or coordinator outage does not tear down the process.
func RunConsumer(ctx context.Context, reader *segkafka.Reader, opts ConsumerOptions) error {
	if reader == nil {
		<-ctx.Done()
		return nil
	}
	return runConsumer(ctx, reader, opts)
}

// messageReader is the slice of kafka-go's Reader the loop needs. Tests supply
// a fake; *segkafka.Reader satisfies it.
type messageReader interface {
	FetchMessage(ctx context.Context) (segkafka.Message, error)
	CommitMessages(ctx context.Context, msgs ...segkafka.Message) error
	Stats() segkafka.ReaderStats
}

func runConsumer(ctx context.Context, reader messageReader, opts ConsumerOptions) error {
	if opts.Handle == nil {
		return fmt.Errorf("kafka: consumer %q: handle is required", opts.Component)
	}
	backoff := opts.Backoff
	if backoff <= 0 {
		backoff = DefaultRetryBackoff
	}

	for {
		msg, err := reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			opts.recordError()
			logging.Warnf(ctx, logrus.Fields{
				"component": opts.Component,
				"error":     err.Error(),
			}, "kafka: fetch message failed, retrying")
			if !wait(ctx, backoff) {
				return nil
			}
			continue
		}
		if opts.Metrics != nil {
			opts.Metrics.IncConsumerMessages(opts.Source)
			opts.Metrics.SetConsumerLag(opts.Source, reader.Stats().Lag)
		}

		for {
			class := opts.Handle(ctx, msg)
			if class.Commit {
				if class.Result == ResultPoison {
					opts.recordPoison(class.Reason)
				}
				break
			}
			opts.recordError()
			logging.Warnf(ctx, logrus.Fields{
				"component": opts.Component,
				"topic":     msg.Topic,
				"partition": msg.Partition,
				"offset":    msg.Offset,
				"result":    class.Result,
				"reason":    class.Reason,
			}, "kafka: transient ingest, retrying same message")
			if !wait(ctx, backoff) {
				return nil
			}
		}

		if err := reader.CommitMessages(ctx, msg); err != nil {
			opts.recordError()
			logging.Warnf(ctx, logrus.Fields{
				"component": opts.Component,
				"error":     err.Error(),
			}, "kafka: commit failed — message may be reprocessed")
		} else {
			opts.recordProcessed()
		}
	}
}

func (o ConsumerOptions) recordError() {
	if o.Metrics != nil {
		o.Metrics.IncConsumerHandlerErrors(o.Source)
	}
}

func (o ConsumerOptions) recordPoison(reason string) {
	if o.Metrics != nil {
		o.Metrics.IncConsumerPoison(o.Source, reason)
	}
}

func (o ConsumerOptions) recordProcessed() {
	if o.Metrics != nil {
		o.Metrics.MarkConsumerProcessed(o.Source)
	}
}

// wait sleeps for d unless ctx is done first. It reports whether to continue.
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
