package command

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
)

// AbandonUnacceptedCommand atomically certifies that a command ID was never
// accepted. It is safe to race with an older ExecuteCommand handler: the
// command_id primary key lets exactly one of them win.
type AbandonUnacceptedCommand struct {
	TenantID  string
	CommandID string
}

type AbandonUnacceptedCommandResult struct {
	Execution *model.CommandExecution
}

type AbandonUnacceptedCommandHandler = decorator.CommandHandler[AbandonUnacceptedCommand, *AbandonUnacceptedCommandResult]

type abandonUnacceptedCommandHandler struct {
	repo    port.CommandExecutionRepository
	metrics decorator.MetricsClient
}

func NewAbandonUnacceptedCommandHandler(
	repo port.CommandExecutionRepository,
	metricsClient decorator.MetricsClient,
) AbandonUnacceptedCommandHandler {
	if repo == nil {
		panic("NewAbandonUnacceptedCommandHandler: repo is required")
	}
	return decorator.ApplyCommandDecorators[AbandonUnacceptedCommand, *AbandonUnacceptedCommandResult](
		abandonUnacceptedCommandHandler{repo: repo, metrics: metricsClient},
		metricsClient,
	)
}

func (h abandonUnacceptedCommandHandler) Handle(
	ctx context.Context,
	cmd AbandonUnacceptedCommand,
) (*AbandonUnacceptedCommandResult, error) {
	if strings.TrimSpace(cmd.TenantID) == "" {
		return nil, fmt.Errorf("tenant_id is required")
	}
	if strings.TrimSpace(cmd.CommandID) == "" {
		return nil, fmt.Errorf("command_id is required")
	}
	tombstone := model.NewAbandonedCommandExecution(cmd.CommandID, cmd.TenantID, time.Now())
	execution, err := h.repo.Abandon(ctx, tombstone)
	if err != nil {
		return nil, fmt.Errorf("abandon unaccepted command: %w", err)
	}
	return &AbandonUnacceptedCommandResult{Execution: execution}, nil
}
