package model

import "time"

const (
	CommandOutboxStatusPending    = "pending"
	CommandOutboxStatusPublishing = "publishing"
	CommandOutboxStatusPublished  = "published"
	CommandOutboxStatusDropped    = "dropped"
)

type CommandOutboxEvent struct {
	ID         string
	CommandID  string
	TenantID   string
	EventType  string
	Payload    []byte
	OccurredAt time.Time
	Attempts   int
	CreatedAt  time.Time
}

type CommandOutboxBacklog struct {
	Pending         int64
	OldestCreatedAt *time.Time
}
