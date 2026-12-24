package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	dispatchcommand "github.com/mushroomyuan/vpp-backend/dispatch/application/command"
	dispatchquery "github.com/mushroomyuan/vpp-backend/dispatch/application/query"
	dispatchmodel "github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	gatewaypg "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/postgres"
	gatewaycommand "github.com/mushroomyuan/vpp-backend/gateway/application/command"
	gatewaymodel "github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	gatewayport "github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	gatewayinfrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
	gwevent "github.com/mushroomyuan/vpp-backend/platform/event/gateway"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	resourcecommand "github.com/mushroomyuan/vpp-backend/resource/application/command"
	resourcemodel "github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

type commandOutboxTestRow struct {
	ID         string
	CommandID  string
	TenantID   string
	EventType  string
	Payload    []byte
	OccurredAt time.Time
	Status     string
	Attempts   int
}

func TestCommandOutboxRecoveryAndDuplicateDelivery(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()
	tenantID := "tenant-command-outbox-recovery"
	e.CommandEvents.setPaused(true)
	defer e.CommandEvents.setPaused(false)
	taskID, commandID := submitCommandOutboxTask(t, ctx, tenantID, "outbox-recovery-device")

	var row commandOutboxTestRow
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPending && row.Attempts > 0
	}, "terminal event was not retained pending")
	require.Equal(t, gwevent.TypeCommandCompleted, row.EventType)
	require.Positive(t, row.Attempts)
	var executionStatus string
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
		"SELECT status FROM command_executions WHERE command_id = ?", commandID,
	).Scan(&executionStatus).Error)
	require.Equal(t, string(gatewaymodel.CommandExecutionSucceeded), executionStatus)
	require.Equal(t, 1, e.SentCommands.countByID(commandID))

	e.CommandEvents.setPaused(false)
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPublished
	}, "outbox row was not published after recovery")
	task := waitCommandOutboxTask(t, ctx, tenantID, taskID, dispatchmodel.TaskStatusCompleted)
	version := task.Version
	require.Equal(t, 1, e.SentCommands.countByID(commandID))

	stored := gatewaymodel.CommandOutboxEvent{
		ID: row.ID, CommandID: row.CommandID, TenantID: row.TenantID, EventType: row.EventType,
		Payload: row.Payload, OccurredAt: row.OccurredAt,
	}
	outcomes, err := e.CommandEvents.PublishBatch(ctx, []gatewaymodel.CommandOutboxEvent{stored})
	require.NoError(t, err)
	require.Len(t, outcomes, 1)
	require.NoError(t, outcomes[0])
	require.Never(t, func() bool {
		latest, err := getCommandOutboxTask(ctx, tenantID, taskID)
		return err != nil || latest.Version != version
	}, time.Second, 100*time.Millisecond, "duplicate terminal event advanced the task aggregate")
	require.Equal(t, 1, e.SentCommands.countByID(commandID))
}

func TestCommandOutboxPublishesFailureTerminal(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()
	tenantID := "tenant-command-outbox-failure"
	externalID := "outbox-failure-device"
	e.SentCommands.setFailure(externalID, errors.New("device offline"))
	e.CommandEvents.setPaused(true)
	defer e.CommandEvents.setPaused(false)
	taskID, commandID := submitCommandOutboxTask(t, ctx, tenantID, externalID)

	var row commandOutboxTestRow
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPending && row.Attempts > 0
	}, "failed terminal event was not retained")
	var payload gwevent.CommandCompletedPayload
	require.NoError(t, json.Unmarshal(row.Payload, &payload))
	require.False(t, payload.Success)
	require.Equal(t, "ems_send_failed", payload.ErrorCode)
	require.Contains(t, payload.ErrorMessage, "device offline")
	require.NotNil(t, payload.AckAt)

	e.CommandEvents.setPaused(false)
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPublished
	}, "failure event was not published")
	waitCommandOutboxTask(t, ctx, tenantID, taskID, dispatchmodel.TaskStatusFailed)
	require.Equal(t, 1, e.SentCommands.countByID(commandID))
}

func TestCommandExecutionTerminalAndOutboxRollbackTogether(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()
	tenantID := "tenant-command-outbox-rollback"
	cuCode, _ := seedCommandOutboxTarget(t, ctx, tenantID, "outbox-rollback-device")
	functionName := "fail_command_outbox_insert_it"
	triggerName := "fail_command_outbox_insert_it"
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Exec(fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger AS $$
		BEGIN RAISE EXCEPTION 'forced outbox insert failure'; END;
		$$ LANGUAGE plpgsql
	`, functionName)).Error)
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Exec(fmt.Sprintf(`
		CREATE TRIGGER %s BEFORE INSERT ON command_event_outbox
		FOR EACH ROW EXECUTE FUNCTION %s()
	`, triggerName, functionName)).Error)
	defer func() {
		_ = e.GatewayDB.DB().Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON command_event_outbox", triggerName)).Error
		_ = e.GatewayDB.DB().Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", functionName)).Error
	}()

	commandID := idgen.Must()
	_, err := e.Gateway.Commands.ExecuteCommand.Handle(ctx, gatewaycommand.ExecuteCommand{
		CommandID: commandID, TenantID: tenantID, CUCode: cuCode,
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: 1,
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return e.SentCommands.countByID(commandID) >= 1
	}, 5*time.Second, 20*time.Millisecond, "worker never reached EMS")
	var status string
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
		"SELECT status FROM command_executions WHERE command_id = ?", commandID,
	).Scan(&status).Error)
	require.Equal(t, string(gatewaymodel.CommandExecutionExecuting), status)
	var count int64
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
		"SELECT count(*) FROM command_event_outbox WHERE command_id = ?", commandID,
	).Scan(&count).Error)
	require.Zero(t, count, "terminal + outbox must roll back together")

	// Remove the fault. The lease expires and a later worker retry must recover
	// the still-executing record instead of leaving it stuck forever.
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON command_event_outbox", triggerName)).Error)
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", functionName)).Error)
	requireEventuallyf(t, func() bool {
		var terminalStatus string
		if err := e.GatewayDB.DB().WithContext(ctx).Raw(
			"SELECT status FROM command_executions WHERE command_id = ?", commandID,
		).Scan(&terminalStatus).Error; err != nil || terminalStatus != string(gatewaymodel.CommandExecutionSucceeded) {
			return false
		}
		var outboxCount int64
		err := e.GatewayDB.DB().WithContext(ctx).Raw(
			"SELECT count(*) FROM command_event_outbox WHERE command_id = ?", commandID,
		).Scan(&outboxCount).Error
		return err == nil && outboxCount == 1
	}, "worker did not recover after terminal persistence failure")
}

func TestCommandOutboxReclaimsStalePublishing(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()
	tenantID := "tenant-command-outbox-stale"
	cuCode, _ := seedCommandOutboxTarget(t, ctx, tenantID, "outbox-stale-device")
	e.CommandEvents.setDisabled(true)
	defer e.CommandEvents.setDisabled(false)
	commandID := idgen.Must()
	_, err := e.Gateway.Commands.ExecuteCommand.Handle(ctx, gatewaycommand.ExecuteCommand{
		CommandID: commandID, TenantID: tenantID, CUCode: cuCode,
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: 1,
	})
	require.NoError(t, err)
	var row commandOutboxTestRow
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPending
	}, "event did not reach pending")
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Exec(`
		UPDATE command_event_outbox SET status='publishing', claimed_at=?, attempts=1
		WHERE command_id=?
	`, time.Now().Add(-3*time.Minute), commandID).Error)
	e.CommandEvents.setDisabled(false)
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &row) == nil && row.Status == gatewaymodel.CommandOutboxStatusPublished
	}, "stale publishing row was not reclaimed")
	require.GreaterOrEqual(t, row.Attempts, 2)
	require.Equal(t, 1, e.SentCommands.countByID(commandID))
}

func TestCommandOutboxConcurrentClaimIsExclusive(t *testing.T) {
	e := sharedEnv
	ctx := context.Background()
	tenantID := "tenant-command-outbox-claim"
	cuCode, _ := seedCommandOutboxTarget(t, ctx, tenantID, "outbox-claim-device")
	e.CommandEvents.setDisabled(true)
	defer e.CommandEvents.setDisabled(false)
	commandID := idgen.Must()
	_, err := e.Gateway.Commands.ExecuteCommand.Handle(ctx, gatewaycommand.ExecuteCommand{
		CommandID: commandID, TenantID: tenantID, CUCode: cuCode,
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: 1,
	})
	require.NoError(t, err)
	var stored commandOutboxTestRow
	requireEventuallyf(t, func() bool {
		return loadCommandOutboxRow(ctx, commandID, &stored) == nil && stored.Status == gatewaymodel.CommandOutboxStatusPending
	}, "event did not reach pending")

	infra := gatewayinfrapg.NewCommandOutboxRepository(e.GatewayDB)
	repos := []gatewayport.CommandOutboxRepository{
		gatewaypg.NewCommandOutboxRepositoryPostgres(infra),
		gatewaypg.NewCommandOutboxRepositoryPostgres(infra),
	}
	var wg sync.WaitGroup
	results := make([][]gatewaymodel.CommandOutboxEvent, 2)
	errs := make([]error, 2)
	for i := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = repos[i].ClaimBatch(ctx, 1)
		}()
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	claimed := append(results[0], results[1]...)
	require.Len(t, claimed, 1)
	backlog, err := repos[0].Backlog(ctx)
	require.NoError(t, err)
	require.Positive(t, backlog.Pending, "publishing rows must be included in backlog")
	require.NoError(t, repos[0].MarkPublished(ctx, []string{claimed[0].ID}))
}

func submitCommandOutboxTask(t *testing.T, ctx context.Context, tenantID, externalID string) (taskID, commandID string) {
	t.Helper()
	cuCode, _ := seedCommandOutboxTarget(t, ctx, tenantID, externalID)
	result, err := sharedEnv.Dispatch.Commands.SubmitTask.Handle(ctx, dispatchcommand.SubmitTask{
		TenantID: tenantID, Name: "command-outbox-task",
		Actions: []dispatchcommand.SubmitActionDTO{{
			Name: "setpoint", Sequence: 1,
			Commands: []dispatchcommand.SubmitCommandDTO{{
				CUCode: cuCode, PointKey: string(contracts.MetricElectricalActivePowerSetpoint),
				Value: dispatchmodel.BoolCommandValue(true),
			}},
		}},
	})
	require.NoError(t, err)
	task, err := getCommandOutboxTask(ctx, tenantID, result.TaskID)
	require.NoError(t, err)
	require.Len(t, task.Actions, 1)
	require.Len(t, task.Actions[0].Commands, 1)
	return result.TaskID, task.Actions[0].Commands[0].ID
}

func seedCommandOutboxTarget(t *testing.T, ctx context.Context, tenantID, externalID string) (cuCode, external string) {
	t.Helper()
	site, err := sharedEnv.Resource.Commands.CreateSite.Handle(ctx, resourcecommand.CreateSite{TenantID: tenantID, Name: "outbox-site"})
	require.NoError(t, err)
	assetID := mustAsset(t, ctx, sharedEnv, tenantID, site.SiteID, "outbox-asset")
	cuCode = mustCU(t, ctx, sharedEnv, tenantID, assetID, "outbox-cu", "battery")
	mustPoint(t, ctx, sharedEnv, tenantID, assetID, cuCode, contracts.MetricElectricalActivePowerSetpoint, resourcemodel.AccessModeWrite)
	_, err = sharedEnv.Gateway.Commands.CreateMapping.Handle(ctx, gatewaycommand.CreateMapping{
		TenantID: tenantID, ExternalSystem: "ems-test", ExternalID: externalID, CUCode: cuCode,
	})
	require.NoError(t, err)
	return cuCode, externalID
}

func loadCommandOutboxRow(ctx context.Context, commandID string, row *commandOutboxTestRow) error {
	return sharedEnv.GatewayDB.DB().WithContext(ctx).Raw(`
		SELECT id, command_id, tenant_id, event_type, payload, occurred_at, status, attempts
		FROM command_event_outbox WHERE command_id = ?
	`, commandID).Scan(row).Error
}

func getCommandOutboxTask(ctx context.Context, tenantID, taskID string) (*dispatchmodel.DispatchTask, error) {
	result, err := sharedEnv.Dispatch.Queries.GetTask.Handle(ctx, dispatchquery.GetTask{TenantID: tenantID, TaskID: taskID})
	if err != nil {
		return nil, err
	}
	return result.Task, nil
}

func waitCommandOutboxTask(t *testing.T, ctx context.Context, tenantID, taskID string, status dispatchmodel.TaskStatus) *dispatchmodel.DispatchTask {
	t.Helper()
	var task *dispatchmodel.DispatchTask
	requireEventuallyf(t, func() bool {
		var err error
		task, err = getCommandOutboxTask(ctx, tenantID, taskID)
		return err == nil && task.Status == status
	}, "task %s did not reach %s", taskID, status)
	return task
}
