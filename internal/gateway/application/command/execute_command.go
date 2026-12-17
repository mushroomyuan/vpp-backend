package command

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/binding"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"github.com/sirupsen/logrus"
)

// ExecuteCommand is triggered by the dispatch service (via gRPC in production,
// or via HTTP for testing). It translates an internal CUCode to an external
// device identifier, inverse-converts the canonical setpoint, and forwards
// the device address and raw value to the EMSClient.
//
// Every accepted command is persisted as a CommandExecution before it is sent
// to the EMS adapter. The command ID is the idempotency key: a duplicate call
// returns the recorded state and never calls the adapter again.
type ExecuteCommand struct {
	CommandID string
	TenantID  string
	CUCode    string
	// PointKey is the canonical MetricID. Dispatch still uses this wire name.
	PointKey string
	// Value is the canonical setpoint. Bool maps to 0/1 before this handler.
	// String values are rejected before reaching this handler.
	Value float64
	// BindingRevision is the revision the caller planned against.
	// Zero means the caller did not send one. A positive value must match.
	BindingRevision int64
}

// ExecuteCommandResult carries the external device ID that was actually targeted,
// useful for audit logging by the caller.
type ExecuteCommandResult struct {
	ExternalSystem string
	ExternalID     string
}

type ExecuteCommandHandler = decorator.CommandHandler[ExecuteCommand, *ExecuteCommandResult]

type executeCommandHandler struct {
	mappingRepo port.MappingRepository
	bindings    PointBindings
	emsClient   port.EMSClient
	publisher   port.CommandEventPublisher
	executions  port.CommandExecutionRepository
	metrics     decorator.MetricsClient
}

func NewExecuteCommandHandler(
	mappingRepo port.MappingRepository,
	bindings PointBindings,
	emsClient port.EMSClient,
	publisher port.CommandEventPublisher,
	executions port.CommandExecutionRepository,
	metricsClient decorator.MetricsClient,
) ExecuteCommandHandler {
	if mappingRepo == nil {
		panic("NewExecuteCommandHandler: mappingRepo is required")
	}
	if bindings == nil {
		panic("NewExecuteCommandHandler: bindings are required")
	}
	if emsClient == nil {
		panic("NewExecuteCommandHandler: emsClient is required")
	}
	if publisher == nil {
		panic("NewExecuteCommandHandler: publisher is required")
	}
	if executions == nil {
		panic("NewExecuteCommandHandler: executions is required")
	}
	return decorator.ApplyCommandDecorators[ExecuteCommand, *ExecuteCommandResult](
		executeCommandHandler{
			mappingRepo: mappingRepo,
			bindings:    bindings,
			emsClient:   emsClient,
			publisher:   publisher,
			executions:  executions,
			metrics:     metricsClient,
		},
		metricsClient,
	)
}

func (h executeCommandHandler) Handle(ctx context.Context, cmd ExecuteCommand) (*ExecuteCommandResult, error) {
	if strings.TrimSpace(cmd.TenantID) == "" {
		return nil, fmt.Errorf("tenant_id is required")
	}
	if strings.TrimSpace(cmd.CUCode) == "" {
		return nil, fmt.Errorf("cu_code is required")
	}
	if strings.TrimSpace(cmd.PointKey) == "" {
		return nil, fmt.Errorf("point_key is required")
	}
	if strings.TrimSpace(cmd.CommandID) == "" {
		return nil, fmt.Errorf("command_id is required")
	}

	requestHash := commandRequestHash(cmd)

	// Check for an existing execution before consulting current mappings and
	// bindings: a mapping may have been disabled or changed after the command
	// was accepted, and that must not turn an idempotent retry into a new
	// rejection. Only a command that has never been accepted reaches mapping
	// validation and the claim below.
	existing, err := h.executions.Get(ctx, cmd.TenantID, cmd.CommandID)
	switch {
	case err == nil:
		return h.handleDuplicate(ctx, cmd, existing, requestHash)
	case errors.Is(err, domain.ErrCommandNotFound):
		// Not accepted yet; continue with validation and claiming.
	default:
		return nil, fmt.Errorf("lookup command execution: %w", err)
	}

	mapping, err := h.mappingRepo.GetByCUCode(ctx, cmd.TenantID, cmd.CUCode)
	if err != nil {
		if errors.Is(err, domain.ErrMappingNotFound) {
			return nil, domain.ErrMappingNotFound
		}
		return nil, fmt.Errorf("lookup mapping for cu_code %s: %w", cmd.CUCode, err)
	}
	if !mapping.IsActive() {
		return nil, domain.ErrMappingDisabled
	}

	snap, origin, err := h.bindings.Load(ctx, mapping.TenantID, mapping.CUCode)
	if err != nil {
		return nil, fmt.Errorf("load point bindings: %w", err)
	}
	setpoint, err := binding.TranslateDownlink(snap, origin, cmd.PointKey, cmd.Value, cmd.BindingRevision)
	if err != nil {
		var rejected *binding.DownlinkError
		if errors.As(err, &rejected) {
			h.countDownlink("rejected")
			logging.Warnf(ctx, logrus.Fields{
				"component":  "ExecuteCommand",
				"tenant_id":  mapping.TenantID,
				"cu_code":    mapping.CUCode,
				"metric_id":  strings.TrimSpace(cmd.PointKey),
				"command_id": cmd.CommandID,
				"reason":     string(rejected.Reason),
			}, "downlink command rejected")
			return nil, fmt.Errorf("%w: %s", domain.ErrCommandRejected, rejected.Reason)
		}
		return nil, err
	}

	acceptedAt := time.Now()
	execution, err := model.NewCommandExecution(
		cmd.CommandID, cmd.TenantID, cmd.CUCode, cmd.PointKey, requestHash,
		mapping.ExternalSystem, mapping.ExternalID, acceptedAt,
	)
	if err != nil {
		return nil, err
	}
	inserted, err := h.executions.Claim(ctx, execution)
	if err != nil {
		return nil, fmt.Errorf("claim command execution: %w", err)
	}
	if !inserted {
		// Another call won the claim between our initial lookup and this insert.
		// Load its record and take the duplicate path; never call EMS twice.
		existing, getErr := h.executions.Get(ctx, cmd.TenantID, cmd.CommandID)
		if getErr != nil {
			if errors.Is(getErr, domain.ErrCommandNotFound) {
				// The command_id exists under another tenant. Do not reveal it.
				return nil, fmt.Errorf("%w: %s", domain.ErrCommandConflict, cmd.CommandID)
			}
			return nil, fmt.Errorf("load existing command execution: %w", getErr)
		}
		return h.handleDuplicate(ctx, cmd, existing, requestHash)
	}

	if err := execution.MarkExecuting(time.Now()); err != nil {
		return nil, err
	}
	applied, err := h.executions.UpdateState(ctx, execution, model.CommandExecutionAccepted)
	if err != nil {
		return nil, fmt.Errorf("mark command executing: %w", err)
	}
	if !applied {
		return nil, fmt.Errorf("mark command executing: command %s changed concurrently", cmd.CommandID)
	}

	if err := h.emsClient.SendCommand(
		ctx, cmd.CommandID, mapping.ExternalSystem, mapping.ExternalID, setpoint.ExternalAddress, setpoint.Raw,
	); err != nil {
		h.recordEMSFailure(ctx, execution, err)
		return nil, fmt.Errorf("send command to ems: %w", err)
	}
	h.countDownlink("sent")

	// v1 ems_log is synchronous: capture the ack time, persist the terminal
	// record, then publish CommandCompleted so Dispatch can advance via Kafka.
	// Duplicate calls on a succeeded record re-publish this event.
	ackAt := time.Now()
	if err := execution.MarkSucceeded(ackAt); err != nil {
		return nil, err
	}
	applied, err = h.executions.UpdateState(ctx, execution, model.CommandExecutionExecuting)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
			"error":      err.Error(),
		}, "persist command success failed")
		return nil, fmt.Errorf("persist command success: %w", err)
	}
	if !applied {
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
		}, "persist command success: state changed concurrently")
		return nil, fmt.Errorf("persist command success: command %s changed concurrently", cmd.CommandID)
	}

	h.publishCompleted(ctx, execution)

	return &ExecuteCommandResult{
		ExternalSystem: mapping.ExternalSystem,
		ExternalID:     mapping.ExternalID,
	}, nil
}

// handleDuplicate answers a repeated ExecuteCommand without touching the EMS.
// A succeeded record re-publishes its stored terminal event so an older
// dispatch that retried after a lost event can still converge; after stage 2
// dispatch will query the record instead of relying on that replay.
func (h executeCommandHandler) handleDuplicate(
	ctx context.Context,
	cmd ExecuteCommand,
	existing *model.CommandExecution,
	requestHash string,
) (*ExecuteCommandResult, error) {
	if existing.RequestHash != requestHash {
		return nil, fmt.Errorf("%w: %s", domain.ErrCommandConflict, cmd.CommandID)
	}
	switch existing.Status {
	case model.CommandExecutionAccepted, model.CommandExecutionExecuting:
		return duplicateResult(existing), nil
	case model.CommandExecutionSucceeded:
		h.publishCompleted(ctx, existing)
		return duplicateResult(existing), nil
	case model.CommandExecutionFailed:
		message := existing.ErrorMessage
		if message == "" {
			message = existing.ErrorCode
		}
		if message == "" {
			message = "command execution failed"
		}
		return nil, fmt.Errorf("command %s previously failed: %s", existing.CommandID, message)
	default:
		return nil, fmt.Errorf("command %s has unknown execution status %q", existing.CommandID, existing.Status)
	}
}

func duplicateResult(execution *model.CommandExecution) *ExecuteCommandResult {
	return &ExecuteCommandResult{
		ExternalSystem: execution.ExternalSystem,
		ExternalID:     execution.ExternalID,
	}
}

// recordEMSFailure persists the failed terminal state. A failure to persist is
// logged and does not replace the original EMS error returned to the caller;
// the record may remain executing and is recovered in a later phase.
func (h executeCommandHandler) recordEMSFailure(
	ctx context.Context,
	execution *model.CommandExecution,
	sendErr error,
) {
	if err := execution.MarkFailed("ems_send_failed", sendErr.Error(), time.Now()); err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
			"error":      err.Error(),
		}, "mark command failed failed")
		return
	}
	applied, err := h.executions.UpdateState(ctx, execution, model.CommandExecutionExecuting)
	if err != nil {
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
			"error":      err.Error(),
		}, "persist command failure failed")
		return
	}
	if !applied {
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
		}, "persist command failure: state changed concurrently")
	}
}

func (h executeCommandHandler) publishCompleted(ctx context.Context, execution *model.CommandExecution) {
	ackAt := execution.AckAt
	if ackAt == nil {
		ackAt = execution.FinishedAt
	}
	if err := h.publisher.PublishCommandCompleted(ctx, port.CommandCompletedEvent{
		TenantID:  execution.TenantID,
		CommandID: execution.CommandID,
		CUCode:    execution.CUCode,
		Success:   true,
		AckAt:     ackAt,
	}); err != nil {
		// Best-effort in stage 1: the terminal record is durable, and a later
		// duplicate ExecuteCommand can re-publish this event. Stage 3 moves
		// terminal publication to an outbox with a synchronous broker ack.
		logging.Errorf(ctx, logrus.Fields{
			"component":  "ExecuteCommand",
			"command_id": execution.CommandID,
			"tenant_id":  execution.TenantID,
			"error":      err.Error(),
		}, "publish CommandCompleted failed")
	}
}

// commandRequestHash associates a command ID with the immutable request fields
// so reusing the ID with a different command becomes a conflict instead of a
// silent replay of the old result. Length prefixes keep concatenations
// unambiguous; the numeric value is hashed as its IEEE-754 bit pattern.
func commandRequestHash(cmd ExecuteCommand) string {
	h := sha256.New()
	writeString := func(s string) {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(s)))
		h.Write(length[:])
		h.Write([]byte(s))
	}
	writeString(cmd.TenantID)
	writeString(cmd.CUCode)
	writeString(cmd.PointKey)
	var value [8]byte
	binary.BigEndian.PutUint64(value[:], math.Float64bits(cmd.Value))
	h.Write(value[:])
	return hex.EncodeToString(h.Sum(nil))
}

func (h executeCommandHandler) countDownlink(status string) {
	if h.metrics == nil {
		return
	}
	h.metrics.Count("downlink", "command", status)
}
