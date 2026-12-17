package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrIdempotencyConflict is returned when a task insert loses the
// (tenant_id, idempotency_key) race. The adapter maps it to the domain error.
var ErrIdempotencyConflict = errors.New("dispatch task idempotency conflict")

// TaskRepository provides raw GORM access to dispatch_tasks and the nested
// action/command rows needed to load or create a full task tree.
// It operates exclusively on *Model types; domain conversion lives in the adapter.
type TaskRepository struct {
	pg *Postgres
}

func NewTaskRepository(pg *Postgres) *TaskRepository {
	return &TaskRepository{pg: pg}
}

// RunInTx runs fn inside one database transaction. The adapter uses it to
// orchestrate Apply: one version-guarded task update plus the changed command
// and action rows, committed or rolled back atomically.
func (r *TaskRepository) RunInTx(fn func(tx *gorm.DB) error) error {
	return r.pg.StartTransaction(fn)
}

// CreateTaskTree inserts the task, all actions, and all commands in a single
// transaction. Callers must supply a complete tree; partial trees are rejected
// by the domain layer before reaching this method.
func (r *TaskRepository) CreateTaskTree(
	ctx context.Context,
	task *DispatchTaskModel,
	actions []*DispatchActionModel,
	commands []*ControlCommandModel,
) (err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.CreateTaskTree", task.ID)
	defer func() { deferLog(nil, &err) }()

	return r.pg.StartTransaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		insert := tx
		if task.IdempotencyKey != nil && *task.IdempotencyKey != "" {
			// Partial unique index: a lost race inserts nothing and leaves the winner's row.
			insert = tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "tenant_id"}, {Name: "idempotency_key"}},
				TargetWhere: clause.Where{Exprs: []clause.Expression{
					clause.Expr{SQL: "idempotency_key IS NOT NULL AND idempotency_key <> ''"},
				}},
				DoNothing: true,
			})
		}
		result := insert.Create(task)
		if result.Error != nil {
			return fmt.Errorf("insert dispatch_task: %w", result.Error)
		}
		if task.IdempotencyKey != nil && *task.IdempotencyKey != "" && result.RowsAffected == 0 {
			return ErrIdempotencyConflict
		}
		if len(actions) > 0 {
			if err := tx.Create(&actions).Error; err != nil {
				return fmt.Errorf("insert dispatch_actions: %w", err)
			}
		}
		if len(commands) > 0 {
			if err := tx.Create(&commands).Error; err != nil {
				return fmt.Errorf("insert control_commands: %w", err)
			}
		}
		return nil
	})
}

// UpdateTaskRuntimeTx writes the task runtime fields and bumps the aggregate
// version, guarded by the expected version carried in task.Version.
//
// It returns applied=false when the row exists but the version no longer
// matches (a concurrent writer won); the caller translates that into
// domain.ErrVersionConflict and rolls the transaction back. A missing row is
// also reported as applied=false.
func (r *TaskRepository) UpdateTaskRuntimeTx(
	ctx context.Context,
	tx *gorm.DB,
	task *DispatchTaskModel,
) (applied bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.UpdateTaskRuntimeTx", task.ID)
	defer func() { deferLog(nil, &err) }()

	result := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&DispatchTaskModel{}).
		Where("id = ? AND version = ?", task.ID, task.Version).
		Updates(map[string]any{
			"status":      task.Status,
			"started_at":  task.StartedAt,
			"finished_at": task.FinishedAt,
			"version":     gorm.Expr("version + 1"),
		})
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// FindTaskByID loads the complete task tree (task + actions + commands).
// Actions are ordered by sequence ascending; commands within each action by sequence.
// Returns gorm.ErrRecordNotFound when the task does not exist.
func (r *TaskRepository) FindTaskByID(ctx context.Context, id string) (tree *TaskTree, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.FindTaskByID", id)
	defer func() { deferLog(tree, &err) }()

	return r.loadTaskTree(ctx, "id = ?", id)
}

// FindTaskByIdempotencyKey loads the task tree stored for one tenant and key.
// Returns gorm.ErrRecordNotFound when no row matches.
func (r *TaskRepository) FindTaskByIdempotencyKey(ctx context.Context, tenantID, key string) (tree *TaskTree, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.FindTaskByIdempotencyKey", tenantID)
	defer func() { deferLog(tree, &err) }()

	if tenantID == "" || key == "" {
		return nil, gorm.ErrRecordNotFound
	}
	return r.loadTaskTree(ctx, "tenant_id = ? AND idempotency_key = ?", tenantID, key)
}

// FindTaskByCommandID loads the complete task tree for the task that owns the
// given command ID. Returns gorm.ErrRecordNotFound when the command (or its
// parent task) does not exist.
func (r *TaskRepository) FindTaskByCommandID(ctx context.Context, commandID string) (tree *TaskTree, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.FindTaskByCommandID", commandID)
	defer func() { deferLog(tree, &err) }()

	var taskID string
	err = r.pg.DB().WithContext(ctx).
		Table("control_commands").
		Select("dispatch_actions.task_id").
		Joins("JOIN dispatch_actions ON dispatch_actions.id = control_commands.action_id").
		Where("control_commands.id = ?", commandID).
		Scan(&taskID).Error
	if err != nil {
		return nil, err
	}
	if taskID == "" {
		return nil, gorm.ErrRecordNotFound
	}
	return r.loadTaskTree(ctx, "id = ?", taskID)
}

// loadTaskTree reads task, actions and commands in one read-only REPEATABLE
// READ transaction. A consistent snapshot is required for the optimistic
// concurrency protocol: the version used for CAS and the command/action rows
// must come from the same aggregate state. Without it a load interleaved with
// a writer could observe task.Version=v and commands from v+1, producing false
// invalid-transition errors.
func (r *TaskRepository) loadTaskTree(ctx context.Context, where string, args ...any) (*TaskTree, error) {
	var (
		task     DispatchTaskModel
		actions  []*DispatchActionModel
		commands []*ControlCommandModel
	)
	err := r.pg.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where(where, args...).First(&task).Error; err != nil {
			return err
		}

		if err := tx.Where("task_id = ?", task.ID).
			Order("sequence ASC").
			Find(&actions).Error; err != nil {
			return err
		}

		actionIDs := make([]string, 0, len(actions))
		for _, a := range actions {
			actionIDs = append(actionIDs, a.ID)
		}
		if len(actionIDs) > 0 {
			if err := tx.Where("action_id IN ?", actionIDs).
				Order("action_id ASC, sequence ASC").
				Find(&commands).Error; err != nil {
				return err
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return &TaskTree{
		Task:     &task,
		Actions:  actions,
		Commands: commands,
	}, nil
}

// FindDueForReconciliation returns commands whose status is dispatching or
// sending and whose next-check time has arrived, restricted to running tasks.
// Only columns needed by the reconciler are selected; the caller then loads the
// full aggregate via FindTaskByCommandID.
func (r *TaskRepository) FindDueForReconciliation(ctx context.Context, now time.Time) (results []*ControlCommandModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.FindDueForReconciliation", now)
	defer func() { deferLog(results, &err) }()

	err = r.pg.DB().WithContext(ctx).
		Table("control_commands AS c").
		Select("c.id", "c.action_id", "c.tenant_id", "c.status", "c.deadline_at").
		Joins("JOIN dispatch_actions AS a ON a.id = c.action_id").
		Joins("JOIN dispatch_tasks AS t ON t.id = a.task_id").
		Where("c.status IN ?", []string{"dispatching", "sending"}).
		Where("c.deadline_at IS NOT NULL AND c.deadline_at <= ?", now).
		Where("t.status = ?", "running").
		Order("c.deadline_at ASC").
		Find(&results).Error
	return
}

// FindDispatchableTaskIDs returns distinct IDs of running tasks that have a
// Pending command in a running action. The reconciler uses it to recover
// continuations left behind by a crash or CAS conflict. Ordering is stable so a
// bounded batch makes progress without relying on database row order.
func (r *TaskRepository) FindDispatchableTaskIDs(ctx context.Context, limit int) (ids []string, err error) {
	_, deferLog := logging.WhenDB(ctx, "TaskRepository.FindDispatchableTaskIDs", limit)
	defer func() { deferLog(ids, &err) }()

	if limit <= 0 {
		limit = 100
	}
	var rows []struct {
		TaskID string `gorm:"column:task_id"`
	}
	err = r.pg.DB().WithContext(ctx).
		Table("control_commands AS c").
		Select("DISTINCT a.task_id AS task_id").
		Joins("JOIN dispatch_actions AS a ON a.id = c.action_id").
		Joins("JOIN dispatch_tasks AS t ON t.id = a.task_id").
		Where("c.status = ?", "pending").
		Where("a.status = ?", "running").
		Where("t.status = ?", "running").
		Order("a.task_id ASC").
		Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	ids = make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.TaskID)
	}
	return ids, nil
}
