package service

import (
	"errors"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
)

func TestValidator_ValidateTask(t *testing.T) {
	t.Parallel()
	v := NewValidator()
	task := validTask(t)
	if err := v.ValidateTask(task); err != nil {
		t.Fatal(err)
	}

	dup := validTask(t)
	dup.Actions = append(dup.Actions, &model.DispatchAction{
		ID: "a2", Name: "dup", Sequence: 1, Status: model.ActionStatusPending,
		Commands: []*model.ControlCommand{validCmd("c9")},
	})
	if err := v.ValidateTask(dup); err == nil {
		t.Fatal("want duplicate sequence")
	}

	empty := validTask(t)
	empty.Actions[0].Commands = nil
	if err := v.ValidateTask(empty); err == nil {
		t.Fatal("want empty commands")
	}

	badVal := validTask(t)
	badVal.Actions[0].Commands[0].Value = model.CommandValue{}
	if err := v.ValidateTask(badVal); err == nil {
		t.Fatal("want value error")
	}
}

func TestDispatcher_SequentialSuccess(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()
	task := runningSequentialTask("c1", "c2")

	out, err := d.OnCommandResult(task, "c1", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded {
		t.Fatal("c1 not succeeded")
	}
	if out.TaskFinished || task.Status != model.TaskStatusRunning || task.Actions[0].Status != model.ActionStatusRunning {
		t.Fatalf("task=%s action=%s finished=%v", task.Status, task.Actions[0].Status, out.TaskFinished)
	}
	if task.Actions[0].Commands[1].Status != model.CommandStatusPending {
		t.Fatalf("c2 should still be pending for driveTask, got %s", task.Actions[0].Commands[1].Status)
	}

	out, err = d.OnCommandResult(task, "c2", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStatusCompleted || !out.TaskFinished || !out.TaskChanged {
		t.Fatalf("task=%s finished=%v", task.Status, out.TaskFinished)
	}
	if task.Actions[0].Status != model.ActionStatusCompleted {
		t.Fatal(task.Actions[0].Status)
	}
}

func TestDispatcher_FailFastCircuitBreaker(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()
	c1 := validCmd("c1")
	c1.Status = model.CommandStatusSending
	c2 := validCmd("c2") // pending in same action
	c3 := validCmd("c3") // pending in next action
	a1 := &model.DispatchAction{
		ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
		ExecutionPolicy: model.Sequential,
		Commands:        []*model.ControlCommand{c1, c2},
	}
	a2 := &model.DispatchAction{
		ID: "a2", Sequence: 2, Status: model.ActionStatusPending,
		ExecutionPolicy: model.Sequential,
		Commands:        []*model.ControlCommand{c3},
	}
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		FailurePolicy: model.FailFast, Actions: []*model.DispatchAction{a1, a2},
	}

	out, err := d.OnCommandResult(task, "c1", model.NewFailureResult("gw", "rejected"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.TaskFinished || task.Status != model.TaskStatusFailed {
		t.Fatalf("task=%s finished=%v", task.Status, out.TaskFinished)
	}
	if c1.Status != model.CommandStatusFailed || c2.Status != model.CommandStatusCancelled {
		t.Fatalf("c1=%s c2=%s", c1.Status, c2.Status)
	}
	if a1.Status != model.ActionStatusFailed || a2.Status != model.ActionStatusCancelled {
		t.Fatalf("a1=%s a2=%s", a1.Status, a2.Status)
	}
	if c3.Status != model.CommandStatusCancelled {
		t.Fatalf("c3=%s", c3.Status)
	}
}

func TestDispatcher_AdvanceToNextAction(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()
	c1 := validCmd("c1")
	c1.Status = model.CommandStatusSending
	c2 := validCmd("c2")
	a1 := &model.DispatchAction{
		ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
		ExecutionPolicy: model.Sequential, Commands: []*model.ControlCommand{c1},
	}
	a2 := &model.DispatchAction{
		ID: "a2", Sequence: 2, Status: model.ActionStatusPending,
		ExecutionPolicy: model.Sequential, Commands: []*model.ControlCommand{c2},
	}
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		Actions: []*model.DispatchAction{a1, a2},
	}

	out, err := d.OnCommandResult(task, "c1", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if a1.Status != model.ActionStatusCompleted || a2.Status != model.ActionStatusRunning {
		t.Fatalf("a1=%s a2=%s", a1.Status, a2.Status)
	}
	if out.TaskFinished || a2.Status != model.ActionStatusRunning {
		t.Fatalf("finished=%v a2=%s", out.TaskFinished, a2.Status)
	}
	if a2.Commands[0].ID != "c2" || a2.Commands[0].Status != model.CommandStatusPending {
		t.Fatalf("c2 should be pending for driveTask: %+v", a2.Commands[0])
	}
}

func TestDispatcher_OnCommandNotAccepted(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()

	t.Run("retry resets to pending and increments retry count", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusDispatching
		c.MaxRetries = 2
		c.RetryCount = 0
		task := singleCmdRunningTask(c)

		out, err := d.OnCommandNotAccepted(task, "c1", "not found")
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != model.CommandStatusPending || c.RetryCount != 1 {
			t.Fatalf("%+v", c)
		}
		if len(out.ChangedCommands) != 1 || out.TaskFinished {
			t.Fatalf("%+v", out)
		}
	})

	t.Run("exhausted leaves state unchanged for gateway abandon fence", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusDispatching
		c.MaxRetries = 0
		c.RetryCount = 0
		task := singleCmdRunningTask(c)

		out, err := d.OnCommandNotAccepted(task, "c1", "not found")
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != model.CommandStatusDispatching || task.Status != model.TaskStatusRunning || out.TaskFinished {
			t.Fatalf("c=%s task=%s finished=%v", c.Status, task.Status, out.TaskFinished)
		}
		if len(out.ChangedCommands) != 0 {
			t.Fatalf("exhausted retry must wait for gateway fence, outcome=%+v", out)
		}
	})

	t.Run("no-op when not dispatching", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusSending
		task := singleCmdRunningTask(c)
		out, err := d.OnCommandNotAccepted(task, "c1", "not found")
		if err != nil || out.TaskFinished || len(out.ChangedCommands) != 0 {
			t.Fatalf("err=%v out=%+v", err, out)
		}
		if c.Status != model.CommandStatusSending {
			t.Fatalf("status=%s", c.Status)
		}
	})

	t.Run("missing command", func(t *testing.T) {
		t.Parallel()
		task := singleCmdRunningTask(validCmd("c1"))
		_, err := d.OnCommandNotAccepted(task, "missing", "not found")
		if !errors.Is(err, domain.ErrCommandNotFound) {
			t.Fatalf("%v", err)
		}
	})
}

func TestDispatcher_OnCommandAcceptedAndWait(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()

	t.Run("dispatching to sending records accepted_at and next check", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusDispatching
		task := singleCmdRunningTask(c)
		at := time.Now()
		next := at.Add(10 * time.Second)
		out, err := d.OnCommandAccepted(task, "c1", at, next)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != model.CommandStatusSending || c.AcceptedAt == nil || !c.AcceptedAt.Equal(at) {
			t.Fatalf("%+v", c)
		}
		if c.DeadlineAt == nil || !c.DeadlineAt.Equal(next) || len(out.ChangedCommands) != 1 {
			t.Fatalf("deadline=%v out=%+v", c.DeadlineAt, out)
		}
	})

	t.Run("wait keeps sending, never increments retries, records first overdue only", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusSending
		accepted := time.Now().Add(-time.Hour)
		c.AcceptedAt = &accepted
		task := singleCmdRunningTask(c)
		now := time.Now()
		next := now.Add(10 * time.Second)
		out, err := d.OnCommandWait(task, "c1", next, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != model.CommandStatusSending || c.RetryCount != 0 {
			t.Fatalf("status=%s retry=%d", c.Status, c.RetryCount)
		}
		if c.DeadlineAt == nil || !c.DeadlineAt.Equal(next) {
			t.Fatalf("deadline=%v", c.DeadlineAt)
		}
		if !out.ExecutionWaitFirstExceeded || c.ExecutionWaitExceededAt == nil {
			t.Fatalf("out=%+v", out)
		}
		out2, err := d.OnCommandWait(task, "c1", next.Add(time.Second), now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if out2.ExecutionWaitFirstExceeded {
			t.Fatal("overdue must be reported only on first detection")
		}
	})

	t.Run("zero wait limit disables observation", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusSending
		accepted := time.Now().Add(-24 * time.Hour)
		c.AcceptedAt = &accepted
		task := singleCmdRunningTask(c)
		out, err := d.OnCommandWait(task, "c1", time.Now(), time.Now(), 0)
		if err != nil || out.ExecutionWaitFirstExceeded || c.ExecutionWaitExceededAt != nil {
			t.Fatalf("err=%v out=%+v", err, out)
		}
	})

	t.Run("terminal command wait is a no-op", func(t *testing.T) {
		t.Parallel()
		c := validCmd("c1")
		c.Status = model.CommandStatusSucceeded
		task := singleCmdRunningTask(c)
		out, err := d.OnCommandWait(task, "c1", time.Now(), time.Now(), time.Minute)
		if err != nil || len(out.ChangedCommands) != 0 || c.DeadlineAt != nil {
			t.Fatalf("err=%v out=%+v", err, out)
		}
	})
}

func TestDispatcher_TerminalResultFromDispatching(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()
	c := validCmd("c1")
	c.Status = model.CommandStatusDispatching
	task := singleCmdRunningTask(c)

	out, err := d.OnCommandResult(task, "c1", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != model.CommandStatusSucceeded || task.Status != model.TaskStatusCompleted || !out.TaskFinished {
		t.Fatalf("cmd=%s task=%s finished=%v", c.Status, task.Status, out.TaskFinished)
	}
}

func TestDispatcher_ParallelPartialSuccess(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()
	c1 := validCmd("c1")
	c1.Status = model.CommandStatusSending
	c2 := validCmd("c2")
	c2.Status = model.CommandStatusSending
	a := &model.DispatchAction{
		ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
		ExecutionPolicy: model.Parallel,
		Commands:        []*model.ControlCommand{c1, c2},
	}
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		Actions: []*model.DispatchAction{a},
	}

	out, err := d.OnCommandResult(task, "c1", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	// c2 still sending → action not complete
	if out.TaskFinished || a.Status != model.ActionStatusRunning {
		t.Fatalf("partial: action=%s finished=%v", a.Status, out.TaskFinished)
	}

	out, err = d.OnCommandResult(task, "c2", model.NewSuccessResult(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != model.ActionStatusCompleted || task.Status != model.TaskStatusCompleted || !out.TaskFinished {
		t.Fatalf("final action=%s task=%s", a.Status, task.Status)
	}
}

func TestDispatcher_Cancel(t *testing.T) {
	t.Parallel()
	d := NewDispatcher()

	t.Run("cancels pending commands and in-flight action, leaves Sending alone", func(t *testing.T) {
		t.Parallel()
		task := runningSequentialTask("c1", "c2")
		task.Actions[0].Commands[0].Status = model.CommandStatusSending // c1 in-flight

		out, err := d.Cancel(task)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != model.TaskStatusCancelled || !out.TaskFinished || !out.TaskChanged {
			t.Fatalf("task=%s finished=%v changed=%v", task.Status, out.TaskFinished, out.TaskChanged)
		}
		if task.Actions[0].Status != model.ActionStatusCancelled {
			t.Fatalf("action=%s", task.Actions[0].Status)
		}
		if task.Actions[0].Commands[0].Status != model.CommandStatusSending {
			t.Fatalf("c1 should remain Sending, got %s", task.Actions[0].Commands[0].Status)
		}
		if task.Actions[0].Commands[1].Status != model.CommandStatusCancelled {
			t.Fatalf("c2 should be Cancelled, got %s", task.Actions[0].Commands[1].Status)
		}
	})

	t.Run("cancels the running action and subsequent pending actions", func(t *testing.T) {
		t.Parallel()
		a1 := &model.DispatchAction{
			ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
			ExecutionPolicy: model.Sequential,
			Commands:        []*model.ControlCommand{validCmd("c1")},
		}
		a1.Commands[0].Status = model.CommandStatusSending
		a2 := &model.DispatchAction{
			ID: "a2", Sequence: 2, Status: model.ActionStatusPending,
			ExecutionPolicy: model.Sequential,
			Commands:        []*model.ControlCommand{validCmd("c2")},
		}
		task := &model.DispatchTask{
			ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
			Actions: []*model.DispatchAction{a1, a2},
		}

		out, err := d.Cancel(task)
		if err != nil {
			t.Fatal(err)
		}
		if a1.Status != model.ActionStatusCancelled || a2.Status != model.ActionStatusCancelled {
			t.Fatalf("a1=%s a2=%s", a1.Status, a2.Status)
		}
		if a1.Commands[0].Status != model.CommandStatusSending {
			t.Fatalf("c1 should remain Sending, got %s", a1.Commands[0].Status)
		}
		if a2.Commands[0].Status != model.CommandStatusCancelled {
			t.Fatalf("c2 should be Cancelled, got %s", a2.Commands[0].Status)
		}
		if len(out.ChangedActions) != 2 {
			t.Fatalf("changed actions = %+v", out.ChangedActions)
		}
	})

	t.Run("rejects an already-terminal task", func(t *testing.T) {
		t.Parallel()
		task := runningSequentialTask("c1")
		task.Status = model.TaskStatusCompleted
		if _, err := d.Cancel(task); !errors.Is(err, domain.ErrTaskAlreadyDone) {
			t.Fatalf("want ErrTaskAlreadyDone, got %v", err)
		}
	})
}

func validCmd(id string) *model.ControlCommand {
	return &model.ControlCommand{
		ID: id, TenantID: "ten", CUCode: "cu", PointKey: "set_power",
		Value: model.FloatCommandValue(1), Status: model.CommandStatusPending,
		MaxRetries: 3, Timeout: 30 * time.Second,
	}
}

func validTask(t *testing.T) *model.DispatchTask {
	t.Helper()
	return &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "task", Status: model.TaskStatusPending,
		Actions: []*model.DispatchAction{{
			ID: "a1", Name: "act", Sequence: 1, Status: model.ActionStatusPending,
			ExecutionPolicy: model.Sequential,
			Commands:        []*model.ControlCommand{validCmd("c1")},
		}},
	}
}

func runningSequentialTask(ids ...string) *model.DispatchTask {
	cmds := make([]*model.ControlCommand, len(ids))
	for i, id := range ids {
		cmds[i] = validCmd(id)
	}
	cmds[0].Status = model.CommandStatusSending
	return &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		Actions: []*model.DispatchAction{{
			ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
			ExecutionPolicy: model.Sequential, Commands: cmds,
		}},
	}
}

func singleCmdRunningTask(c *model.ControlCommand) *model.DispatchTask {
	return &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		Actions: []*model.DispatchAction{{
			ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
			ExecutionPolicy: model.Sequential, Commands: []*model.ControlCommand{c},
		}},
	}
}
