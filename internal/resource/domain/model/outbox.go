package model

import "time"

// Outbox event row statuses.
const (
	OutboxStatusPending    = "pending"
	OutboxStatusPublishing = "publishing"
	OutboxStatusPublished  = "published"
	// OutboxStatusDropped is terminal: the event can never be delivered
	// (unmarshalable payload, message larger than the broker limit). Keeping it
	// distinct from 'published' is what makes the outbox trustworthy: an
	// operator can tell "delivered" from "given up on", and an alert can fire on
	// dropped rows alone.
	OutboxStatusDropped = "dropped"
)

// OutboxEvent is one claimed resource_event_outbox row, as seen by the
// OutboxRelay. Payload is the raw JSON document stored at write time; the
// Kafka publisher re-marshals it into the event envelope unchanged.
type OutboxEvent struct {
	ID         string
	TenantID   string
	EventType  string
	ResourceID string
	Payload    []byte
	// SubjectVersion is the version stamped at write time (0 = unknown).
	SubjectVersion int64
	Attempts       int
	CreatedAt      time.Time
}

// OutboxBacklog describes the undelivered tail of the outbox: how many rows are
// still pending and when the oldest one was written. The relay exports it as a
// gauge so a Kafka outage (or an unconfigured broker) shows up as a growing
// number instead of silent accumulation.
type OutboxBacklog struct {
	Pending int64
	// OldestCreatedAt is nil when nothing is pending.
	OldestCreatedAt *time.Time
}
