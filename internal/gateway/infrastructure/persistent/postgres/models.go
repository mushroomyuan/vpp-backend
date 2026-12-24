package postgres

import "time"

// DeviceMappingModel is the GORM persistence model for the device_mappings table.
//
// The unique constraint (tenant_id, external_system, external_id) is enforced at
// the database level (see migrations/gateway/000001_init.up.sql); the GORM tag
// here is informational only.
type DeviceMappingModel struct {
	ID              string    `gorm:"column:id;primaryKey;type:varchar(36)"`
	TenantID        string    `gorm:"column:tenant_id;not null;index:idx_dm_tenant"`
	ExternalSystem  string    `gorm:"column:external_system;not null"`
	ExternalID      string    `gorm:"column:external_id;not null"`
	CUCode          string    `gorm:"column:cu_code;not null"`
	Status          string    `gorm:"column:status;not null;default:active"`
	ResourceVersion int64     `gorm:"column:resource_version;not null;default:0"`
	CreatedAt       time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt       time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

func (DeviceMappingModel) TableName() string { return "device_mappings" }

// CommandExecutionModel is the GORM persistence model for the
// command_executions table owned by gateway.
type CommandExecutionModel struct {
	CommandID      string     `gorm:"column:command_id;primaryKey;type:varchar(64)"`
	TenantID       string     `gorm:"column:tenant_id;not null"`
	CUCode         string     `gorm:"column:cu_code;not null"`
	PointKey       string     `gorm:"column:point_key;not null"`
	RequestHash    string     `gorm:"column:request_hash;not null"`
	ExternalSystem string     `gorm:"column:external_system;not null"`
	ExternalID     string     `gorm:"column:external_id;not null"`
	Status         string     `gorm:"column:status;not null"`
	ErrorCode      string     `gorm:"column:error_code;not null"`
	ErrorMessage   string     `gorm:"column:error_message;not null"`
	AcceptedAt     time.Time  `gorm:"column:accepted_at;not null"`
	AckAt          *time.Time `gorm:"column:ack_at"`
	FinishedAt     *time.Time `gorm:"column:finished_at"`
	UpdatedAt      time.Time  `gorm:"column:updated_at;not null"`
	Version        int64      `gorm:"column:version;not null"`

	ExecutionPlanVersion int16      `gorm:"column:execution_plan_version;not null"`
	TargetAddress        string     `gorm:"column:target_address;not null"`
	TargetValue          float64    `gorm:"column:target_value;not null"`
	AttemptCount         int        `gorm:"column:attempt_count;not null"`
	LeaseToken           *string    `gorm:"column:lease_token"`
	LeaseExpiresAt       *time.Time `gorm:"column:lease_expires_at"`
	NextAttemptAt        *time.Time `gorm:"column:next_attempt_at"`
	LastError            string     `gorm:"column:last_error;not null"`
}

func (CommandExecutionModel) TableName() string { return "command_executions" }

type CommandOutboxEventModel struct {
	ID            string     `gorm:"column:id;primaryKey;type:uuid"`
	CommandID     string     `gorm:"column:command_id;not null"`
	TenantID      string     `gorm:"column:tenant_id;not null"`
	EventType     string     `gorm:"column:event_type;not null"`
	Payload       []byte     `gorm:"column:payload;type:jsonb;not null"`
	OccurredAt    time.Time  `gorm:"column:occurred_at;not null"`
	Status        string     `gorm:"column:status;not null"`
	Attempts      int        `gorm:"column:attempts;not null"`
	NextAttemptAt time.Time  `gorm:"column:next_attempt_at;not null"`
	LastError     string     `gorm:"column:last_error;not null"`
	ClaimedAt     *time.Time `gorm:"column:claimed_at"`
	CreatedAt     time.Time  `gorm:"column:created_at;autoCreateTime"`
	PublishedAt   *time.Time `gorm:"column:published_at"`
	DroppedAt     *time.Time `gorm:"column:dropped_at"`
}

func (CommandOutboxEventModel) TableName() string { return "command_event_outbox" }
