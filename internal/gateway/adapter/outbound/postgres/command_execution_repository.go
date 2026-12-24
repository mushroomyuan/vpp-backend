package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	infrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
	gwevent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	"gorm.io/gorm"
)

// CommandExecutionRepositoryPostgres implements port.CommandExecutionRepository.
type CommandExecutionRepositoryPostgres struct {
	repo *infrapg.CommandExecutionRepository
}

func NewCommandExecutionRepositoryPostgres(repo *infrapg.CommandExecutionRepository) *CommandExecutionRepositoryPostgres {
	if repo == nil {
		panic("NewCommandExecutionRepositoryPostgres: repo is required")
	}
	return &CommandExecutionRepositoryPostgres{repo: repo}
}

var _ port.CommandExecutionRepository = (*CommandExecutionRepositoryPostgres)(nil)

func (r *CommandExecutionRepositoryPostgres) Claim(ctx context.Context, execution *model.CommandExecution) (bool, error) {
	return r.repo.ClaimCommandExecution(ctx, commandExecutionDomainToDB(execution))
}

func (r *CommandExecutionRepositoryPostgres) Get(
	ctx context.Context,
	tenantID, commandID string,
) (*model.CommandExecution, error) {
	row, err := r.repo.FindCommandExecution(ctx, tenantID, commandID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrCommandNotFound
	}
	if err != nil {
		return nil, err
	}
	return commandExecutionDBToDomain(row), nil
}

func (r *CommandExecutionRepositoryPostgres) Abandon(
	ctx context.Context,
	candidate *model.CommandExecution,
) (*model.CommandExecution, error) {
	event, err := commandTerminalOutboxModel(candidate)
	if err != nil {
		return nil, err
	}
	row, _, err := r.repo.AbandonCommandExecution(ctx, commandExecutionDomainToDB(candidate), event)
	if err != nil {
		return nil, err
	}
	if row.TenantID != candidate.TenantID {
		return nil, domain.ErrCommandConflict
	}
	return commandExecutionDBToDomain(row), nil
}

func (r *CommandExecutionRepositoryPostgres) ClaimNextDue(
	ctx context.Context,
	now time.Time,
	lease time.Duration,
) (*model.CommandExecution, bool, error) {
	row, claimed, err := r.repo.ClaimNextCommandExecution(ctx, now, lease)
	if err != nil || !claimed {
		return nil, claimed, err
	}
	return commandExecutionDBToDomain(row), true, nil
}

func (r *CommandExecutionRepositoryPostgres) CompleteTerminal(
	ctx context.Context,
	execution *model.CommandExecution,
	leaseToken string,
) (bool, error) {
	if !execution.IsTerminal() {
		return false, fmt.Errorf("invalid terminal state %q", execution.Status)
	}
	if leaseToken == "" {
		return false, fmt.Errorf("terminal transition requires a lease token")
	}
	event, err := commandTerminalOutboxModel(execution)
	if err != nil {
		return false, err
	}
	return r.repo.CompleteCommandExecutionTerminal(
		ctx, commandExecutionDomainToDB(execution), event, leaseToken,
	)
}

func (r *CommandExecutionRepositoryPostgres) ReleaseForRetry(
	ctx context.Context,
	execution *model.CommandExecution,
	leaseToken string,
	next time.Time,
	lastError string,
) (bool, error) {
	if leaseToken == "" {
		return false, fmt.Errorf("retry release requires a lease token")
	}
	return r.repo.ReleaseCommandExecutionLease(ctx, execution.CommandID, leaseToken, time.Now(), next, lastError)
}

func commandTerminalOutboxModel(execution *model.CommandExecution) (*infrapg.CommandOutboxEventModel, error) {
	if execution.FinishedAt == nil {
		return nil, fmt.Errorf("terminal command %s has no finished_at", execution.CommandID)
	}
	ackAt := execution.AckAt
	if execution.Status == model.CommandExecutionFailed {
		ackAt = execution.FinishedAt
	}
	payload, err := json.Marshal(gwevent.CommandCompletedPayload{
		TenantID:     execution.TenantID,
		CommandID:    execution.CommandID,
		CUCode:       execution.CUCode,
		Success:      execution.Status == model.CommandExecutionSucceeded,
		ErrorCode:    execution.ErrorCode,
		ErrorMessage: execution.ErrorMessage,
		AckAt:        ackAt,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal command completed outbox payload: %w", err)
	}
	return &infrapg.CommandOutboxEventModel{
		ID:            idgen.Must(),
		CommandID:     execution.CommandID,
		TenantID:      execution.TenantID,
		EventType:     gwevent.TypeCommandCompleted,
		Payload:       payload,
		OccurredAt:    *execution.FinishedAt,
		Status:        model.CommandOutboxStatusPending,
		NextAttemptAt: time.Now(),
	}, nil
}

func commandExecutionDomainToDB(e *model.CommandExecution) *infrapg.CommandExecutionModel {
	row := &infrapg.CommandExecutionModel{
		CommandID:            e.CommandID,
		TenantID:             e.TenantID,
		CUCode:               e.CUCode,
		PointKey:             e.PointKey,
		RequestHash:          e.RequestHash,
		ExternalSystem:       e.ExternalSystem,
		ExternalID:           e.ExternalID,
		Status:               string(e.Status),
		ErrorCode:            e.ErrorCode,
		ErrorMessage:         e.ErrorMessage,
		AcceptedAt:           e.AcceptedAt,
		AckAt:                e.AckAt,
		FinishedAt:           e.FinishedAt,
		UpdatedAt:            e.UpdatedAt,
		Version:              e.Version,
		ExecutionPlanVersion: e.ExecutionPlanVersion,
		TargetAddress:        e.TargetAddress,
		TargetValue:          e.TargetValue,
		AttemptCount:         e.AttemptCount,
		LeaseExpiresAt:       e.LeaseExpiresAt,
		NextAttemptAt:        e.NextAttemptAt,
		LastError:            e.LastError,
	}
	if e.LeaseToken != "" {
		token := e.LeaseToken
		row.LeaseToken = &token
	}
	return row
}

func commandExecutionDBToDomain(row *infrapg.CommandExecutionModel) *model.CommandExecution {
	e := &model.CommandExecution{
		CommandID:            row.CommandID,
		TenantID:             row.TenantID,
		CUCode:               row.CUCode,
		PointKey:             row.PointKey,
		RequestHash:          row.RequestHash,
		ExternalSystem:       row.ExternalSystem,
		ExternalID:           row.ExternalID,
		Status:               model.CommandExecutionStatus(row.Status),
		ErrorCode:            row.ErrorCode,
		ErrorMessage:         row.ErrorMessage,
		AcceptedAt:           row.AcceptedAt,
		AckAt:                row.AckAt,
		FinishedAt:           row.FinishedAt,
		UpdatedAt:            row.UpdatedAt,
		Version:              row.Version,
		ExecutionPlanVersion: row.ExecutionPlanVersion,
		TargetAddress:        row.TargetAddress,
		TargetValue:          row.TargetValue,
		AttemptCount:         row.AttemptCount,
		LeaseExpiresAt:       row.LeaseExpiresAt,
		NextAttemptAt:        row.NextAttemptAt,
		LastError:            row.LastError,
	}
	if row.LeaseToken != nil {
		e.LeaseToken = *row.LeaseToken
	}
	return e
}
