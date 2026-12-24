package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CommandExecutionStatus is the gateway-owned lifecycle of an accepted command.
type CommandExecutionStatus string

const (
	CommandExecutionAccepted  CommandExecutionStatus = "accepted"
	CommandExecutionExecuting CommandExecutionStatus = "executing"
	CommandExecutionSucceeded CommandExecutionStatus = "succeeded"
	CommandExecutionFailed    CommandExecutionStatus = "failed"
)

// CommandExecution is the durable record of one accepted control command.
// Gateway owns this record; dispatch consumes its terminal events and queries
// it to reconcile missing results.
type CommandExecution struct {
	CommandID      string
	TenantID       string
	CUCode         string
	PointKey       string
	RequestHash    string
	ExternalSystem string
	ExternalID     string
	// TargetAddress/TargetValue are the immutable, already-translated EMS
	// delivery plan. The worker uses them after mapping/bindings may have changed.
	TargetAddress        string
	TargetValue          float64
	ExecutionPlanVersion int16
	Status               CommandExecutionStatus
	ErrorCode            string
	ErrorMessage         string
	AcceptedAt           time.Time
	AckAt                *time.Time
	FinishedAt           *time.Time
	UpdatedAt            time.Time
	Version              int64

	// Worker bookkeeping; not part of the public command contract.
	AttemptCount   int
	LeaseToken     string
	LeaseExpiresAt *time.Time
	NextAttemptAt  *time.Time
	LastError      string
}

// NewCommandExecution builds a freshly claimed execution record.
func NewCommandExecution(
	commandID, tenantID, cuCode, pointKey, requestHash, externalSystem, externalID string,
	acceptedAt time.Time,
) (*CommandExecution, error) {
	e := &CommandExecution{
		CommandID:      commandID,
		TenantID:       tenantID,
		CUCode:         cuCode,
		PointKey:       pointKey,
		RequestHash:    requestHash,
		ExternalSystem: externalSystem,
		ExternalID:     externalID,
		Status:         CommandExecutionAccepted,
		AcceptedAt:     acceptedAt,
		UpdatedAt:      acceptedAt,
		Version:        1,
	}
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return e, nil
}

// NewAbandonedCommandExecution builds the terminal tombstone written by
// AbandonUnacceptedCommand when no execution record exists. The reserved
// request hash deliberately never matches a real ExecuteCommand request: the
// command ID is retired and a late request must not execute it.
func NewAbandonedCommandExecution(commandID, tenantID string, now time.Time) *CommandExecution {
	sum := sha256.Sum256([]byte("gateway_not_accepted:" + tenantID + ":" + commandID))
	finished := now
	return &CommandExecution{
		CommandID: commandID, TenantID: tenantID, RequestHash: hex.EncodeToString(sum[:]),
		Status: CommandExecutionFailed, ErrorCode: "gateway_not_accepted",
		ErrorMessage: "gateway did not accept this command before it was abandoned",
		AcceptedAt:   now, FinishedAt: &finished, UpdatedAt: now, Version: 1,
	}
}

func (e *CommandExecution) Validate() error {
	if strings.TrimSpace(e.CommandID) == "" {
		return errors.New("domain: command_id is required")
	}
	if strings.TrimSpace(e.TenantID) == "" {
		return errors.New("domain: tenant_id is required")
	}
	if strings.TrimSpace(e.CUCode) == "" {
		return errors.New("domain: cu_code is required")
	}
	if strings.TrimSpace(e.PointKey) == "" {
		return errors.New("domain: point_key is required")
	}
	if strings.TrimSpace(e.RequestHash) == "" {
		return errors.New("domain: request_hash is required")
	}
	if strings.TrimSpace(e.ExternalSystem) == "" {
		return errors.New("domain: external_system is required")
	}
	if strings.TrimSpace(e.ExternalID) == "" {
		return errors.New("domain: external_id is required")
	}
	switch e.Status {
	case CommandExecutionAccepted, CommandExecutionExecuting, CommandExecutionSucceeded, CommandExecutionFailed:
	default:
		return fmt.Errorf("domain: unknown command execution status %q", e.Status)
	}
	if e.AcceptedAt.IsZero() {
		return errors.New("domain: accepted_at is required")
	}
	if e.Version <= 0 {
		return errors.New("domain: version must be positive")
	}
	return nil
}

// MarkExecuting transitions accepted → executing.
func (e *CommandExecution) MarkExecuting(now time.Time) error {
	if e.Status != CommandExecutionAccepted {
		return fmt.Errorf("domain: command %s cannot start executing from %q", e.CommandID, e.Status)
	}
	e.Status = CommandExecutionExecuting
	e.UpdatedAt = now
	return nil
}

// MarkSucceeded transitions executing → succeeded and records the ack time.
func (e *CommandExecution) MarkSucceeded(ackAt time.Time) error {
	if e.Status != CommandExecutionExecuting {
		return fmt.Errorf("domain: command %s cannot succeed from %q", e.CommandID, e.Status)
	}
	e.Status = CommandExecutionSucceeded
	e.ErrorCode = ""
	e.ErrorMessage = ""
	e.AckAt = &ackAt
	e.FinishedAt = &ackAt
	e.UpdatedAt = ackAt
	return nil
}

// MarkFailed transitions executing → failed and records the failure details.
func (e *CommandExecution) MarkFailed(errorCode, errorMessage string, finishedAt time.Time) error {
	if e.Status != CommandExecutionExecuting {
		return fmt.Errorf("domain: command %s cannot fail from %q", e.CommandID, e.Status)
	}
	e.Status = CommandExecutionFailed
	e.ErrorCode = errorCode
	e.ErrorMessage = errorMessage
	e.FinishedAt = &finishedAt
	e.UpdatedAt = finishedAt
	return nil
}

// IsTerminal reports whether the execution can no longer change.
func (e *CommandExecution) IsTerminal() bool {
	return e.Status == CommandExecutionSucceeded || e.Status == CommandExecutionFailed
}
