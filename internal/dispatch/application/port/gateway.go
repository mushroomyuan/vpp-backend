package port

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
)

// GatewayAcceptanceStatus describes the synchronous outcome of a Gateway
// ExecuteCommand call. It is an integration concern and must not leak into the
// domain layer.
//
// A successful call means only that gateway has recorded and accepted the
// command; the terminal result arrives via Kafka and/or GetCommandStatus.
type GatewayAcceptanceStatus int

const (
	// GatewayAccepted means Gateway recorded the command. The final result will
	// arrive asynchronously via Kafka (vpp.command.events) and can be queried
	// through GetCommandStatus.
	GatewayAccepted GatewayAcceptanceStatus = iota

	// GatewayRejected means this synchronous call was refused before accepting
	// the command. Dispatch must still confirm the negative decision with
	// AbandonUnacceptedCommand because an older in-flight call may accept the
	// same commandID afterwards.
	GatewayRejected
)

// GatewayExecuteResult is the synchronous response from GatewayPort.ExecuteCommand.
type GatewayExecuteResult struct {
	Status  GatewayAcceptanceStatus
	Message string // optional diagnostic text (rejection reason, etc.)
}

// GatewayCommandState is the gateway-owned execution state as reported by
// GetCommandStatus.
type GatewayCommandState int

const (
	// GatewayCommandNotFound means gateway has no record for this
	// (tenant, command_id) at this query. It is not a promise that no older
	// in-flight request can accept later; use AbandonUnacceptedCommand before
	// making the negative decision terminal.
	GatewayCommandNotFound GatewayCommandState = iota
	GatewayCommandAccepted
	GatewayCommandExecuting
	GatewayCommandSucceeded
	GatewayCommandFailed
)

// GatewayCommandStatus is the query result for one gateway command record.
type GatewayCommandStatus struct {
	State        GatewayCommandState
	ErrorCode    string
	ErrorMessage string
	AcceptedAt   *time.Time
	AckAt        *time.Time
	FinishedAt   *time.Time
	Version      int64
}

// GatewayPort is the application-layer port for dispatching a ControlCommand
// to the Gateway service and querying its persisted execution state.
type GatewayPort interface {
	// ExecuteCommand records a command with gateway. Success means accepted.
	// GatewayRejected rejects this call, but dispatch must still fence the
	// command ID with AbandonUnacceptedCommand before failing it. Any returned
	// error is an unknown outcome, never a business failure.
	ExecuteCommand(ctx context.Context, cmd *model.ControlCommand) (*GatewayExecuteResult, error)

	// GetCommandStatus reads the gateway-owned state for a command. A gRPC
	// NotFound is translated to GatewayCommandNotFound with a nil error; all
	// other failures (including transport errors) are returned as errors so the
	// caller never mistakes "query failed" for "never accepted".
	GetCommandStatus(ctx context.Context, tenantID, commandID string) (*GatewayCommandStatus, error)

	// AbandonUnacceptedCommand asks gateway to atomically record a negative
	// tombstone if no execution exists, or return the existing canonical record.
	// Only the returned terminal failed state (or an actual terminal execution)
	// lets dispatch fail the command. A transport error is not a negative proof.
	AbandonUnacceptedCommand(ctx context.Context, tenantID, commandID string) (*GatewayCommandStatus, error)
}
