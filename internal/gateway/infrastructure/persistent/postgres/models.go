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
}

func (CommandExecutionModel) TableName() string { return "command_executions" }
