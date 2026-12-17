package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	infrapg "github.com/mushroomyuan/vpp-backend/dispatch/infrastructure/persistent/postgres"
	"gorm.io/gorm"
)

// tenantIdempotencyConstraint is the partial unique index on dispatch_tasks.
const tenantIdempotencyConstraint = "uq_dispatch_tasks_tenant_idempotency"

// TaskRepositoryPostgres implements the aggregate port.TaskRepository.
type TaskRepositoryPostgres struct {
	repo     *infrapg.TaskRepository
	commands *infrapg.CommandRepository
	actions  *infrapg.ActionRepository
}

func NewTaskRepositoryPostgres(
	repo *infrapg.TaskRepository,
	commands *infrapg.CommandRepository,
	actions *infrapg.ActionRepository,
) *TaskRepositoryPostgres {
	if repo == nil {
		panic("NewTaskRepositoryPostgres: repo is required")
	}
	if commands == nil {
		panic("NewTaskRepositoryPostgres: commands repo is required")
	}
	if actions == nil {
		panic("NewTaskRepositoryPostgres: actions repo is required")
	}
	return &TaskRepositoryPostgres{repo: repo, commands: commands, actions: actions}
}

var _ port.TaskRepository = (*TaskRepositoryPostgres)(nil)

func (r *TaskRepositoryPostgres) Save(ctx context.Context, task *model.DispatchTask) error {
	// New aggregates start at version 1. Tests/seeders may construct a model
	// without setting Version; default it here so the stored row is always
	// usable for a subsequent version-guarded Apply.
	if task.Version == 0 {
		task.Version = 1
	}
	taskRow := taskDomainToDB(task)

	actions := make([]*infrapg.DispatchActionModel, 0, len(task.Actions))
	commands := make([]*infrapg.ControlCommandModel, 0)
	for _, action := range task.Actions {
		actions = append(actions, actionDomainToDB(action))
		for i, cmd := range action.Commands {
			cmdRow, err := commandDomainToDB(cmd, i)
			if err != nil {
				return fmt.Errorf("marshal command %s: %w", cmd.ID, err)
			}
			commands = append(commands, cmdRow)
		}
	}

	err := r.repo.CreateTaskTree(ctx, taskRow, actions, commands)
	if errors.Is(err, infrapg.ErrIdempotencyConflict) || isIdempotencyConflict(err) {
		return domain.ErrIdempotencyConflict
	}
	return err
}

// Apply atomically commits a mutation of the loaded aggregate. The task row is
// updated first with WHERE id=? AND version=?; a version mismatch aborts the
// whole transaction and surfaces domain.ErrVersionConflict. On success the
// in-memory task carries the committed version for subsequent CAS attempts.
func (r *TaskRepositoryPostgres) Apply(
	ctx context.Context,
	task *model.DispatchTask,
	changedCommands []*model.ControlCommand,
	changedActions []*model.DispatchAction,
) error {
	if task == nil {
		return fmt.Errorf("apply task mutation: task is nil")
	}
	expectedVersion := task.Version
	taskRow := taskDomainToDB(task)

	commandRows := make([]*infrapg.ControlCommandModel, 0, len(changedCommands))
	for _, cmd := range changedCommands {
		row, err := commandRuntimeToDB(cmd)
		if err != nil {
			return fmt.Errorf("marshal command %s result: %w", cmd.ID, err)
		}
		commandRows = append(commandRows, row)
	}
	actionRows := make([]*infrapg.DispatchActionModel, 0, len(changedActions))
	for _, action := range changedActions {
		actionRows = append(actionRows, actionDomainToDB(action))
	}

	err := r.repo.RunInTx(func(tx *gorm.DB) error {
		applied, err := r.repo.UpdateTaskRuntimeTx(ctx, tx, taskRow)
		if err != nil {
			return fmt.Errorf("update task %s: %w", task.ID, err)
		}
		if !applied {
			return domain.ErrVersionConflict
		}
		for _, row := range commandRows {
			applied, err := r.commands.UpdateCommandRuntimeTx(ctx, tx, row)
			if err != nil {
				return fmt.Errorf("update command %s: %w", row.ID, err)
			}
			if !applied {
				return fmt.Errorf("update command %s: %w", row.ID, gorm.ErrRecordNotFound)
			}
		}
		for _, row := range actionRows {
			applied, err := r.actions.UpdateActionStatusTx(ctx, tx, row)
			if err != nil {
				return fmt.Errorf("update action %s: %w", row.ID, err)
			}
			if !applied {
				return fmt.Errorf("update action %s: %w", row.ID, gorm.ErrRecordNotFound)
			}
		}
		return nil
	})
	if errors.Is(err, domain.ErrVersionConflict) {
		return domain.ErrVersionConflict
	}
	if err != nil {
		return err
	}
	task.Version = expectedVersion + 1
	return nil
}

func isIdempotencyConflict(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return pgErr.ConstraintName == tenantIdempotencyConstraint ||
			strings.Contains(pgErr.Message, tenantIdempotencyConstraint)
	}
	return strings.Contains(err.Error(), tenantIdempotencyConstraint)
}

func (r *TaskRepositoryPostgres) FindByID(ctx context.Context, id string) (*model.DispatchTask, error) {
	tree, err := r.repo.FindTaskByID(ctx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	return taskTreeToDomain(tree)
}

func (r *TaskRepositoryPostgres) FindByIdempotencyKey(ctx context.Context, tenantID, key string) (*model.DispatchTask, error) {
	tree, err := r.repo.FindTaskByIdempotencyKey(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(key))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	return taskTreeToDomain(tree)
}

func (r *TaskRepositoryPostgres) FindByCommandID(ctx context.Context, commandID string) (*model.DispatchTask, error) {
	tree, err := r.repo.FindTaskByCommandID(ctx, commandID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	return taskTreeToDomain(tree)
}

func (r *TaskRepositoryPostgres) FindDueForReconciliation(
	ctx context.Context,
	now time.Time,
) ([]*model.ControlCommand, error) {
	rows, err := r.repo.FindDueForReconciliation(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make([]*model.ControlCommand, 0, len(rows))
	for _, row := range rows {
		out = append(out, expiredCommandDBToDomain(row))
	}
	return out, nil
}

func (r *TaskRepositoryPostgres) FindDispatchableTaskIDs(ctx context.Context, limit int) ([]string, error) {
	return r.repo.FindDispatchableTaskIDs(ctx, limit)
}
