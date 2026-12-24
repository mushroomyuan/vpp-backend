package domain

import "errors"

var (
	// ErrMappingNotFound is returned when no DeviceMapping matches the lookup key.
	ErrMappingNotFound = errors.New("device mapping not found")

	// ErrMappingDisabled is returned when a mapping exists but its status is disabled.
	// Callers should treat this as a rejection, not a retry trigger.
	ErrMappingDisabled = errors.New("device mapping is disabled")

	// ErrMappingConflict is returned when a Create would violate the unique constraint
	// (tenant_id, external_system, external_id).
	ErrMappingConflict = errors.New("device mapping already exists for this external ID")

	// ErrCommandRejected means the command was not sent. The binding was missing,
	// stale, duplicated, not writable, out of bounds, or not reversible.
	ErrCommandRejected = errors.New("command rejected")

	// ErrCommandNotFound is returned when no command execution record matches
	// the lookup key (or it belongs to another tenant).
	ErrCommandNotFound = errors.New("command execution not found")

	// ErrCommandConflict means the command ID was already used with a different
	// tenant or request. The existing execution must not be repeated.
	ErrCommandConflict = errors.New("command id already used with a different request")

	// ErrEMSNotIdempotent means the target adapter cannot guarantee repeated
	// submissions with one commandID are safe. Such commands must not enter the
	// automatic retry path.
	ErrEMSNotIdempotent = errors.New("external system does not support idempotent command submission")
)
