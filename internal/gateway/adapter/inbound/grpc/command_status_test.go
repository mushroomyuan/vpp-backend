package grpc

import (
	"testing"
	"time"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

func TestCommandExecutionToProto(t *testing.T) {
	accepted := time.Unix(1000, 0).UTC()
	ack := time.Unix(1001, 0).UTC()
	finished := time.Unix(1001, 0).UTC()
	e := &model.CommandExecution{
		CommandID:      "cmd-1",
		TenantID:       "tenant",
		ExternalSystem: "ems",
		ExternalID:     "dev-1",
		Status:         model.CommandExecutionFailed,
		ErrorCode:      "ems_send_failed",
		ErrorMessage:   "connection refused",
		AcceptedAt:     accepted,
		AckAt:          &ack,
		FinishedAt:     &finished,
		Version:        3,
	}

	resp := commandExecutionToProto(e)
	if resp.Status != gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_FAILED {
		t.Fatalf("status=%v", resp.Status)
	}
	if resp.ExternalSystem != "ems" || resp.ExternalID != "dev-1" {
		t.Fatalf("external fields=%+v", resp)
	}
	if resp.ErrorCode != "ems_send_failed" || resp.ErrorMessage != "connection refused" {
		t.Fatalf("error fields=%+v", resp)
	}
	if resp.AcceptedAt == nil || !resp.AcceptedAt.AsTime().Equal(accepted) {
		t.Fatalf("accepted_at=%v", resp.AcceptedAt)
	}
	if resp.AckAt == nil || !resp.AckAt.AsTime().Equal(ack) {
		t.Fatalf("ack_at=%v", resp.AckAt)
	}
	if resp.FinishedAt == nil || !resp.FinishedAt.AsTime().Equal(finished) {
		t.Fatalf("finished_at=%v", resp.FinishedAt)
	}
	if resp.Version != 3 {
		t.Fatalf("version=%d", resp.Version)
	}
}

func TestCommandExecutionToProtoIntermediate(t *testing.T) {
	e := &model.CommandExecution{
		CommandID: "cmd-2", Status: model.CommandExecutionExecuting,
		AcceptedAt: time.Unix(1000, 0).UTC(),
	}
	resp := commandExecutionToProto(e)
	if resp.Status != gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_EXECUTING {
		t.Fatalf("status=%v", resp.Status)
	}
	if resp.AckAt != nil || resp.FinishedAt != nil {
		t.Fatalf("intermediate timestamps should be nil: %+v", resp)
	}
}

func TestCommandExecutionStatusToProto(t *testing.T) {
	cases := []struct {
		in   model.CommandExecutionStatus
		want gatewaypb.CommandExecutionStatus
	}{
		{model.CommandExecutionAccepted, gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_ACCEPTED},
		{model.CommandExecutionExecuting, gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_EXECUTING},
		{model.CommandExecutionSucceeded, gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_SUCCEEDED},
		{model.CommandExecutionFailed, gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_FAILED},
		{model.CommandExecutionStatus("unknown"), gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_UNSPECIFIED},
	}
	for _, tc := range cases {
		if got := commandExecutionStatusToProto(tc.in); got != tc.want {
			t.Fatalf("%q -> %v want %v", tc.in, got, tc.want)
		}
	}
}
