package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	gatewaypg "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/postgres"
	gatewaycommand "github.com/mushroomyuan/vpp-backend/gateway/application/command"
	gatewaymodel "github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	gatewayinfrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
)

// TestAbandonAndClaimAreMutuallyExclusive models the P1 race: a late
// ExecuteCommand Claim and an Abandon tombstone start together for a fresh ID.
// The command_id primary key must let exactly one of them win.
func TestAbandonAndClaimAreMutuallyExclusive(t *testing.T) {
	ctx := context.Background()
	e := sharedEnv
	repo := gatewaypg.NewCommandExecutionRepositoryPostgres(
		gatewayinfrapg.NewCommandExecutionRepository(e.GatewayDB),
	)
	tenantID := "tenant-command-fence-race"

	for i := 0; i < 10; i++ {
		commandID := idgen.Must()
		now := time.Now()
		candidate, err := gatewaymodel.NewCommandExecution(
			commandID, tenantID, "cu", "point", "race-hash", "ems-test", "device", now,
		)
		require.NoError(t, err)
		// Keep the live worker out of this repository-level race.
		candidate.ExecutionPlanVersion = 0
		tombstone := gatewaymodel.NewAbandonedCommandExecution(commandID, tenantID, now)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var inserted bool
		var claimErr error
		var abandoned *gatewaymodel.CommandExecution
		var abandonErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			inserted, claimErr = repo.Claim(ctx, candidate)
		}()
		go func() {
			defer wg.Done()
			<-start
			abandoned, abandonErr = repo.Abandon(ctx, tombstone)
		}()
		close(start)
		wg.Wait()
		require.NoError(t, claimErr)
		require.NoError(t, abandonErr)

		got, err := repo.Get(ctx, tenantID, commandID)
		require.NoError(t, err)
		var outboxCount int64
		require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
			"SELECT count(*) FROM command_event_outbox WHERE command_id = ?", commandID,
		).Scan(&outboxCount).Error)

		switch got.Status {
		case gatewaymodel.CommandExecutionAccepted:
			require.True(t, inserted, "Claim must be the only winner")
			require.Equal(t, gatewaymodel.CommandExecutionAccepted, abandoned.Status)
			require.Zero(t, outboxCount)
		case gatewaymodel.CommandExecutionFailed:
			require.False(t, inserted, "Abandon must prevent the Claim insert")
			require.Equal(t, gatewaymodel.CommandExecutionFailed, abandoned.Status)
			require.Equal(t, "gateway_not_accepted", abandoned.ErrorCode)
			require.EqualValues(t, 1, outboxCount)
		default:
			t.Fatalf("unexpected winner state %s", got.Status)
		}
	}
}

// TestLateExecuteCommandCannotResurrectAbandonedID covers the P1 terminal
// case: once the tombstone exists, a later ExecuteCommand must not reach EMS.
func TestLateExecuteCommandCannotResurrectAbandonedID(t *testing.T) {
	ctx := context.Background()
	e := sharedEnv
	tenantID := "tenant-command-fence-late"
	cuCode, _ := seedCommandOutboxTarget(t, ctx, tenantID, "fence-late-device")
	commandID := idgen.Must()

	result, err := e.Gateway.Commands.AbandonUnacceptedCommand.Handle(ctx, gatewaycommand.AbandonUnacceptedCommand{
		TenantID: tenantID, CommandID: commandID,
	})
	require.NoError(t, err)
	require.Equal(t, gatewaymodel.CommandExecutionFailed, result.Execution.Status)
	require.Equal(t, "gateway_not_accepted", result.Execution.ErrorCode)

	_, err = e.Gateway.Commands.ExecuteCommand.Handle(ctx, gatewaycommand.ExecuteCommand{
		CommandID: commandID, TenantID: tenantID, CUCode: cuCode,
		PointKey: string(contracts.MetricElectricalActivePowerSetpoint), Value: 1,
	})
	require.Error(t, err)
	require.Zero(t, e.SentCommands.countByID(commandID), "tombstoned ID must never reach EMS")

	// Repeated abandon is idempotent and leaves exactly one terminal event.
	again, err := e.Gateway.Commands.AbandonUnacceptedCommand.Handle(ctx, gatewaycommand.AbandonUnacceptedCommand{
		TenantID: tenantID, CommandID: commandID,
	})
	require.NoError(t, err)
	require.Equal(t, gatewaymodel.CommandExecutionFailed, again.Execution.Status)
	var count int64
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
		"SELECT count(*) FROM command_event_outbox WHERE command_id = ?", commandID,
	).Scan(&count).Error)
	require.EqualValues(t, 1, count)
}

// TestCommandExecutionLeaseFencesStaleWorker exercises the real SQL that
// prevents a worker whose lease was reclaimed from writing the terminal result.
func TestCommandExecutionLeaseFencesStaleWorker(t *testing.T) {
	ctx := context.Background()
	e := sharedEnv
	repo := gatewaypg.NewCommandExecutionRepositoryPostgres(
		gatewayinfrapg.NewCommandExecutionRepository(e.GatewayDB),
	)
	tenantID := "tenant-command-lease-fence"
	commandID := idgen.Must()
	base := time.Now().Add(time.Hour)
	execution, err := gatewaymodel.NewCommandExecution(
		commandID, tenantID, "cu", "point", "lease-hash", "ems-test", "device", base,
	)
	require.NoError(t, err)
	execution.ExecutionPlanVersion = 1
	execution.TargetAddress = "CMD"
	execution.TargetValue = 1
	execution.NextAttemptAt = &base
	inserted, err := repo.Claim(ctx, execution)
	require.NoError(t, err)
	require.True(t, inserted)

	first, claimed, err := repo.ClaimNextDue(ctx, base.Add(2*time.Minute), 30*time.Second)
	require.NoError(t, err)
	require.True(t, claimed)
	firstToken := first.LeaseToken

	// Lease expiry lets a second worker claim; its token replaces the first.
	second, claimed, err := repo.ClaimNextDue(ctx, base.Add(3*time.Minute), 30*time.Second)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NotEqual(t, firstToken, second.LeaseToken)

	require.NoError(t, first.MarkSucceeded(base.Add(4*time.Minute)))
	applied, err := repo.CompleteTerminal(ctx, first, firstToken)
	require.NoError(t, err)
	require.False(t, applied, "stale lease token must not write a terminal state")

	require.NoError(t, second.MarkSucceeded(base.Add(5*time.Minute)))
	applied, err = repo.CompleteTerminal(ctx, second, second.LeaseToken)
	require.NoError(t, err)
	require.True(t, applied)

	got, err := repo.Get(ctx, tenantID, commandID)
	require.NoError(t, err)
	require.Equal(t, gatewaymodel.CommandExecutionSucceeded, got.Status)
	var count int64
	require.NoError(t, e.GatewayDB.DB().WithContext(ctx).Raw(
		"SELECT count(*) FROM command_event_outbox WHERE command_id = ?", commandID,
	).Scan(&count).Error)
	require.EqualValues(t, 1, count)
}
