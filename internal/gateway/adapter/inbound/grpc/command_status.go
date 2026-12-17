package grpc

import (
	"context"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	"github.com/mushroomyuan/vpp-backend/gateway/application/query"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GetCommandStatus returns the persisted state of a command accepted by
// ExecuteCommand. Intermediate states are read-only here; terminal states can
// also be published as command.completed events.
func (s *Server) GetCommandStatus(
	ctx context.Context,
	req *gatewaypb.GetCommandStatusRequest,
) (*gatewaypb.GetCommandStatusResponse, error) {
	res, err := s.getCommandStatus.Handle(ctx, query.GetCommandStatus{
		TenantID:  req.GetTenantID(),
		CommandID: req.GetCommandID(),
	})
	if err != nil {
		return nil, toGRPCError(err)
	}
	return commandExecutionToProto(res.Execution), nil
}

func commandExecutionToProto(execution *model.CommandExecution) *gatewaypb.GetCommandStatusResponse {
	resp := &gatewaypb.GetCommandStatusResponse{
		Status:         commandExecutionStatusToProto(execution.Status),
		ExternalSystem: execution.ExternalSystem,
		ExternalID:     execution.ExternalID,
		ErrorCode:      execution.ErrorCode,
		ErrorMessage:   execution.ErrorMessage,
		Version:        execution.Version,
	}
	if !execution.AcceptedAt.IsZero() {
		resp.AcceptedAt = timestamppb.New(execution.AcceptedAt)
	}
	if execution.AckAt != nil {
		resp.AckAt = timestamppb.New(*execution.AckAt)
	}
	if execution.FinishedAt != nil {
		resp.FinishedAt = timestamppb.New(*execution.FinishedAt)
	}
	return resp
}

func commandExecutionStatusToProto(status model.CommandExecutionStatus) gatewaypb.CommandExecutionStatus {
	switch status {
	case model.CommandExecutionAccepted:
		return gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_ACCEPTED
	case model.CommandExecutionExecuting:
		return gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_EXECUTING
	case model.CommandExecutionSucceeded:
		return gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_SUCCEEDED
	case model.CommandExecutionFailed:
		return gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_FAILED
	default:
		return gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_UNSPECIFIED
	}
}
