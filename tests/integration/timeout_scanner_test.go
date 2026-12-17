package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	dispatchquery "github.com/mushroomyuan/vpp-backend/dispatch/application/query"
	dispatchdomain "github.com/mushroomyuan/vpp-backend/dispatch/domain"
	dispatchmodel "github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
)

func seedReconcilableTask(t *testing.T, tenantID, taskID, actionID, commandID string, cmd *dispatchmodel.ControlCommand) {
	t.Helper()
	startedAt := time.Now().Add(-2 * time.Minute)
	action := &dispatchmodel.DispatchAction{
		ID:              actionID,
		TaskID:          taskID,
		TenantID:        tenantID,
		Name:            "turn-on",
		Type:            dispatchmodel.ActionTypeControl,
		Sequence:        1,
		Status:          dispatchmodel.ActionStatusRunning,
		ExecutionPolicy: dispatchmodel.Sequential,
		Commands:        []*dispatchmodel.ControlCommand{cmd},
	}
	task := &dispatchmodel.DispatchTask{
		ID:            taskID,
		TenantID:      tenantID,
		Name:          "reconcile-task",
		Type:          dispatchmodel.TaskTypeControl,
		TriggerType:   dispatchmodel.TriggerManual,
		FailurePolicy: dispatchmodel.FailFast,
		Status:        dispatchmodel.TaskStatusRunning,
		StartedAt:     &startedAt,
		Version:       1,
		Actions:       []*dispatchmodel.DispatchAction{action},
	}
	require.NoError(t, sharedEnv.TaskRepo.Save(context.Background(), task), "seed running task")
}

// TestTimeoutScanner_AcceptedNotFoundStaysSending replaces the old
// TestTimeoutScanner_FailsExpiredCommand. Under the stage-2 semantics a command
// that dispatch considered accepted (Sending) is never failed or retried just
// because the deadline passed. If gateway reports NOT_FOUND for it, the
// reconciler records the inconsistency, keeps Sending, extends the next check
// and waits. (The gateway record is absent because the seed bypasses
// ExecuteCommand, which is exactly the "inconsistent" branch.)
func TestTimeoutScanner_AcceptedNotFoundStaysSending(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()

	const tenantID = "tenant-reconcile-accepted-notfound"
	taskID := idgen.Must()
	actionID := idgen.Must()
	commandID := idgen.Must()

	cmd := &dispatchmodel.ControlCommand{
		ID:         commandID,
		ActionID:   actionID,
		TenantID:   tenantID,
		CUCode:     "cu-timeout-001",
		PointKey:   "switch",
		Value:      dispatchmodel.BoolCommandValue(true),
		Status:     dispatchmodel.CommandStatusPending,
		RetryCount: 0,
		MaxRetries: 2,
		Timeout:    1 * time.Second,
	}
	start := time.Now()
	require.NoError(t, cmd.BeginDispatch(start))
	require.NoError(t, cmd.MarkAccepted(start.Add(10*time.Millisecond), start.Add(20*time.Millisecond)),
		"seed an accepted command whose next-check time is already past")
	seedReconcilableTask(t, tenantID, taskID, actionID, commandID, cmd)

	// The reconciler runs every 500ms in the shared env. It queries gateway,
	// gets NOT_FOUND and schedules the next check into the future without
	// touching the command/task status.
	requireEventuallyf(t, func() bool {
		res, err := e.Dispatch.Queries.GetTask.Handle(ctx, dispatchquery.GetTask{
			TenantID: tenantID,
			TaskID:   taskID,
		})
		if err != nil {
			return false
		}
		if res.Task.IsFinished() {
			t.Fatalf("task %s was failed by reconciliation: status=%s", taskID, res.Task.Status)
		}
		c := res.Task.Actions[0].Commands[0]
		return c.Status == dispatchmodel.CommandStatusSending &&
			c.DeadlineAt != nil && c.DeadlineAt.After(start)
	}, "scanner did not extend the next-check time for the accepted/NOT_FOUND command")

	// Give the scanner a few more ticks; the state must remain Sending with no retry.
	time.Sleep(1200 * time.Millisecond)
	res, err := e.Dispatch.Queries.GetTask.Handle(ctx, dispatchquery.GetTask{TenantID: tenantID, TaskID: taskID})
	require.NoError(t, err)
	require.Equal(t, dispatchmodel.TaskStatusRunning, res.Task.Status)
	c := res.Task.Actions[0].Commands[0]
	require.Equal(t, dispatchmodel.CommandStatusSending, c.Status)
	require.Equal(t, 0, c.RetryCount, "NOT_FOUND for an already-accepted command must not trigger a retry")
}

// TestTaskRepositoryApply_VersionConflictAndNewFields exercises the real
// PostgreSQL optimistic-concurrency path and the migration columns.
func TestTaskRepositoryApply_VersionConflictAndNewFields(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()

	const tenantID = "tenant-reconcile-apply"
	taskID := idgen.Must()
	actionID := idgen.Must()
	commandID := idgen.Must()

	cmd := &dispatchmodel.ControlCommand{
		ID: commandID, ActionID: actionID, TenantID: tenantID,
		CUCode: "cu-apply", PointKey: "switch",
		Value:      dispatchmodel.BoolCommandValue(true),
		Status:     dispatchmodel.CommandStatusPending,
		MaxRetries: 2, Timeout: 5 * time.Second,
	}
	seedReconcilableTask(t, tenantID, taskID, actionID, commandID, cmd)

	loaded, err := e.TaskRepo.FindByID(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, int64(1), loaded.Version)

	c := loaded.Actions[0].Commands[0]
	require.NoError(t, c.BeginDispatch(time.Now()))
	require.NoError(t, e.TaskRepo.Apply(ctx, loaded, []*dispatchmodel.ControlCommand{c}, nil))
	require.Equal(t, int64(2), loaded.Version)

	stale, err := e.TaskRepo.FindByID(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, int64(2), stale.Version)

	// Winner commits version 3 (MarkAccepted writes accepted_at).
	acceptedAt := time.Now()
	require.NoError(t, stale.Actions[0].Commands[0].MarkAccepted(acceptedAt, acceptedAt.Add(time.Second)))
	require.NoError(t, e.TaskRepo.Apply(ctx, stale, []*dispatchmodel.ControlCommand{stale.Actions[0].Commands[0]}, nil))
	require.Equal(t, int64(3), stale.Version)

	// A second snapshot still carrying version 2 must be rejected and write nothing.
	conflictTask, err := e.TaskRepo.FindByID(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, int64(3), conflictTask.Version)

	// stale's old version is gone; reuse a fresh copy with an old version by
	// constructing the conflict against the current row.
	conflictTask.Version = 2
	before := conflictTask.Actions[0].Commands[0].Status
	require.ErrorIs(t, e.TaskRepo.Apply(ctx, conflictTask, nil, nil), dispatchdomain.ErrVersionConflict)

	after, err := e.TaskRepo.FindByID(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, int64(3), after.Version, "conflicting Apply must not bump/partially write the task")
	require.Equal(t, before, after.Actions[0].Commands[0].Status)
	require.NotNil(t, after.Actions[0].Commands[0].AcceptedAt)
}
