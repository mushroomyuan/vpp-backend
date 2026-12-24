package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
)

type fakeExecutionRepo struct {
	mu        sync.Mutex
	records   map[string]*model.CommandExecution
	claims    int
	completes int
	releases  int
}

func newFakeExecutionRepo(records ...*model.CommandExecution) *fakeExecutionRepo {
	r := &fakeExecutionRepo{records: map[string]*model.CommandExecution{}}
	for _, rec := range records {
		c := *rec
		r.records[c.CommandID] = &c
	}
	return r
}

func (r *fakeExecutionRepo) Claim(context.Context, *model.CommandExecution) (bool, error) {
	return false, errors.New("not implemented")
}
func (r *fakeExecutionRepo) Get(_ context.Context, tenantID, commandID string) (*model.CommandExecution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[commandID]
	if !ok || rec.TenantID != tenantID {
		return nil, domain.ErrCommandNotFound
	}
	c := *rec
	return &c, nil
}
func (r *fakeExecutionRepo) Abandon(context.Context, *model.CommandExecution) (*model.CommandExecution, error) {
	return nil, errors.New("not implemented")
}
func (r *fakeExecutionRepo) ClaimNextDue(_ context.Context, now time.Time, lease time.Duration) (*model.CommandExecution, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if rec.ExecutionPlanVersion != 1 || rec.NextAttemptAt == nil || rec.NextAttemptAt.After(now) {
			continue
		}
		if rec.Status != model.CommandExecutionAccepted && rec.Status != model.CommandExecutionExecuting {
			continue
		}
		if rec.LeaseExpiresAt != nil && rec.LeaseExpiresAt.After(now) {
			continue
		}
		r.claims++
		rec.Status = model.CommandExecutionExecuting
		rec.AttemptCount++
		rec.LeaseToken = fmt.Sprintf("lease-%d", r.claims)
		until := now.Add(lease)
		rec.LeaseExpiresAt = &until
		rec.NextAttemptAt = &now
		rec.Version++
		c := *rec
		return &c, true, nil
	}
	return nil, false, nil
}
func (r *fakeExecutionRepo) CompleteTerminal(_ context.Context, e *model.CommandExecution, token string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[e.CommandID]
	if !ok || rec.Status != model.CommandExecutionExecuting || rec.LeaseToken != token {
		return false, nil
	}
	c := *e
	c.LeaseToken, c.LeaseExpiresAt, c.NextAttemptAt = "", nil, nil
	c.Version = rec.Version + 1
	r.records[c.CommandID] = &c
	r.completes++
	return true, nil
}
func (r *fakeExecutionRepo) ReleaseForRetry(_ context.Context, e *model.CommandExecution, token string, next time.Time, lastErr string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[e.CommandID]
	if !ok || rec.Status != model.CommandExecutionExecuting || rec.LeaseToken != token {
		return false, nil
	}
	rec.LeaseToken, rec.LeaseExpiresAt = "", nil
	rec.NextAttemptAt = &next
	rec.LastError = lastErr
	rec.Version++
	r.releases++
	return true, nil
}

type fakeExecutionEMS struct {
	mu      sync.Mutex
	calls   int
	results []error
}

func (e *fakeExecutionEMS) IdempotentSubmit(string) bool { return true }
func (e *fakeExecutionEMS) SendCommand(_ context.Context, _, _, _ string, _ string, _ float64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if len(e.results) > 0 {
		err := e.results[0]
		e.results = e.results[1:]
		return err
	}
	return nil
}

func acceptedPlan(id string) *model.CommandExecution {
	now := time.Now().Add(-time.Second)
	return &model.CommandExecution{
		CommandID: id, TenantID: "tenant", RequestHash: "hash", ExternalSystem: "simulator", ExternalID: "dev",
		Status: model.CommandExecutionAccepted, AcceptedAt: now, UpdatedAt: now, Version: 1,
		ExecutionPlanVersion: 1, TargetAddress: "REG_SET_P", TargetValue: 18, NextAttemptAt: &now,
	}
}

func TestCommandExecutorPersistsPlanAndCompletesWithLease(t *testing.T) {
	repo := newFakeExecutionRepo(acceptedPlan("cmd-1"))
	ems := &fakeExecutionEMS{}
	executor := NewCommandExecutor(repo, ems, CommandExecutorConfig{BatchSize: 10}, nil)

	executor.process(context.Background())

	got, err := repo.Get(context.Background(), "tenant", "cmd-1")
	if err != nil {
		t.Fatal(err)
	}
	if ems.calls != 1 || len(repo.records) != 1 {
		t.Fatalf("ems calls=%d records=%d", ems.calls, len(repo.records))
	}
	if got.Status != model.CommandExecutionSucceeded || got.LeaseToken != "" || got.AttemptCount != 1 || repo.completes != 1 {
		t.Fatalf("record=%+v completes=%d", got, repo.completes)
	}
}

func TestCommandExecutorUnknownOutcomeRetriesAndThenSucceeds(t *testing.T) {
	repo := newFakeExecutionRepo(acceptedPlan("cmd-1"))
	ems := &fakeExecutionEMS{results: []error{errors.New("timeout after request was sent")}}
	executor := NewCommandExecutor(repo, ems, CommandExecutorConfig{
		BatchSize: 10, RetryMin: time.Nanosecond, RetryMax: time.Nanosecond,
	}, nil)

	executor.process(context.Background())

	got, _ := repo.Get(context.Background(), "tenant", "cmd-1")
	if got.Status != model.CommandExecutionSucceeded || ems.calls != 2 || repo.releases != 1 || got.AttemptCount != 2 {
		t.Fatalf("status=%s calls=%d releases=%d attempts=%d", got.Status, ems.calls, repo.releases, got.AttemptCount)
	}
}

func TestCommandExecutorDefinitiveRejectionIsTerminalAndNotRetried(t *testing.T) {
	repo := newFakeExecutionRepo(acceptedPlan("cmd-1"))
	ems := &fakeExecutionEMS{results: []error{&port.EMSRejectedError{Code: "device_offline", Message: "offline"}}}
	executor := NewCommandExecutor(repo, ems, CommandExecutorConfig{BatchSize: 10}, nil)

	executor.process(context.Background())

	got, _ := repo.Get(context.Background(), "tenant", "cmd-1")
	if got.Status != model.CommandExecutionFailed || got.ErrorCode != "device_offline" || ems.calls != 1 || repo.releases != 0 {
		t.Fatalf("record=%+v calls=%d releases=%d", got, ems.calls, repo.releases)
	}
}

func TestCommandExecutorSkipsLegacyExecutionRows(t *testing.T) {
	legacy := acceptedPlan("legacy")
	legacy.ExecutionPlanVersion = 0
	repo := newFakeExecutionRepo(legacy)
	executor := NewCommandExecutor(repo, &fakeExecutionEMS{}, CommandExecutorConfig{}, nil)

	executor.process(context.Background())

	got, _ := repo.Get(context.Background(), "tenant", "legacy")
	if got.Status != model.CommandExecutionAccepted || repo.claims != 0 {
		t.Fatalf("legacy row was claimed: %+v", got)
	}
}
