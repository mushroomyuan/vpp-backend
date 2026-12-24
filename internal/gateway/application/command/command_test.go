package command

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/gateway/domain"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/binding"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

type stubMappingRepo struct {
	byExternal      *model.DeviceMapping
	byCU            *model.DeviceMapping
	getExtErr       error
	getCUErr        error
	disabledID      string
	disabledVersion int64
	disableErr      error
}

func (r *stubMappingRepo) Create(context.Context, *model.DeviceMapping) error {
	return errors.New("not implemented")
}
func (r *stubMappingRepo) Delete(context.Context, string, string) error {
	return errors.New("not implemented")
}
func (r *stubMappingRepo) List(context.Context, string) ([]*model.DeviceMapping, error) {
	return nil, errors.New("not implemented")
}

func (r *stubMappingRepo) ListActiveTenants(context.Context) ([]string, error) {
	return nil, errors.New("not implemented")
}

func (r *stubMappingRepo) Disable(_ context.Context, _, id string) error {
	if r.disableErr != nil {
		return r.disableErr
	}
	r.disabledID = id
	return nil
}

func (r *stubMappingRepo) DisableIfOlder(_ context.Context, _, id string, resourceVersion int64) error {
	if r.disableErr != nil {
		return r.disableErr
	}
	r.disabledID = id
	r.disabledVersion = resourceVersion
	return nil
}

func (r *stubMappingRepo) GetByExternalID(context.Context, string, string, string) (*model.DeviceMapping, error) {
	if r.getExtErr != nil {
		return nil, r.getExtErr
	}
	return r.byExternal, nil
}

func (r *stubMappingRepo) GetByCUCode(context.Context, string, string) (*model.DeviceMapping, error) {
	if r.getCUErr != nil {
		return nil, r.getCUErr
	}
	return r.byCU, nil
}

type stubBindings struct {
	snap   binding.Snapshot
	origin string
	err    error
	n      int
}

func (s *stubBindings) Load(context.Context, string, string) (binding.Snapshot, string, error) {
	s.n++
	if s.err != nil {
		return binding.Snapshot{}, "", s.err
	}
	origin := s.origin
	if origin == "" {
		origin = binding.OriginFresh
	}
	return s.snap, origin, nil
}

type stubTelemetryClient struct {
	last *model.StandardTelemetry
	err  error
	n    int
}

func (c *stubTelemetryClient) Ingest(_ context.Context, t *model.StandardTelemetry) error {
	c.n++
	c.last = t
	return c.err
}

type stubEMSClient struct {
	n             int
	lastSystem    string
	lastExtID     string
	lastCommand   string
	lastValue     float64
	err           error
	nonIdempotent bool
}

func (c *stubEMSClient) IdempotentSubmit(string) bool { return !c.nonIdempotent }

func (c *stubEMSClient) SendCommand(_ context.Context, _, externalSystem, externalID, command string, value float64) error {
	c.n++
	c.lastSystem = externalSystem
	c.lastExtID = externalID
	c.lastCommand = command
	c.lastValue = value
	return c.err
}

func activeMapping() *model.DeviceMapping {
	return &model.DeviceMapping{
		ID:             "m1",
		TenantID:       "tenant",
		ExternalSystem: "ems-sg",
		ExternalID:     "dev-1",
		CUCode:         "cu-1",
		Status:         model.MappingStatusActive,
	}
}

func TestReceiveTelemetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bindings := binding.Snapshot{Bindings: []binding.Binding{{
		PointID: "p1", MetricID: string(contracts.MetricElectricalActivePower),
		ExternalAddress: "HOLDING_40001", AccessMode: binding.AccessRead,
		Scale: 0.5, Offset: 0.5, Enabled: true, Revision: 1,
	}}}
	sample := func(metrics ...model.ExternalMetric) *model.ExternalTelemetry {
		if metrics == nil {
			metrics = []model.ExternalMetric{{ExternalAddress: "HOLDING_40001", Value: 24}}
		}
		return &model.ExternalTelemetry{
			TenantID: "tenant", ExternalSystem: "ems-sg", ExternalID: "dev-1",
			Timestamp: time.Unix(1700000000, 0).UTC(),
			Metrics:   metrics,
		}
	}

	t.Run("converts known and isolates unknown", func(t *testing.T) {
		t.Parallel()
		repo := &stubMappingRepo{byExternal: activeMapping()}
		tel := &stubTelemetryClient{}
		src := &stubBindings{snap: bindings}
		h := receiveTelemetryHandler{mappingRepo: repo, bindings: src, telemetryClient: tel}

		res, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: sample(
			model.ExternalMetric{ExternalAddress: "HOLDING_40001", Value: 24},
			model.ExternalMetric{ExternalAddress: "NOT_A_POINT", Value: 9},
		)})
		if err != nil {
			t.Fatal(err)
		}
		if res.Accepted != 1 || res.Isolated != 1 {
			t.Fatalf("result = %+v", res)
		}
		if tel.n != 1 || tel.last == nil {
			t.Fatal("Ingest not called")
		}
		if tel.last.CUCode != "cu-1" || tel.last.TenantID != "tenant" {
			t.Fatalf("mapped fields: %+v", tel.last)
		}
		if len(tel.last.Metrics) != 1 ||
			tel.last.Metrics[0].MetricID != string(contracts.MetricElectricalActivePower) ||
			tel.last.Metrics[0].Type != model.MetricTypeAnalog ||
			tel.last.Metrics[0].Quality != model.QualityGood ||
			tel.last.Metrics[0].Value != 12.5 {
			t.Fatalf("metrics = %+v", tel.last.Metrics)
		}
	})

	t.Run("all unknown skips telemetry", func(t *testing.T) {
		t.Parallel()
		tel := &stubTelemetryClient{}
		h := receiveTelemetryHandler{
			mappingRepo:     &stubMappingRepo{byExternal: activeMapping()},
			bindings:        &stubBindings{snap: bindings},
			telemetryClient: tel,
		}
		res, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: sample(
			model.ExternalMetric{ExternalAddress: "NOT_A_POINT", Value: 1},
		)})
		if err != nil || res.Accepted != 0 || res.Isolated != 1 || tel.n != 0 {
			t.Fatalf("err=%v res=%+v ingest=%d", err, res, tel.n)
		}
	})

	t.Run("binding load failure does not pass through", func(t *testing.T) {
		t.Parallel()
		tel := &stubTelemetryClient{}
		h := receiveTelemetryHandler{
			mappingRepo:     &stubMappingRepo{byExternal: activeMapping()},
			bindings:        &stubBindings{err: errors.New("resource down")},
			telemetryClient: tel,
		}
		if _, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: sample()}); err == nil || tel.n != 0 {
			t.Fatalf("err=%v ingest=%d", err, tel.n)
		}
	})

	t.Run("invalid input", func(t *testing.T) {
		t.Parallel()
		src := &stubBindings{}
		h := receiveTelemetryHandler{mappingRepo: &stubMappingRepo{}, bindings: src, telemetryClient: &stubTelemetryClient{}}
		_, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: &model.ExternalTelemetry{}})
		if err == nil || src.n != 0 {
			t.Fatal("want validation error before binding load")
		}
	})

	t.Run("not found", func(t *testing.T) {
		t.Parallel()
		repo := &stubMappingRepo{getExtErr: domain.ErrMappingNotFound}
		tel := &stubTelemetryClient{}
		src := &stubBindings{}
		h := receiveTelemetryHandler{mappingRepo: repo, bindings: src, telemetryClient: tel}
		_, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: &model.ExternalTelemetry{
			TenantID: "t", ExternalSystem: "s", ExternalID: "e",
			Timestamp: time.Now(), Metrics: []model.ExternalMetric{{ExternalAddress: "p", Value: 1}},
		}})
		if !errors.Is(err, domain.ErrMappingNotFound) || tel.n != 0 || src.n != 0 {
			t.Fatalf("err=%v ingest=%d loads=%d", err, tel.n, src.n)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		t.Parallel()
		m := activeMapping()
		m.Status = model.MappingStatusDisabled
		repo := &stubMappingRepo{byExternal: m}
		tel := &stubTelemetryClient{}
		h := receiveTelemetryHandler{mappingRepo: repo, bindings: &stubBindings{}, telemetryClient: tel}
		_, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: sample()})
		if !errors.Is(err, domain.ErrMappingDisabled) || tel.n != 0 {
			t.Fatalf("err=%v ingest=%d", err, tel.n)
		}
	})

	t.Run("ingest failure", func(t *testing.T) {
		t.Parallel()
		repo := &stubMappingRepo{byExternal: activeMapping()}
		tel := &stubTelemetryClient{err: errors.New("downstream")}
		h := receiveTelemetryHandler{mappingRepo: repo, bindings: &stubBindings{snap: bindings}, telemetryClient: tel}
		_, err := h.Handle(ctx, ReceiveTelemetry{Telemetry: sample()})
		if err == nil {
			t.Fatal("want error")
		}
	})
}

func writableSetpoint() binding.Snapshot {
	return binding.Snapshot{Bindings: []binding.Binding{{
		PointID: "p1", MetricID: string(contracts.MetricElectricalActivePowerSetpoint),
		ExternalAddress: "REG_SET_P", AccessMode: binding.AccessWrite,
		Scale: -0.5, Offset: 1, Enabled: true, Revision: 4,
	}}}
}

func TestExecuteCommand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	valid := ExecuteCommand{
		CommandID: "cmd-1", TenantID: "tenant", CUCode: "cu-1",
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: -8,
	}

	t.Run("validation", func(t *testing.T) {
		t.Parallel()
		src := &stubBindings{}
		h := executeCommandHandler{
			executions:  newStubExecutionRepo(),
			mappingRepo: &stubMappingRepo{}, bindings: src, emsClient: &stubEMSClient{},
		}
		for _, cmd := range []ExecuteCommand{
			{TenantID: "", CUCode: "c", PointKey: "p", CommandID: "i"},
			{TenantID: "t", CUCode: "", PointKey: "p", CommandID: "i"},
			{TenantID: "t", CUCode: "c", PointKey: "", CommandID: "i"},
			{TenantID: "t", CUCode: "c", PointKey: "p", CommandID: ""},
		} {
			if _, err := h.Handle(ctx, cmd); err == nil {
				t.Fatalf("want error for %+v", cmd)
			}
		}
		if src.n != 0 {
			t.Fatal("validation should not load bindings")
		}
	})

	t.Run("success sends device address", func(t *testing.T) {
		t.Parallel()
		repo := &stubMappingRepo{byCU: activeMapping()}
		ems := &stubEMSClient{}
		executions := newStubExecutionRepo()
		h := executeCommandHandler{
			executions:  executions,
			mappingRepo: repo, bindings: &stubBindings{snap: writableSetpoint()}, emsClient: ems,
		}

		res, err := h.Handle(ctx, valid)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExternalSystem != "ems-sg" || res.ExternalID != "dev-1" {
			t.Fatalf("res = %+v", res)
		}
		// Execution is now performed by the worker; the handler must persist the
		// translated plan without touching EMS in the request context.
		if ems.n != 0 {
			t.Fatalf("handler called EMS synchronously: n=%d", ems.n)
		}
		rec := executions.record(valid.CommandID)
		if rec == nil || rec.Status != model.CommandExecutionAccepted ||
			rec.ExecutionPlanVersion != 1 || rec.TargetAddress != "REG_SET_P" || rec.TargetValue != 18 ||
			rec.NextAttemptAt == nil || executions.completeCalls != 0 {
			t.Fatalf("persisted plan=%+v completeCalls=%d", rec, executions.completeCalls)
		}
	})

	t.Run("suspicious binding does not send", func(t *testing.T) {
		t.Parallel()
		ems := &stubEMSClient{}
		cases := []struct {
			name string
			src  *stubBindings
			cmd  ExecuteCommand
		}{
			{name: "fallback", src: &stubBindings{snap: writableSetpoint(), origin: binding.OriginFallback}, cmd: valid},
			{name: "revision", src: &stubBindings{snap: writableSetpoint()}, cmd: ExecuteCommand{
				CommandID: valid.CommandID, TenantID: valid.TenantID, CUCode: valid.CUCode,
				PointKey: valid.PointKey, Value: valid.Value, BindingRevision: 3,
			}},
			{name: "missing", src: &stubBindings{}, cmd: valid},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := executeCommandHandler{
					executions:  newStubExecutionRepo(),
					mappingRepo: &stubMappingRepo{byCU: activeMapping()},
					bindings:    tc.src, emsClient: ems,
				}
				_, err := h.Handle(ctx, tc.cmd)
				if !errors.Is(err, domain.ErrCommandRejected) || ems.n != 0 {
					t.Fatalf("err=%v ems=%d", err, ems.n)
				}
			})
		}
	})

	t.Run("non-idempotent adapter is rejected before acceptance", func(t *testing.T) {
		t.Parallel()
		executions := newStubExecutionRepo()
		h := executeCommandHandler{
			executions:  executions,
			mappingRepo: &stubMappingRepo{byCU: activeMapping()},
			bindings:    &stubBindings{snap: writableSetpoint()},
			emsClient:   &stubEMSClient{nonIdempotent: true},
		}
		if _, err := h.Handle(ctx, valid); !errors.Is(err, domain.ErrEMSNotIdempotent) {
			t.Fatalf("err=%v, want ErrEMSNotIdempotent", err)
		}
		if executions.record(valid.CommandID) != nil {
			t.Fatal("non-idempotent target must not enter the execution table")
		}
	})

	t.Run("not found and disabled", func(t *testing.T) {
		t.Parallel()
		ems := &stubEMSClient{}
		src := &stubBindings{}
		h1 := executeCommandHandler{
			executions:  newStubExecutionRepo(),
			mappingRepo: &stubMappingRepo{getCUErr: domain.ErrMappingNotFound},
			bindings:    src, emsClient: ems,
		}
		if _, err := h1.Handle(ctx, valid); !errors.Is(err, domain.ErrMappingNotFound) || ems.n != 0 || src.n != 0 {
			t.Fatalf("not found: err=%v n=%d loads=%d", err, ems.n, src.n)
		}

		m := activeMapping()
		m.Disable()
		h2 := executeCommandHandler{
			executions:  newStubExecutionRepo(),
			mappingRepo: &stubMappingRepo{byCU: m},
			bindings:    src, emsClient: ems,
		}
		if _, err := h2.Handle(ctx, valid); !errors.Is(err, domain.ErrMappingDisabled) || src.n != 0 {
			t.Fatalf("disabled: %v loads=%d", err, src.n)
		}
	})

	t.Run("binding load failure does not send", func(t *testing.T) {
		t.Parallel()
		ems := &stubEMSClient{}
		h := executeCommandHandler{
			executions:  newStubExecutionRepo(),
			mappingRepo: &stubMappingRepo{byCU: activeMapping()},
			bindings:    &stubBindings{err: errors.New("resource down")},
			emsClient:   ems,
		}
		if _, err := h.Handle(ctx, valid); err == nil || errors.Is(err, domain.ErrCommandRejected) || ems.n != 0 {
			t.Fatalf("err=%v ems=%d", err, ems.n)
		}
	})
}

func TestDisableMappingByCUCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := disableMappingByCUCodeHandler{repo: &stubMappingRepo{}}

	if _, err := h.Handle(ctx, DisableMappingByCUCode{}); err == nil {
		t.Fatal("want validation error")
	}

	repoMiss := &stubMappingRepo{getCUErr: domain.ErrMappingNotFound}
	hMiss := disableMappingByCUCodeHandler{repo: repoMiss}
	if _, err := hMiss.Handle(ctx, DisableMappingByCUCode{TenantID: "t", CUCode: "cu"}); err != nil {
		t.Fatalf("idempotent miss: %v", err)
	}
	if repoMiss.disabledID != "" {
		t.Fatal("should not Disable on miss")
	}

	repo := &stubMappingRepo{byCU: activeMapping()}
	hOK := disableMappingByCUCodeHandler{repo: repo}
	if _, err := hOK.Handle(ctx, DisableMappingByCUCode{TenantID: "tenant", CUCode: "cu-1"}); err != nil {
		t.Fatal(err)
	}
	if repo.disabledID != "m1" {
		t.Fatalf("disabledID = %q", repo.disabledID)
	}

	// A versioned event goes through the guard: the recorded version makes a
	// replayed/older event a no-op instead of overwriting newer state.
	repoVersioned := &stubMappingRepo{byCU: activeMapping()}
	hVersioned := disableMappingByCUCodeHandler{repo: repoVersioned}
	if _, err := hVersioned.Handle(ctx, DisableMappingByCUCode{
		TenantID: "tenant", CUCode: "cu-1", ResourceVersion: 7,
	}); err != nil {
		t.Fatal(err)
	}
	if repoVersioned.disabledVersion != 7 {
		t.Fatalf("versioned disable recorded version %d, want 7", repoVersioned.disabledVersion)
	}

	// Events that predate versioning (version 0) still disable unconditionally.
	repoLegacy := &stubMappingRepo{byCU: activeMapping()}
	hLegacy := disableMappingByCUCodeHandler{repo: repoLegacy}
	if _, err := hLegacy.Handle(ctx, DisableMappingByCUCode{TenantID: "tenant", CUCode: "cu-1"}); err != nil {
		t.Fatal(err)
	}
	if repoLegacy.disabledID != "m1" || repoLegacy.disabledVersion != 0 {
		t.Fatalf("legacy disable id=%q version=%d", repoLegacy.disabledID, repoLegacy.disabledVersion)
	}
}

// stubExecutionRepo models the claim/conditional-update contract in memory.
type stubExecutionRepo struct {
	mu            sync.Mutex
	records       map[string]*model.CommandExecution
	claimErr      error
	getErr        error
	updateErr     error
	completeErr   error
	claimCalls    int
	updateCalls   int
	completeCalls int
}

func newStubExecutionRepo() *stubExecutionRepo {
	return &stubExecutionRepo{records: make(map[string]*model.CommandExecution)}
}

func (r *stubExecutionRepo) Claim(_ context.Context, e *model.CommandExecution) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claimCalls++
	if r.claimErr != nil {
		return false, r.claimErr
	}
	if _, ok := r.records[e.CommandID]; ok {
		return false, nil
	}
	c := *e
	r.records[e.CommandID] = &c
	return true, nil
}

func (r *stubExecutionRepo) Get(_ context.Context, tenantID, commandID string) (*model.CommandExecution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return nil, r.getErr
	}
	rec, ok := r.records[commandID]
	if !ok || rec.TenantID != tenantID {
		return nil, domain.ErrCommandNotFound
	}
	c := *rec
	return &c, nil
}

func (r *stubExecutionRepo) Abandon(_ context.Context, candidate *model.CommandExecution) (*model.CommandExecution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.records[candidate.CommandID]; ok {
		if existing.TenantID != candidate.TenantID {
			return nil, domain.ErrCommandConflict
		}
		c := *existing
		return &c, nil
	}
	c := *candidate
	r.records[c.CommandID] = &c
	return &c, nil
}

func (r *stubExecutionRepo) ClaimNextDue(context.Context, time.Time, time.Duration) (*model.CommandExecution, bool, error) {
	return nil, false, nil
}

func (r *stubExecutionRepo) CompleteTerminal(_ context.Context, e *model.CommandExecution, leaseToken string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.completeCalls++
	if r.completeErr != nil {
		return false, r.completeErr
	}
	rec, ok := r.records[e.CommandID]
	if !ok || rec.TenantID != e.TenantID || rec.Status != model.CommandExecutionExecuting || rec.LeaseToken != leaseToken {
		return false, nil
	}
	c := *e
	c.Version = rec.Version + 1
	r.records[e.CommandID] = &c
	return true, nil
}

func (r *stubExecutionRepo) ReleaseForRetry(_ context.Context, e *model.CommandExecution, leaseToken string, next time.Time, lastError string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[e.CommandID]
	if !ok || rec.LeaseToken != leaseToken {
		return false, nil
	}
	rec.LeaseToken = ""
	rec.LeaseExpiresAt = nil
	rec.NextAttemptAt = &next
	rec.LastError = lastError
	return true, nil
}

func (r *stubExecutionRepo) put(e *model.CommandExecution) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := *e
	r.records[c.CommandID] = &c
}

func (r *stubExecutionRepo) record(commandID string) *model.CommandExecution {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[commandID]
	if !ok {
		return nil
	}
	c := *rec
	return &c
}

func testDuplicateCommand() ExecuteCommand {
	return ExecuteCommand{
		CommandID: "dup-1", TenantID: "tenant", CUCode: "cu-1",
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: -8,
	}
}

func TestExecuteCommandDuplicateIsIdempotent(t *testing.T) {
	ctx := context.Background()
	repo := newStubExecutionRepo()
	mappings := &stubMappingRepo{byCU: activeMapping()}
	bindings := &stubBindings{snap: writableSetpoint()}
	ems := &stubEMSClient{}
	h := executeCommandHandler{
		mappingRepo: mappings, executions: repo, bindings: bindings, emsClient: ems,
	}
	cmd := testDuplicateCommand()

	if _, err := h.Handle(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if ems.n != 0 || repo.claimCalls != 1 || repo.completeCalls != 0 {
		t.Fatalf("first call ems=%d claims=%d completions=%d", ems.n, repo.claimCalls, repo.completeCalls)
	}

	// The mapping is disabled after acceptance; a duplicate call must use the
	// recorded state and must not re-validate current mappings or bindings.
	mappings.byCU.Disable()
	if _, err := h.Handle(ctx, cmd); err != nil {
		t.Fatalf("duplicate after mapping disabled: %v", err)
	}
	if ems.n != 0 || bindings.n != 1 || repo.claimCalls != 1 {
		t.Fatalf("duplicate did work: ems=%d loads=%d claims=%d", ems.n, bindings.n, repo.claimCalls)
	}
	if repo.completeCalls != 0 {
		t.Fatalf("handler wrote a terminal state, completions=%d", repo.completeCalls)
	}
	if rec := repo.record(cmd.CommandID); rec == nil || rec.Status != model.CommandExecutionAccepted {
		t.Fatalf("record=%+v", rec)
	}
}

func TestExecuteCommandDuplicateConflict(t *testing.T) {
	ctx := context.Background()
	repo := newStubExecutionRepo()
	h := executeCommandHandler{
		mappingRepo: &stubMappingRepo{byCU: activeMapping()},
		executions:  repo,
		bindings:    &stubBindings{snap: writableSetpoint()},
		emsClient:   &stubEMSClient{},
	}
	cmd := testDuplicateCommand()
	if _, err := h.Handle(ctx, cmd); err != nil {
		t.Fatal(err)
	}

	changed := cmd
	changed.Value = -7
	_, err := h.Handle(ctx, changed)
	if !errors.Is(err, domain.ErrCommandConflict) {
		t.Fatalf("want ErrCommandConflict, got %v", err)
	}
	if rec := repo.record(cmd.CommandID); rec == nil || rec.Status != model.CommandExecutionAccepted {
		t.Fatalf("record changed by conflicting request: %+v", rec)
	}
}

func TestExecuteCommandDuplicateFailedDoesNotResend(t *testing.T) {
	ctx := context.Background()
	repo := newStubExecutionRepo()
	cmd := testDuplicateCommand()
	execution, err := model.NewCommandExecution(
		cmd.CommandID, cmd.TenantID, cmd.CUCode, cmd.PointKey, commandRequestHash(cmd),
		"ems-sg", "dev-1", time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}
	finished := time.Now()
	execution.Status = model.CommandExecutionFailed
	execution.ErrorCode = "ems_send_failed"
	execution.FinishedAt = &finished
	repo.put(execution)
	ems := &stubEMSClient{}
	h := executeCommandHandler{
		mappingRepo: &stubMappingRepo{byCU: activeMapping()},
		executions:  repo,
		bindings:    &stubBindings{snap: writableSetpoint()},
		emsClient:   ems,
	}
	if _, err := h.Handle(ctx, cmd); err == nil {
		t.Fatal("duplicate of failed record should fail")
	}
	if ems.n != 0 {
		t.Fatalf("duplicate of failed record reached EMS: n=%d", ems.n)
	}
}
func TestExecuteCommandClaimFailureDoesNotSend(t *testing.T) {
	ctx := context.Background()
	repo := newStubExecutionRepo()
	repo.claimErr = errors.New("db down")
	ems := &stubEMSClient{}
	h := executeCommandHandler{
		mappingRepo: &stubMappingRepo{byCU: activeMapping()},
		executions:  repo,
		bindings:    &stubBindings{snap: writableSetpoint()},
		emsClient:   ems,
	}
	if _, err := h.Handle(ctx, testDuplicateCommand()); err == nil {
		t.Fatal("claim error should fail the call")
	}
	if ems.n != 0 {
		t.Fatalf("claim error still reached external side effects: ems=%d", ems.n)
	}
}

func TestExecuteCommandDoesNotRevealOtherTenantsCommand(t *testing.T) {
	ctx := context.Background()
	repo := newStubExecutionRepo()
	other, err := model.NewCommandExecution(
		"dup-1", "other-tenant", "cu-1", "point", "hash", "ems", "dev-1", time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}
	repo.put(other)
	ems := &stubEMSClient{}
	h := executeCommandHandler{
		mappingRepo: &stubMappingRepo{byCU: activeMapping()},
		executions:  repo,
		bindings:    &stubBindings{snap: writableSetpoint()},
		emsClient:   ems,
	}
	cmd := testDuplicateCommand()
	_, err = h.Handle(ctx, cmd)
	if !errors.Is(err, domain.ErrCommandConflict) {
		t.Fatalf("want ErrCommandConflict, got %v", err)
	}
	if ems.n != 0 {
		t.Fatalf("cross-tenant duplicate reached side effects: ems=%d", ems.n)
	}
}

func TestExecuteCommandDuplicateInFlight(t *testing.T) {
	ctx := context.Background()
	cmd := testDuplicateCommand()
	execution, err := model.NewCommandExecution(
		cmd.CommandID, cmd.TenantID, cmd.CUCode, cmd.PointKey, commandRequestHash(cmd),
		"ems-sg", "dev-1", time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := execution.MarkExecuting(time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := newStubExecutionRepo()
	repo.put(execution)
	ems := &stubEMSClient{}
	bindings := &stubBindings{snap: writableSetpoint()}
	h := executeCommandHandler{
		mappingRepo: &stubMappingRepo{getCUErr: errors.New("mapping must not be consulted on duplicate")},
		executions:  repo,
		bindings:    bindings,
		emsClient:   ems,
	}
	res, err := h.Handle(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExternalSystem != "ems-sg" || res.ExternalID != "dev-1" {
		t.Fatalf("response=%+v", res)
	}
	if ems.n != 0 || bindings.n != 0 || repo.completeCalls != 0 {
		t.Fatalf("in-flight duplicate caused work: ems=%d binds=%d completions=%d", ems.n, bindings.n, repo.completeCalls)
	}
}
