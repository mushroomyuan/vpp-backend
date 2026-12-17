// Package kafka provides the shared Kafka producer factory and consume loop
// used by every service that publishes or consumes events. It mirrors
// platform/postgres and platform/redis: the client-level configuration and
// construction live here, while each service keeps its own topic choice,
// payload shape, and delivery strategy.
//
// Two invariants are deliberately not configurable. Every writer acknowledges
// with acks=all, so an acknowledged batch survives the loss of a partition
// leader, and every writer hashes on the caller's key, so events for the same
// resource land in one partition and stay ordered. What a service does get to
// choose is whether a publish waits for that acknowledgement
// (WriterOptions.Sync): resource events must, telemetry samples must not.
package kafka

import "time"

const (
	// DefaultBatchBytes caps one produce request per partition. It matches the
	// broker default message.max.bytes (1 MiB).
	DefaultBatchBytes = 1 << 20

	// DefaultMaxMessageBytes is the largest single event a writer accepts. The
	// headroom below DefaultBatchBytes covers the record key, headers, and
	// protocol framing the writer adds on top of the JSON value.
	DefaultMaxMessageBytes = DefaultBatchBytes - framingHeadroom

	// framingHeadroom is the per-record overhead reserved above the payload.
	framingHeadroom = 64 << 10

	// DefaultBatchTimeout is how long a partially filled batch waits before it
	// is sent. kafka-go defaults to one second; producers that must not stall a
	// polling loop pass a shorter value through Config.BatchTimeout.
	DefaultBatchTimeout = time.Second

	// DefaultMaxAttempts bounds the writer's internal retries before the error
	// reaches the caller, which owns the outer backoff. kafka-go defaults to 10;
	// three attempts plus a capped caller-side backoff fail faster and recover
	// at the same rate.
	DefaultMaxAttempts = 3

	// DefaultWriteTimeout bounds one produce request.
	DefaultWriteTimeout = 5 * time.Second

	// DefaultReadTimeout bounds one metadata round trip.
	DefaultReadTimeout = 5 * time.Second

	// DefaultLogPrefix tags log lines from a client that did not set LogPrefix.
	DefaultLogPrefix = "kafka"
)

// Config is the shared Kafka client configuration. Zero-valued tuning fields
// fall back to the Default* constants, so a caller normally sets Brokers, Topic,
// and only the options it has an opinion about.
type Config struct {
	// Brokers is the bootstrap list. Empty disables the client: NewWriter
	// returns nil and the service is expected to degrade (or refuse to start,
	// which is its own decision).
	Brokers []string

	// Topic is the topic every write from this writer goes to.
	Topic string

	// AllowAutoTopicCreation lets the broker create Topic on first produce.
	// It defaults to false on purpose: a mistyped topic must fail loudly rather
	// than silently create a topic (with broker-default partitions and
	// replication) that no consumer reads. Local config enables it.
	AllowAutoTopicCreation bool

	// MaxMessageBytes is the largest single event the caller should accept.
	// Zero means EffectiveMaxMessageBytes().
	MaxMessageBytes int

	// BatchBytes caps one produce request per partition.
	// Zero means DefaultBatchBytes.
	BatchBytes int

	// BatchTimeout is the linger for a partially filled batch.
	// Zero means DefaultBatchTimeout.
	BatchTimeout time.Duration

	// MaxAttempts bounds the writer's internal retries.
	// Zero means DefaultMaxAttempts.
	MaxAttempts int

	// WriteTimeout and ReadTimeout bound one produce and one metadata call.
	// Zero means the corresponding Default* value.
	WriteTimeout time.Duration
	ReadTimeout  time.Duration

	// LogPrefix tags this client's log lines, e.g. "kafka-resource".
	LogPrefix string
}

// Enabled reports whether the client has anywhere to connect to.
func (c Config) Enabled() bool { return len(c.Brokers) > 0 }

// EffectiveBatchBytes resolves BatchBytes against the default.
func (c Config) EffectiveBatchBytes() int {
	if c.BatchBytes > 0 {
		return c.BatchBytes
	}
	return DefaultBatchBytes
}

// EffectiveMaxMessageBytes resolves MaxMessageBytes against the current batch
// size minus framing headroom. Producers use it to reject an oversized event
// locally, so one bad event cannot abort the batch it was queued in.
func (c Config) EffectiveMaxMessageBytes() int {
	if c.MaxMessageBytes > 0 {
		return c.MaxMessageBytes
	}
	return c.EffectiveBatchBytes() - framingHeadroom
}

// LogPrefixOrDefault resolves LogPrefix against the default.
func (c Config) LogPrefixOrDefault() string {
	if c.LogPrefix != "" {
		return c.LogPrefix
	}
	return DefaultLogPrefix
}

func (c Config) batchTimeout() time.Duration {
	if c.BatchTimeout > 0 {
		return c.BatchTimeout
	}
	return DefaultBatchTimeout
}

func (c Config) maxAttempts() int {
	if c.MaxAttempts > 0 {
		return c.MaxAttempts
	}
	return DefaultMaxAttempts
}

func (c Config) writeTimeout() time.Duration {
	if c.WriteTimeout > 0 {
		return c.WriteTimeout
	}
	return DefaultWriteTimeout
}

func (c Config) readTimeout() time.Duration {
	if c.ReadTimeout > 0 {
		return c.ReadTimeout
	}
	return DefaultReadTimeout
}
