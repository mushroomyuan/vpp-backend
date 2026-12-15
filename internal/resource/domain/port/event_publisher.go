package port

import (
	"context"
	"errors"
	"fmt"
)

// ResourceEvent carries the data for a single resource lifecycle event to be
// published to the event bus.
type ResourceEvent struct {
	// EventType is one of the resource.TypeXxx constants from
	// platform/event/resource/topic.go, e.g. "resource.cu.created".
	EventType string

	// TenantID is the owning tenant. Always required.
	TenantID string

	// ResourceID is the primary entity involved (site_id, asset_id, cu_id,
	// point_id, job_id, …). Used as a component of the Kafka partition key to
	// guarantee ordering of events for the same resource.
	ResourceID string

	// Payload is a type-specific struct from platform/event/resource/events.go.
	// The publisher implementation is responsible for JSON-marshalling it.
	Payload any

	// Version is the monotonic version of this event's subject (nodes.version /
	// points.revision) after the change that produced it. 0 means unknown: the
	// event only invalidates a cache, or it predates versioned events.
	Version int64
}

// Validate ensures every event carries the fields the envelope requires, so an
// adapter can fail fast on malformed input instead of publishing an event
// without a tenant or type.
func (e ResourceEvent) Validate() error {
	if e.EventType == "" {
		return fmt.Errorf("resource event: event_type is required")
	}
	if e.TenantID == "" {
		return fmt.Errorf("resource event %s: tenant_id is required", e.EventType)
	}
	return nil
}

// ErrPublisherDisabled is returned when a publisher has no event bus configured
// and therefore cannot deliver anything. The OutboxRelay never publishes in that
// state (it checks Enabled first), so rows stay pending instead of being marked
// published.
var ErrPublisherDisabled = errors.New("event publisher: no event bus configured")

// PermanentError marks a publish failure that retrying can never fix: a payload
// that cannot be marshalled, or a message larger than the broker limit. The
// OutboxRelay moves such rows to the terminal 'dropped' state instead of
// retrying them forever, so a single poison event cannot starve the backlog
// behind it.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }

func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err so that IsPermanent reports true.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// IsPermanent reports whether err (or anything it wraps) is a PermanentError.
func IsPermanent(err error) bool {
	var target *PermanentError
	return errors.As(err, &target)
}

// ResourceEventPublisher is the outbound port for resource lifecycle events.
//
// Application-layer command handlers depend only on this interface; the Kafka
// producer satisfies it from the infrastructure / adapter side. Handlers never
// call it directly: they append outbox rows inside the business transaction and
// the OutboxRelay drains them through this port.
type ResourceEventPublisher interface {
	// Enabled reports whether Publish/PublishBatch actually deliver events.
	//
	// When false the relay must not claim outbox rows: events stay 'pending' and
	// are delivered once a broker is configured (at-least-once, nothing dropped).
	Enabled() bool

	// Publish delivers a single event and returns nil only once the broker has
	// acknowledged it.
	Publish(ctx context.Context, event ResourceEvent) error

	// PublishBatch delivers events in order and returns one outcome per event,
	// aligned by index: nil means the broker acknowledged that event, non-nil
	// means it did not (the relay retries, or drops it when IsPermanent).
	//
	// A non-nil error means the batch could not be attempted at all (context
	// cancelled, writer closed); no outcome is then meaningful and the caller
	// must retry every event. Nothing is reported as delivered unless the broker
	// acknowledged it, so a Kafka outage surfaces here instead of being hidden
	// behind a fire-and-forget async write.
	PublishBatch(ctx context.Context, events []ResourceEvent) ([]error, error)

	// Close flushes and releases the underlying transport.
	Close() error
}
