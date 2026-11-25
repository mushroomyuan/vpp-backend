package model

import "time"

// Outbox event row statuses.
const (
	OutboxStatusPending    = "pending"
	OutboxStatusPublishing = "publishing"
	OutboxStatusPublished  = "published"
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
	Attempts   int
	CreatedAt  time.Time
}
