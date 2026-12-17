package query

import (
	"context"
	"fmt"
	"strings"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/port"
	"github.com/mushroomyuan/vpp-backend/platform/decorator"
)

// GetCommandStatus reads the persisted gateway state of an accepted command.
type GetCommandStatus struct {
	TenantID  string
	CommandID string
}

type GetCommandStatusResult struct {
	Execution *model.CommandExecution
}

type GetCommandStatusHandler = decorator.QueryHandler[GetCommandStatus, *GetCommandStatusResult]

type getCommandStatusHandler struct {
	repo    port.CommandExecutionRepository
	metrics decorator.MetricsClient
}

func NewGetCommandStatusHandler(
	repo port.CommandExecutionRepository,
	metricsClient decorator.MetricsClient,
) GetCommandStatusHandler {
	if repo == nil {
		panic("NewGetCommandStatusHandler: repo is required")
	}
	return decorator.ApplyQueryDecorators[GetCommandStatus, *GetCommandStatusResult](
		getCommandStatusHandler{repo: repo, metrics: metricsClient},
		metricsClient,
	)
}

func (h getCommandStatusHandler) Handle(ctx context.Context, q GetCommandStatus) (*GetCommandStatusResult, error) {
	if strings.TrimSpace(q.TenantID) == "" {
		return nil, fmt.Errorf("tenant_id is required")
	}
	if strings.TrimSpace(q.CommandID) == "" {
		return nil, fmt.Errorf("command_id is required")
	}
	execution, err := h.repo.Get(ctx, q.TenantID, q.CommandID)
	if err != nil {
		return nil, fmt.Errorf("get command status: %w", err)
	}
	return &GetCommandStatusResult{Execution: execution}, nil
}
