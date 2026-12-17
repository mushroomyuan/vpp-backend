package model

import (
	"testing"
	"time"
)

func newTestExecution(t *testing.T) *CommandExecution {
	t.Helper()
	e, err := NewCommandExecution(
		"cmd-1", "tenant", "cu-1", "point-1", "hash", "ems", "dev-1",
		time.Unix(1000, 0),
	)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestCommandExecutionTransitions(t *testing.T) {
	e := newTestExecution(t)
	if e.Status != CommandExecutionAccepted || e.IsTerminal() {
		t.Fatalf("new execution status=%q terminal=%v", e.Status, e.IsTerminal())
	}

	if err := e.MarkSucceeded(time.Unix(1001, 0)); err == nil {
		t.Fatal("accepted should not go directly to succeeded")
	}

	now := time.Unix(1002, 0)
	if err := e.MarkExecuting(now); err != nil {
		t.Fatal(err)
	}
	if e.Status != CommandExecutionExecuting || !e.UpdatedAt.Equal(now) {
		t.Fatalf("executing status=%q updated=%v", e.Status, e.UpdatedAt)
	}

	ack := time.Unix(1003, 0)
	if err := e.MarkSucceeded(ack); err != nil {
		t.Fatal(err)
	}
	if e.Status != CommandExecutionSucceeded || !e.IsTerminal() ||
		e.AckAt == nil || !e.AckAt.Equal(ack) || e.FinishedAt == nil || !e.FinishedAt.Equal(ack) {
		t.Fatalf("succeeded record=%+v", e)
	}
	if err := e.MarkFailed("code", "message", time.Unix(1004, 0)); err == nil {
		t.Fatal("terminal record must not transition")
	}
}

func TestCommandExecutionFailure(t *testing.T) {
	e := newTestExecution(t)
	if err := e.MarkExecuting(time.Unix(1001, 0)); err != nil {
		t.Fatal(err)
	}
	finished := time.Unix(1002, 0)
	if err := e.MarkFailed("ems_send_failed", "connection refused", finished); err != nil {
		t.Fatal(err)
	}
	if e.Status != CommandExecutionFailed || !e.IsTerminal() || e.AckAt != nil ||
		e.ErrorCode != "ems_send_failed" || e.ErrorMessage != "connection refused" {
		t.Fatalf("failed record=%+v", e)
	}
	if err := e.MarkExecuting(time.Unix(1003, 0)); err == nil {
		t.Fatal("terminal record must not transition")
	}
}

func TestNewCommandExecutionValidation(t *testing.T) {
	now := time.Unix(1000, 0)
	base := func() []string {
		return []string{"cmd-1", "tenant", "cu-1", "point-1", "hash", "ems", "dev-1"}
	}
	for _, idx := range []int{0, 1, 2, 3, 4, 5, 6} {
		args := base()
		args[idx] = ""
		if _, err := NewCommandExecution(
			args[0], args[1], args[2], args[3], args[4], args[5], args[6], now,
		); err == nil {
			t.Fatalf("field %d: expected validation error", idx)
		}
	}
}
