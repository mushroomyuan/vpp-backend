package postgres

import (
	"context"
	"errors"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	infrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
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

func (r *CommandExecutionRepositoryPostgres) UpdateState(
	ctx context.Context,
	execution *model.CommandExecution,
	expected model.CommandExecutionStatus,
) (bool, error) {
	row := commandExecutionDomainToDB(execution)
	return r.repo.UpdateCommandExecutionState(ctx, row, string(expected))
}

func commandExecutionDomainToDB(e *model.CommandExecution) *infrapg.CommandExecutionModel {
	return &infrapg.CommandExecutionModel{
		CommandID:      e.CommandID,
		TenantID:       e.TenantID,
		CUCode:         e.CUCode,
		PointKey:       e.PointKey,
		RequestHash:    e.RequestHash,
		ExternalSystem: e.ExternalSystem,
		ExternalID:     e.ExternalID,
		Status:         string(e.Status),
		ErrorCode:      e.ErrorCode,
		ErrorMessage:   e.ErrorMessage,
		AcceptedAt:     e.AcceptedAt,
		AckAt:          e.AckAt,
		FinishedAt:     e.FinishedAt,
		UpdatedAt:      e.UpdatedAt,
		Version:        e.Version,
	}
}

func commandExecutionDBToDomain(row *infrapg.CommandExecutionModel) *model.CommandExecution {
	return &model.CommandExecution{
		CommandID:      row.CommandID,
		TenantID:       row.TenantID,
		CUCode:         row.CUCode,
		PointKey:       row.PointKey,
		RequestHash:    row.RequestHash,
		ExternalSystem: row.ExternalSystem,
		ExternalID:     row.ExternalID,
		Status:         model.CommandExecutionStatus(row.Status),
		ErrorCode:      row.ErrorCode,
		ErrorMessage:   row.ErrorMessage,
		AcceptedAt:     row.AcceptedAt,
		AckAt:          row.AckAt,
		FinishedAt:     row.FinishedAt,
		UpdatedAt:      row.UpdatedAt,
		Version:        row.Version,
	}
}
