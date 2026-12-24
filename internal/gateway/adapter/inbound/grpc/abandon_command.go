package grpc

import (
	"context"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	"github.com/mushroomyuan/vpp-backend/gateway/application/command"
)

// AbandonUnacceptedCommand inserts a gateway tombstone when no execution
// record exists, or returns the existing record unchanged. Dispatch uses it
// before treating a command as definitely not accepted.
func (s *Server) AbandonUnacceptedCommand(
	ctx context.Context,
	req *gatewaypb.GetCommandStatusRequest,
) (*gatewaypb.GetCommandStatusResponse, error) {
	res, err := s.abandonCommand.Handle(ctx, command.AbandonUnacceptedCommand{
		TenantID:  req.GetTenantID(),
		CommandID: req.GetCommandID(),
	})
	if err != nil {
		return nil, toGRPCError(err)
	}
	return commandExecutionToProto(res.Execution), nil
}
