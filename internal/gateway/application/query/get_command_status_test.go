package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

type stubCommandExecutionRepo struct {
	execution  *model.CommandExecution
	err        error
	getCalls   int
	gotTenant  string
	gotCommand string
}

func (r *stubCommandExecutionRepo) Claim(context.Context, *model.CommandExecution) (bool, error) {
	return false, errors.New("not implemented")
}

func (r *stubCommandExecutionRepo) Get(_ context.Context, tenantID, commandID string) (*model.CommandExecution, error) {
	r.getCalls++
	r.gotTenant = tenantID
	r.gotCommand = commandID
	if r.err != nil {
		return nil, r.err
	}
	return r.execution, nil
}

func (r *stubCommandExecutionRepo) Abandon(context.Context, *model.CommandExecution) (*model.CommandExecution, error) {
	return nil, errors.New("not implemented")
}

func (r *stubCommandExecutionRepo) ClaimNextDue(context.Context, time.Time, time.Duration) (*model.CommandExecution, bool, error) {
	return nil, false, errors.New("not implemented")
}

func (r *stubCommandExecutionRepo) CompleteTerminal(context.Context, *model.CommandExecution, string) (bool, error) {
	return false, errors.New("not implemented")
}

func (r *stubCommandExecutionRepo) ReleaseForRetry(context.Context, *model.CommandExecution, string, time.Time, string) (bool, error) {
	return false, errors.New("not implemented")
}

func TestGetCommandStatusValidation(t *testing.T) {
	repo := &stubCommandExecutionRepo{}
	h := getCommandStatusHandler{repo: repo}
	if _, err := h.Handle(context.Background(), GetCommandStatus{}); err == nil {
		t.Fatal("empty request should fail")
	}
	if _, err := h.Handle(context.Background(), GetCommandStatus{TenantID: "t"}); err == nil {
		t.Fatal("missing command_id should fail")
	}
	if repo.getCalls != 0 {
		t.Fatalf("validation should not query repository, calls=%d", repo.getCalls)
	}
}

func TestGetCommandStatus(t *testing.T) {
	now := time.Unix(1000, 0)
	repo := &stubCommandExecutionRepo{execution: &model.CommandExecution{
		CommandID: "cmd-1", TenantID: "tenant", Status: model.CommandExecutionExecuting,
		ExternalSystem: "ems", ExternalID: "dev-1", AcceptedAt: now, UpdatedAt: now, Version: 2,
	}}
	h := getCommandStatusHandler{repo: repo}
	res, err := h.Handle(context.Background(), GetCommandStatus{TenantID: "tenant", CommandID: "cmd-1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Execution == nil || res.Execution.CommandID != "cmd-1" ||
		res.Execution.Status != model.CommandExecutionExecuting {
		t.Fatalf("result=%+v", res)
	}
	if repo.gotTenant != "tenant" || repo.gotCommand != "cmd-1" {
		t.Fatalf("lookup args tenant=%q command=%q", repo.gotTenant, repo.gotCommand)
	}
}

func TestGetCommandStatusNotFound(t *testing.T) {
	repo := &stubCommandExecutionRepo{err: domain.ErrCommandNotFound}
	h := getCommandStatusHandler{repo: repo}
	_, err := h.Handle(context.Background(), GetCommandStatus{TenantID: "tenant", CommandID: "missing"})
	if !errors.Is(err, domain.ErrCommandNotFound) {
		t.Fatalf("want ErrCommandNotFound, got %v", err)
	}
}
