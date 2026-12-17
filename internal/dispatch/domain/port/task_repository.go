package port

import (
	"context"
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
)

// TaskRepository is the only application-facing repository port for the
// DispatchTask aggregate. Every semantic mutation after Save goes through
// Apply, which guards on task.Version: this is the single write entry point so
// no caller can silently bypass optimistic concurrency.
type TaskRepository interface {
	// Save persists the complete Task tree (Task + Actions + Commands) in a
	// single operation. Called exactly once per task at creation time. The
	// adapter writes Version from the model (new tasks must carry Version 1).
	Save(ctx context.Context, task *model.DispatchTask) error

	// Apply atomically persists a mutation already applied in-memory to the
	// aggregate snapshot. task.Version is the expected version loaded with the
	// snapshot; the implementation must:
	//   - in one transaction, UPDATE dispatch_tasks ... version = version + 1
	//     WHERE id = ? AND version = ? (RowsAffected == 0 → ErrVersionConflict)
	//   - write the changed command rows (runtime fields) and changed action
	//     statuses in that same transaction
	//   - on success, set task.Version to the committed new version
	// Any conflict rolls the whole transaction back.
	Apply(ctx context.Context, task *model.DispatchTask, changedCommands []*model.ControlCommand, changedActions []*model.DispatchAction) error

	// FindByID loads the complete Task tree including all Actions and Commands.
	// Reads must be one consistent snapshot so Version and the tree match.
	FindByID(ctx context.Context, id string) (*model.DispatchTask, error)

	// FindByIdempotencyKey loads the task previously stored for this tenant and
	// key. Returns domain.ErrTaskNotFound when the key is empty or no task exists.
	FindByIdempotencyKey(ctx context.Context, tenantID, key string) (*model.DispatchTask, error)

	// FindByCommandID loads the complete Task tree for the task that owns the
	// given CommandID. Used by result handling and reconciliation.
	FindByCommandID(ctx context.Context, commandID string) (*model.DispatchTask, error)

	// FindDueForReconciliation returns lightweight commands whose status is
	// dispatching or sending, whose deadline is due, and whose task is still
	// running. Only ID/ActionID/TenantID/Status/DeadlineAt are populated.
	FindDueForReconciliation(ctx context.Context, now time.Time) ([]*model.ControlCommand, error)

	// FindDispatchableTaskIDs returns distinct IDs of running tasks that have a
	// Pending command in a running action. The reconciler drives these tasks to
	// recover dispatch continuations left behind by a crash or conflict.
	FindDispatchableTaskIDs(ctx context.Context, limit int) ([]string, error)
}
