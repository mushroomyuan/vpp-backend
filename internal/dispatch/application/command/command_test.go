package command

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/service"
)

// ─── in-memory aggregate repository ─────────────────────────────────────────
//
// The stub stores deep-enough clones so loads never alias persisted state. Apply
// verifies task.Version and bumps it, mirroring the PostgreSQL adapter; tests
// can inject conflicts by setting conflictsLeft.

type stubTaskRepo struct {
	mu            sync.Mutex
	tasks         map[string]*model.DispatchTask
	saves         int
	applyCalls    int
	conflictsLeft int
	applyErr      error
	saveErr       error
	missLookups   int
}

func newStubRepo(seed ...*model.DispatchTask) *stubTaskRepo {
	r := &stubTaskRepo{tasks: map[string]*model.DispatchTask{}}
	for _, t := range seed {
		r.tasks[t.ID] = cloneTask(t)
	}
	return r
}

func cloneTask(t *model.DispatchTask) *model.DispatchTask {
	if t == nil {
		return nil
	}
	c := *t
	c.Actions = make([]*model.DispatchAction, len(t.Actions))
	for i, a := range t.Actions {
		ac := *a
		ac.Commands = make([]*model.ControlCommand, len(a.Commands))
		for j, cmd := range a.Commands {
			cc := *cmd
			ac.Commands[j] = &cc
		}
		c.Actions[i] = &ac
	}
	return &c
}

func (r *stubTaskRepo) get(taskID string) *model.DispatchTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneTask(r.tasks[taskID])
}

func (r *stubTaskRepo) Save(_ context.Context, task *model.DispatchTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saveErr != nil {
		return r.saveErr
	}
	if task.IdempotencyKey != "" {
		for _, existing := range r.tasks {
			if existing.TenantID == task.TenantID && existing.IdempotencyKey == task.IdempotencyKey {
				return domain.ErrIdempotencyConflict
			}
		}
	}
	cp := cloneTask(task)
	cp.Version = 1
	task.Version = 1
	r.tasks[task.ID] = cp
	r.saves++
	return nil
}

func (r *stubTaskRepo) Apply(_ context.Context, task *model.DispatchTask, _ []*model.ControlCommand, _ []*model.DispatchAction) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyCalls++
	if r.applyErr != nil {
		return r.applyErr
	}
	if r.conflictsLeft > 0 {
		r.conflictsLeft--
		return domain.ErrVersionConflict
	}
	stored := r.tasks[task.ID]
	if stored == nil {
		return domain.ErrTaskNotFound
	}
	if stored.Version != task.Version {
		return domain.ErrVersionConflict
	}
	cp := cloneTask(task)
	cp.Version = stored.Version + 1
	r.tasks[task.ID] = cp
	task.Version = cp.Version
	return nil
}

func (r *stubTaskRepo) findLocked(id string) (*model.DispatchTask, error) {
	t, ok := r.tasks[id]
	if !ok {
		return nil, domain.ErrTaskNotFound
	}
	return cloneTask(t), nil
}

func (r *stubTaskRepo) FindByID(_ context.Context, id string) (*model.DispatchTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.findLocked(id)
}

func (r *stubTaskRepo) FindByIdempotencyKey(_ context.Context, tenantID, key string) (*model.DispatchTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missLookups > 0 {
		r.missLookups--
		return nil, domain.ErrTaskNotFound
	}
	if key == "" {
		return nil, domain.ErrTaskNotFound
	}
	for _, t := range r.tasks {
		if t.TenantID == tenantID && t.IdempotencyKey == key {
			return cloneTask(t), nil
		}
	}
	return nil, domain.ErrTaskNotFound
}

func (r *stubTaskRepo) FindByCommandID(_ context.Context, commandID string) (*model.DispatchTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		for _, a := range t.Actions {
			for _, c := range a.Commands {
				if c.ID == commandID {
					return cloneTask(t), nil
				}
			}
		}
	}
	return nil, domain.ErrTaskNotFound
}

func (r *stubTaskRepo) FindDueForReconciliation(_ context.Context, now time.Time) ([]*model.ControlCommand, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*model.ControlCommand
	for _, t := range r.tasks {
		if t.Status != model.TaskStatusRunning {
			continue
		}
		for _, a := range t.Actions {
			for _, c := range a.Commands {
				if c.Status != model.CommandStatusDispatching && c.Status != model.CommandStatusSending {
					continue
				}
				if c.DeadlineAt == nil || c.DeadlineAt.After(now) {
					continue
				}
				cc := *c
				out = append(out, &cc)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeadlineAt.Before(*out[j].DeadlineAt) })
	return out, nil
}

func (r *stubTaskRepo) FindDispatchableTaskIDs(_ context.Context, limit int) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	var ids []string
	for _, t := range r.tasks {
		if t.Status != model.TaskStatusRunning {
			continue
		}
		has := false
		for _, a := range t.Actions {
			if a.Status != model.ActionStatusRunning {
				continue
			}
			for _, c := range a.Commands {
				if c.Status == model.CommandStatusPending {
					has = true
					break
				}
			}
			if has {
				break
			}
		}
		if has {
			ids = append(ids, t.ID)
		}
	}
	sort.Strings(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

var _ port.TaskRepository = (*stubTaskRepo)(nil)

// ─── gateway stub ────────────────────────────────────────────────────────────

type stubGateway struct {
	mu           sync.Mutex
	n            int
	executedIDs  []string
	last         *model.ControlCommand
	status       appport.GatewayAcceptanceStatus
	message      string
	err          error
	executeFn    func(ctx context.Context, cmd *model.ControlCommand) (*appport.GatewayExecuteResult, error)
	statusResult *appport.GatewayCommandStatus
	statusErr    error
	statusFn     func(ctx context.Context, tenantID, commandID string) (*appport.GatewayCommandStatus, error)
	statusCalls  int

	abandonFn     func(ctx context.Context, tenantID, commandID string) (*appport.GatewayCommandStatus, error)
	abandonStatus *appport.GatewayCommandStatus
	abandonErr    error
	abandonCalls  int
}

func (g *stubGateway) ExecuteCommand(ctx context.Context, cmd *model.ControlCommand) (*appport.GatewayExecuteResult, error) {
	g.mu.Lock()
	g.n++
	g.executedIDs = append(g.executedIDs, cmd.ID)
	g.last = cmd
	fn, callErr, st, msg := g.executeFn, g.err, g.status, g.message
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, cmd)
	}
	if callErr != nil {
		return nil, callErr
	}
	return &appport.GatewayExecuteResult{Status: st, Message: msg}, nil
}

func (g *stubGateway) GetCommandStatus(ctx context.Context, tenantID, commandID string) (*appport.GatewayCommandStatus, error) {
	g.mu.Lock()
	g.statusCalls++
	fn, res, err := g.statusFn, g.statusResult, g.statusErr
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, tenantID, commandID)
	}
	if err != nil {
		return nil, err
	}
	if res != nil {
		cp := *res
		return &cp, nil
	}
	return &appport.GatewayCommandStatus{State: appport.GatewayCommandExecuting}, nil
}

func (g *stubGateway) AbandonUnacceptedCommand(ctx context.Context, tenantID, commandID string) (*appport.GatewayCommandStatus, error) {
	g.mu.Lock()
	g.abandonCalls++
	fn, res, err := g.abandonFn, g.abandonStatus, g.abandonErr
	g.mu.Unlock()
	if fn != nil {
		return fn(ctx, tenantID, commandID)
	}
	if err != nil {
		return nil, err
	}
	if res != nil {
		cp := *res
		return &cp, nil
	}
	return &appport.GatewayCommandStatus{
		State: appport.GatewayCommandFailed, ErrorCode: "gateway_not_accepted",
		ErrorMessage: "gateway did not accept command",
	}, nil
}

var _ appport.GatewayPort = (*stubGateway)(nil)

// ─── publisher stub ──────────────────────────────────────────────────────────

type stubPublisher struct {
	started, completed, failed, cancelled int
}

func (p *stubPublisher) PublishTaskStarted(context.Context, *model.DispatchTask) error {
	p.started++
	return nil
}
func (p *stubPublisher) PublishTaskCompleted(context.Context, *model.DispatchTask) error {
	p.completed++
	return nil
}
func (p *stubPublisher) PublishTaskFailed(context.Context, *model.DispatchTask) error {
	p.failed++
	return nil
}
func (p *stubPublisher) PublishTaskCancelled(context.Context, *model.DispatchTask) error {
	p.cancelled++
	return nil
}

var _ port.TaskEventPublisher = (*stubPublisher)(nil)

// ─── builders ────────────────────────────────────────────────────────────────

func testCmd(id string, st model.CommandStatus) *model.ControlCommand {
	return &model.ControlCommand{
		ID: id, TenantID: "ten", CUCode: "cu", PointKey: "p",
		Value: model.FloatCommandValue(1), Status: st,
		MaxRetries: 2, Timeout: time.Second,
	}
}

func testTask(cmds ...*model.ControlCommand) *model.DispatchTask {
	return &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning,
		FailurePolicy: model.FailFast, Version: 1,
		Actions: []*model.DispatchAction{{
			ID: "a1", TaskID: "t1", TenantID: "ten", Name: "a", Sequence: 1,
			Status: model.ActionStatusRunning, ExecutionPolicy: model.Sequential,
			Commands: cmds,
		}},
	}
}

func testHelper(repo *stubTaskRepo, gw *stubGateway, pub *stubPublisher) *dispatchHelper {
	if pub == nil {
		pub = &stubPublisher{}
	}
	return newDispatchHelper(repo, gw, pub, service.NewDispatcher())
}

func testScanner(repo *stubTaskRepo, gw *stubGateway, interval, waitLimit time.Duration) *TimeoutScanner {
	if interval <= 0 {
		interval = time.Second
	}
	return &TimeoutScanner{
		helper:             testHelper(repo, gw, nil),
		interval:           interval,
		executionWaitLimit: waitLimit,
	}
}

func sampleSubmit(tenantID, name, key string) SubmitTask {
	return SubmitTask{
		TenantID: tenantID, Name: name, IdempotencyKey: key,
		Actions: []SubmitActionDTO{{
			Name: "a1", Sequence: 1, ExecutionPolicy: model.Sequential,
			Commands: []SubmitCommandDTO{{
				CUCode: "cu", PointKey: "p", Value: model.FloatCommandValue(1),
			}},
		}},
	}
}

func newSubmitHandler(repo *stubTaskRepo, gw *stubGateway) submitTaskHandler {
	return submitTaskHandler{
		helper:                testHelper(repo, gw, nil),
		validator:             service.NewValidator(),
		defaultCommandTimeout: time.Second,
		defaultMaxRetries:     2,
	}
}

func newResultHandler(repo *stubTaskRepo, gw *stubGateway) handleCommandResultHandler {
	return handleCommandResultHandler{helper: testHelper(repo, gw, nil)}
}

func newCancelHandler(repo *stubTaskRepo, gw *stubGateway, pub *stubPublisher) cancelTaskHandler {
	return cancelTaskHandler{helper: testHelper(repo, gw, pub)}
}

// ─── SubmitTask ──────────────────────────────────────────────────────────────

func TestSubmitTask_Accepted(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{}
	pub := &stubPublisher{}
	h := submitTaskHandler{
		helper:                testHelper(repo, gw, pub),
		validator:             service.NewValidator(),
		defaultCommandTimeout: 30 * time.Second,
		defaultMaxRetries:     3,
	}

	res, err := h.Handle(context.Background(), SubmitTask{
		TenantID: "ten", Name: "ctrl",
		Actions: []SubmitActionDTO{{
			Name: "a1", Sequence: 1, ExecutionPolicy: model.Sequential,
			Commands: []SubmitCommandDTO{{
				CUCode: "cu", PointKey: "p", Value: model.BoolCommandValue(true),
			}},
		}},
	})
	if err != nil || res.TaskID == "" {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	task := repo.get(res.TaskID)
	if task == nil || task.Status != model.TaskStatusRunning {
		t.Fatalf("task=%+v", task)
	}
	if gw.n != 1 || pub.started != 1 {
		t.Fatalf("gw=%d started=%d", gw.n, pub.started)
	}
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.AcceptedAt == nil {
		t.Fatalf("cmd status=%s acceptedAt=%v", cmd.Status, cmd.AcceptedAt)
	}
}

// TestSubmitTask_UnknownGatewayOutcomeDoesNotFailTask is the core stage-2
// semantic: a timeout/transport error is unknown, not rejection.
func TestSubmitTask_UnknownGatewayOutcomeDoesNotFailTask(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{err: status.Error(codes.DeadlineExceeded, "deadline")}
	pub := &stubPublisher{}
	h := submitTaskHandler{
		helper:                testHelper(repo, gw, pub),
		validator:             service.NewValidator(),
		defaultCommandTimeout: time.Second,
		defaultMaxRetries:     2,
	}

	res, err := h.Handle(context.Background(), sampleSubmit("ten", "ctrl", ""))
	if err != nil {
		t.Fatalf("SubmitTask must not fail on an unknown gateway outcome: %v", err)
	}
	task := repo.get(res.TaskID)
	if task.Status != model.TaskStatusRunning {
		t.Fatalf("task status=%s", task.Status)
	}
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusDispatching || cmd.RetryCount != 0 {
		t.Fatalf("cmd=%+v", cmd)
	}
	if pub.failed != 0 || gw.n != 1 {
		t.Fatalf("failedPub=%d gw=%d", pub.failed, gw.n)
	}
	if cmd.DeadlineAt == nil {
		t.Fatal("deadline must remain set for the reconciler")
	}
}

func TestAttemptSnapshotMatchesPostgresTimestamp(t *testing.T) {
	sentAt := time.Date(2026, time.December, 20, 8, 0, 0, 123456789, time.Local)
	cmd := testCmd("c1", model.CommandStatusDispatching)
	cmd.SentAt = &sentAt
	snapshot := newAttemptSnapshot(cmd)
	persisted := sentAt.Truncate(time.Microsecond)
	cmd.SentAt = &persisted
	if !snapshot.matches(cmd) {
		t.Fatal("postgres microsecond precision must not change attempt identity")
	}
}

func TestSubmitTask_RejectedFailsTask(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{status: appport.GatewayRejected, message: "missing mapping"}
	pub := &stubPublisher{}
	h := submitTaskHandler{
		helper:                testHelper(repo, gw, pub),
		validator:             service.NewValidator(),
		defaultCommandTimeout: time.Second,
		defaultMaxRetries:     1,
	}

	res, err := h.Handle(context.Background(), sampleSubmit("ten", "ctrl", ""))
	if err != nil {
		t.Fatal(err)
	}
	task := repo.get(res.TaskID)
	if task.Status != model.TaskStatusFailed || pub.failed != 1 {
		t.Fatalf("status=%s failedPub=%d", task.Status, pub.failed)
	}
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusFailed || cmd.Result == nil || cmd.Result.ErrorCode != "gateway_not_accepted" {
		t.Fatalf("cmd=%+v", cmd)
	}
	if gw.n != 1 || gw.abandonCalls != 1 {
		t.Fatalf("explicit rejection must be fenced once without retry: execute=%d abandon=%d", gw.n, gw.abandonCalls)
	}
}

func TestSubmitTask_Validation(t *testing.T) {
	t.Parallel()
	h := newSubmitHandler(newStubRepo(), &stubGateway{})
	if _, err := h.Handle(context.Background(), SubmitTask{TenantID: "t", Name: "n"}); err == nil {
		t.Fatal("want actions required")
	}
}

func TestSubmitTask_IdempotentReplayReturnsSameTask(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{}
	h := newSubmitHandler(repo, gw)

	first, err := h.Handle(context.Background(), sampleSubmit("ten", "first", "  step-1:1  "))
	if err != nil {
		t.Fatal(err)
	}
	repo.mu.Lock()
	repo.tasks[first.TaskID].Status = model.TaskStatusCompleted
	repo.mu.Unlock()
	second, err := h.Handle(context.Background(), sampleSubmit("ten", "different-name", "step-1:1"))
	if err != nil {
		t.Fatal(err)
	}
	if second.TaskID != first.TaskID || second.Status != string(model.TaskStatusCompleted) {
		t.Fatalf("replay = %+v, first = %+v", second, first)
	}
	if repo.saves != 1 || gw.n != 1 {
		t.Fatalf("saves=%d gateway=%d, want one of each", repo.saves, gw.n)
	}
}

func TestSubmitTask_IdempotencyKeyIsTenantScoped(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{}
	h := newSubmitHandler(repo, gw)

	first, err := h.Handle(context.Background(), sampleSubmit("tenant-a", "a", "step-1:1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.Handle(context.Background(), sampleSubmit("tenant-b", "b", "step-1:1"))
	if err != nil {
		t.Fatal(err)
	}
	if first.TaskID == "" || second.TaskID == "" || first.TaskID == second.TaskID {
		t.Fatalf("task ids = %s %s", first.TaskID, second.TaskID)
	}
	if repo.saves != 2 || gw.n != 2 {
		t.Fatalf("saves=%d gateway=%d", repo.saves, gw.n)
	}
}

func TestSubmitTask_EmptyIdempotencyKeyCreatesDistinctTasks(t *testing.T) {
	t.Parallel()
	repo := newStubRepo()
	gw := &stubGateway{}
	h := newSubmitHandler(repo, gw)

	first, err := h.Handle(context.Background(), sampleSubmit("ten", "one", "   "))
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.Handle(context.Background(), sampleSubmit("ten", "two", ""))
	if err != nil {
		t.Fatal(err)
	}
	if first.TaskID == second.TaskID || repo.saves != 2 || gw.n != 2 {
		t.Fatalf("first=%s second=%s saves=%d gw=%d", first.TaskID, second.TaskID, repo.saves, gw.n)
	}
}

func TestSubmitTask_IdempotencyConflictReturnsExisting(t *testing.T) {
	t.Parallel()
	existing := &model.DispatchTask{
		ID: "task-existing", TenantID: "ten", Name: "winner", Version: 1,
		IdempotencyKey: "step-1:1", Status: model.TaskStatusRunning,
	}
	repo := newStubRepo(existing)
	repo.missLookups = 1 // simulate the insert race: first lookup misses
	gw := &stubGateway{}
	h := newSubmitHandler(repo, gw)

	res, err := h.Handle(context.Background(), sampleSubmit("ten", "loser", "step-1:1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.TaskID != existing.ID || res.Status != string(model.TaskStatusRunning) {
		t.Fatalf("result = %+v", res)
	}
	if repo.saves != 0 || gw.n != 0 {
		t.Fatalf("saves=%d gateway=%d, conflict must not create or dispatch", repo.saves, gw.n)
	}
}

// ─── HandleCommandResult ────────────────────────────────────────────────────

func TestHandleCommandResult_SuccessContinues(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	c2 := testCmd("c2", model.CommandStatusPending)
	repo := newStubRepo(testTask(c1, c2))
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)

	_, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	})
	if err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	if task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded {
		t.Fatalf("c1=%s", task.Actions[0].Commands[0].Status)
	}
	if task.Actions[0].Commands[1].Status != model.CommandStatusSending || gw.n != 1 {
		t.Fatalf("c2=%s gw=%d", task.Actions[0].Commands[1].Status, gw.n)
	}
}

func TestHandleCommandResult_IdempotentTerminal(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSucceeded)
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)

	if _, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	if gw.n != 0 || repo.applyCalls != 0 {
		t.Fatalf("gw=%d applyCalls=%d, duplicate terminal must be a no-op", gw.n, repo.applyCalls)
	}
}

func TestHandleCommandResult_EarlyTerminalEventFromDispatching(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusDispatching)
	now := time.Now()
	c1.SentAt = &now
	dl := now.Add(time.Second)
	c1.DeadlineAt = &dl
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)

	if _, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	if task.Status != model.TaskStatusCompleted {
		t.Fatalf("task status=%s", task.Status)
	}
	if task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded {
		t.Fatalf("cmd status=%s", task.Actions[0].Commands[0].Status)
	}
	if gw.n != 0 {
		t.Fatalf("gw=%d", gw.n)
	}
}

func TestHandleCommandResult_EarlyTerminalEventFromPending(t *testing.T) {
	t.Parallel()
	repo := newStubRepo(testTask(testCmd("c1", model.CommandStatusPending)))
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)
	if _, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	if task.Status != model.TaskStatusCompleted || task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded {
		t.Fatalf("task=%s cmd=%s", task.Status, task.Actions[0].Commands[0].Status)
	}
}

func TestHandleCommandResult_VersionConflictRetries(t *testing.T) {
	t.Parallel()
	repo := newStubRepo(testTask(testCmd("c1", model.CommandStatusSending)))
	repo.conflictsLeft = 1
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)

	if _, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	if task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded || task.Status != model.TaskStatusCompleted {
		t.Fatalf("task=%s cmd=%s", task.Status, task.Actions[0].Commands[0].Status)
	}
	if repo.applyCalls < 2 {
		t.Fatalf("applyCalls=%d, want at least one conflict retry", repo.applyCalls)
	}
}

func TestHandleCommandResult_NoopWhenTaskAlreadyCancelled(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusCancelled, Version: 1,
		Actions: []*model.DispatchAction{{
			ID: "a1", Status: model.ActionStatusCancelled,
			Commands: []*model.ControlCommand{c1},
		}},
	}
	repo := newStubRepo(task)
	gw := &stubGateway{}
	h := newResultHandler(repo, gw)
	if _, err := h.Handle(context.Background(), HandleCommandResult{
		CommandID: "c1", Result: model.NewSuccessResult(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	if got := repo.get("t1").Actions[0].Commands[0].Status; got != model.CommandStatusSending || gw.n != 0 {
		t.Fatalf("c1=%s gw=%d", got, gw.n)
	}
}

func TestHandleCommandResult_InvalidInput(t *testing.T) {
	t.Parallel()
	h := newResultHandler(newStubRepo(), &stubGateway{})
	if _, err := h.Handle(context.Background(), HandleCommandResult{}); !errors.Is(err, ErrInvalidCommandResult) {
		t.Fatalf("want ErrInvalidCommandResult, got %v", err)
	}
}

// ─── reconciler ──────────────────────────────────────────────────────────────

func TestReconcile_QueryTerminalSucceeds(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	past := time.Now().Add(-time.Second)
	c1.DeadlineAt = &past
	repo := newStubRepo(testTask(c1))
	ack := time.Now().Add(-time.Minute)
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{
		State: appport.GatewayCommandSucceeded, AckAt: &ack, FinishedAt: &ack,
	}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	if task.Status != model.TaskStatusCompleted || task.Actions[0].Commands[0].Status != model.CommandStatusSucceeded {
		t.Fatalf("task=%s cmd=%s", task.Status, task.Actions[0].Commands[0].Status)
	}
	if gw.n != 0 {
		t.Fatalf("reconcile must not call ExecuteCommand: gw=%d", gw.n)
	}
}

func TestReconcile_AcceptedMarksSending(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusDispatching)
	sent := time.Now().Add(-time.Minute)
	c1.SentAt = &sent
	dl := sent.Add(time.Second)
	c1.DeadlineAt = &dl
	repo := newStubRepo(testTask(c1))
	acceptedAt := time.Now().Add(-30 * time.Second)
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{
		State: appport.GatewayCommandAccepted, AcceptedAt: &acceptedAt,
	}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.RetryCount != 0 {
		t.Fatalf("cmd=%+v", cmd)
	}
	if cmd.AcceptedAt == nil || !cmd.AcceptedAt.Equal(acceptedAt) {
		t.Fatalf("acceptedAt=%v want %v", cmd.AcceptedAt, acceptedAt)
	}
	if gw.n != 0 {
		t.Fatalf("gw=%d, accepted reconciliation must not re-dispatch", gw.n)
	}
}

func TestReconcile_NotFoundRetriesSameCommandID(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusDispatching)
	sent := time.Now().Add(-time.Minute)
	c1.SentAt = &sent
	dl := sent.Add(time.Second)
	c1.DeadlineAt = &dl
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.RetryCount != 1 || cmd.Status != model.CommandStatusSending {
		t.Fatalf("retry=%d status=%s", cmd.RetryCount, cmd.Status)
	}
	if gw.n != 1 || len(gw.executedIDs) != 1 || gw.executedIDs[0] != "c1" {
		t.Fatalf("gw calls=%v want one retry with the same commandID", gw.executedIDs)
	}
	if task.Status != model.TaskStatusRunning {
		t.Fatalf("task status=%s", task.Status)
	}
}

func TestReconcile_NotFoundExhaustedFailsTask(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusDispatching)
	sent := time.Now().Add(-time.Minute)
	c1.SentAt = &sent
	dl := sent.Add(time.Second)
	c1.DeadlineAt = &dl
	c1.RetryCount = c1.MaxRetries
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if task.Status != model.TaskStatusFailed || cmd.Status != model.CommandStatusFailed {
		t.Fatalf("task=%s cmd=%s", task.Status, cmd.Status)
	}
	if cmd.Result == nil || cmd.Result.ErrorCode != "gateway_not_accepted" {
		t.Fatalf("result=%+v", cmd.Result)
	}
	if gw.n != 0 {
		t.Fatalf("exhausted retry must not call ExecuteCommand: gw=%d", gw.n)
	}
}

func TestReconcile_NotFoundWhileSendingStaysSending(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	past := time.Now().Add(-time.Second)
	c1.DeadlineAt = &past
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.RetryCount != 0 || task.Status != model.TaskStatusRunning {
		t.Fatalf("task=%s cmd=%s retry=%d", task.Status, cmd.Status, cmd.RetryCount)
	}
	if gw.n != 0 {
		t.Fatalf("already-accepted command must not be retried: gw=%d", gw.n)
	}
	if cmd.DeadlineAt == nil || !cmd.DeadlineAt.After(time.Now()) {
		t.Fatalf("deadline should be extended for the next scan: %v", cmd.DeadlineAt)
	}
}

func TestReconcile_QueryErrorLeavesStateUnchanged(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	past := time.Now().Add(-time.Second)
	c1.DeadlineAt = &past
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusErr: errors.New("gateway unavailable")}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.RetryCount != 0 {
		t.Fatalf("cmd=%+v", cmd)
	}
	if repo.applyCalls != 0 {
		t.Fatalf("query failure must not write state: applyCalls=%d", repo.applyCalls)
	}
}

func TestReconcile_WaitLimitOnlyAlerts(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	accepted := time.Now().Add(-2 * time.Hour)
	c1.AcceptedAt = &accepted
	past := time.Now().Add(-time.Second)
	c1.DeadlineAt = &past
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{State: appport.GatewayCommandExecuting}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.RetryCount != 0 || task.Status != model.TaskStatusRunning {
		t.Fatalf("task=%s cmd=%s retry=%d", task.Status, cmd.Status, cmd.RetryCount)
	}
	if cmd.ExecutionWaitExceededAt == nil {
		t.Fatal("wait limit crossing must be recorded for warning-once observability")
	}
	if gw.n != 0 {
		t.Fatalf("wait limit exceeded must never re-dispatch: gw=%d", gw.n)
	}
}

func TestReconcile_StaleAttemptNotApplied(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusDispatching)
	oldSent := time.Now().Add(-time.Minute)
	c1.SentAt = &oldSent
	dl := oldSent.Add(time.Second)
	c1.DeadlineAt = &dl
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{}
	gw.statusFn = func(_ context.Context, _, _ string) (*appport.GatewayCommandStatus, error) {
		// Simulate another writer starting a new attempt after this query
		// observed the old one.
		repo.mu.Lock()
		cur := repo.tasks["t1"].Actions[0].Commands[0]
		cur.RetryCount = 1
		ns := time.Now()
		cur.SentAt = &ns
		nd := ns.Add(time.Minute)
		cur.DeadlineAt = &nd
		repo.mu.Unlock()
		return &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}, nil
	}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	task := repo.get("t1")
	cmd := task.Actions[0].Commands[0]
	if cmd.RetryCount != 1 || cmd.Status != model.CommandStatusDispatching {
		t.Fatalf("stale NOT_FOUND must not mutate the new attempt: %+v", cmd)
	}
	if gw.n != 0 {
		t.Fatalf("stale result must not trigger a dispatch: gw=%d", gw.n)
	}
}

func TestReconcile_NoopWhenTaskAlreadyCancelled(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusCancelled, Version: 1,
		Actions: []*model.DispatchAction{{
			ID: "a1", Status: model.ActionStatusCancelled, Commands: []*model.ControlCommand{c1},
		}},
	}
	repo := newStubRepo(task)
	gw := &stubGateway{}
	s := testScanner(repo, gw, time.Second, time.Minute)
	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	if gw.n != 0 || gw.statusCalls != 0 {
		t.Fatalf("cancelled task must not be reconciled: gw=%d statusCalls=%d", gw.n, gw.statusCalls)
	}
}

func TestScanOnce_RecoversPendingCommands(t *testing.T) {
	t.Parallel()
	repo := newStubRepo(testTask(testCmd("c1", model.CommandStatusPending)))
	gw := &stubGateway{}
	pub := &stubPublisher{}
	s := &TimeoutScanner{
		helper:             testHelper(repo, gw, pub),
		interval:           time.Second,
		executionWaitLimit: time.Minute,
	}
	s.scanOnce(context.Background())
	cmd := repo.get("t1").Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || gw.n != 1 {
		t.Fatalf("pending command not recovered: status=%s gw=%d", cmd.Status, gw.n)
	}
}

func TestReconcile_ExecutingStaysSendingAndPollsAgain(t *testing.T) {
	t.Parallel()
	c1 := testCmd("c1", model.CommandStatusSending)
	past := time.Now().Add(-time.Second)
	c1.DeadlineAt = &past
	repo := newStubRepo(testTask(c1))
	gw := &stubGateway{statusResult: &appport.GatewayCommandStatus{State: appport.GatewayCommandExecuting}}
	s := testScanner(repo, gw, time.Second, time.Minute)

	if err := s.reconcileCommand(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	cmd := repo.get("t1").Actions[0].Commands[0]
	if cmd.Status != model.CommandStatusSending || cmd.RetryCount != 0 || gw.n != 0 {
		t.Fatalf("cmd=%s retry=%d gw=%d", cmd.Status, cmd.RetryCount, gw.n)
	}
	if cmd.DeadlineAt == nil || !cmd.DeadlineAt.After(time.Now()) {
		t.Fatalf("deadline=%v, want future next check", cmd.DeadlineAt)
	}
}

// ─── CancelTask ──────────────────────────────────────────────────────────────

func TestCancelTask_CancelsPendingAndTerminatesTask(t *testing.T) {
	t.Parallel()
	sending := testCmd("c1", model.CommandStatusSending)
	pending := testCmd("c2", model.CommandStatusPending)
	runningAction := &model.DispatchAction{
		ID: "a1", TaskID: "t1", TenantID: "ten", Sequence: 1, Status: model.ActionStatusRunning,
		ExecutionPolicy: model.Sequential, Commands: []*model.ControlCommand{sending, pending},
	}
	nextAction := &model.DispatchAction{
		ID: "a2", TaskID: "t1", TenantID: "ten", Sequence: 2, Status: model.ActionStatusPending,
		ExecutionPolicy: model.Sequential, Commands: []*model.ControlCommand{testCmd("c3", model.CommandStatusPending)},
	}
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning, Version: 1,
		Actions: []*model.DispatchAction{runningAction, nextAction},
	}
	repo := newStubRepo(task)
	pub := &stubPublisher{}
	h := newCancelHandler(repo, &stubGateway{}, pub)

	res, err := h.Handle(context.Background(), CancelTask{TenantID: "ten", TaskID: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	stored := repo.get("t1")
	if res.Status != model.TaskStatusCancelled || stored.Status != model.TaskStatusCancelled {
		t.Fatalf("task status=%s", stored.Status)
	}
	if got := stored.Actions[0].Commands[0].Status; got != model.CommandStatusSending {
		t.Fatalf("sending command should be untouched, got %s", got)
	}
	if got := stored.Actions[0].Commands[1].Status; got != model.CommandStatusCancelled {
		t.Fatalf("pending command should be cancelled, got %s", got)
	}
	if stored.Actions[0].Status != model.ActionStatusCancelled || stored.Actions[1].Status != model.ActionStatusCancelled {
		t.Fatalf("action statuses = %s / %s", stored.Actions[0].Status, stored.Actions[1].Status)
	}
	if stored.Actions[1].Commands[0].Status != model.CommandStatusCancelled {
		t.Fatalf("next action command should be cancelled, got %s", stored.Actions[1].Commands[0].Status)
	}
	if pub.cancelled != 1 {
		t.Fatalf("expected 1 cancelled event, got %d", pub.cancelled)
	}
}

func TestCancelTask_AlreadyTerminal(t *testing.T) {
	t.Parallel()
	task := &model.DispatchTask{ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusCompleted, Version: 1}
	h := newCancelHandler(newStubRepo(task), &stubGateway{}, nil)
	if _, err := h.Handle(context.Background(), CancelTask{TenantID: "ten", TaskID: "t1"}); !errors.Is(err, domain.ErrTaskAlreadyDone) {
		t.Fatalf("want ErrTaskAlreadyDone, got %v", err)
	}
}

func TestCancelTask_WrongTenant(t *testing.T) {
	t.Parallel()
	task := &model.DispatchTask{ID: "t1", TenantID: "owner", Name: "n", Status: model.TaskStatusRunning, Version: 1}
	h := newCancelHandler(newStubRepo(task), &stubGateway{}, nil)
	if _, err := h.Handle(context.Background(), CancelTask{TenantID: "someone-else", TaskID: "t1"}); !errors.Is(err, domain.ErrTaskNotFound) {
		t.Fatalf("want ErrTaskNotFound, got %v", err)
	}
}

func TestCancelTask_VersionConflictRetries(t *testing.T) {
	t.Parallel()
	task := &model.DispatchTask{
		ID: "t1", TenantID: "ten", Name: "n", Status: model.TaskStatusRunning, Version: 1,
		Actions: []*model.DispatchAction{{
			ID: "a1", Sequence: 1, Status: model.ActionStatusRunning,
			Commands: []*model.ControlCommand{testCmd("c1", model.CommandStatusSending)},
		}},
	}
	repo := newStubRepo(task)
	repo.conflictsLeft = 1
	h := newCancelHandler(repo, &stubGateway{}, nil)
	if _, err := h.Handle(context.Background(), CancelTask{TenantID: "ten", TaskID: "t1"}); err != nil {
		t.Fatal(err)
	}
	if repo.get("t1").Status != model.TaskStatusCancelled {
		t.Fatal("cancel should succeed after one conflict retry")
	}
	if repo.applyCalls < 2 {
		t.Fatalf("applyCalls=%d", repo.applyCalls)
	}
}
