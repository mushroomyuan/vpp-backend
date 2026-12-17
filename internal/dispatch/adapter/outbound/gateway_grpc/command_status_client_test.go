package gatewaygrpc

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

type scriptedGatewayServer struct {
	gatewaypb.UnimplementedGatewayServiceServer
	executeErr    error
	statusResp    *gatewaypb.GetCommandStatusResponse
	statusErr     error
	lastStatusReq *gatewaypb.GetCommandStatusRequest
}

func (s *scriptedGatewayServer) ExecuteCommand(context.Context, *gatewaypb.ExecuteCommandRequest) (*gatewaypb.ExecuteCommandResponse, error) {
	if s.executeErr != nil {
		return nil, s.executeErr
	}
	return &gatewaypb.ExecuteCommandResponse{}, nil
}

func (s *scriptedGatewayServer) GetCommandStatus(
	_ context.Context,
	req *gatewaypb.GetCommandStatusRequest,
) (*gatewaypb.GetCommandStatusResponse, error) {
	s.lastStatusReq = req
	if s.statusErr != nil {
		return nil, s.statusErr
	}
	return s.statusResp, nil
}

func newScriptedGatewayClient(t *testing.T, srv *scriptedGatewayServer) *Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	grpcSrv := platformserver.NewGRPCServer()
	gatewaypb.RegisterGatewayServiceServer(grpcSrv, srv)
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(grpcSrv.Stop)

	dialer := func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}
	client, err := NewClient(Config{
		Addr:        "passthrough:///bufgateway-scripted",
		DialOptions: []grpc.DialOption{grpc.WithContextDialer(dialer)},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestClient_GetCommandStatus_MapsStatesAndFields(t *testing.T) {
	t.Parallel()
	acceptedAt := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	ackAt := acceptedAt.Add(time.Second)
	finishedAt := ackAt.Add(time.Second)

	cases := []struct {
		name string
		pb   gatewaypb.CommandExecutionStatus
		want appport.GatewayCommandState
	}{
		{"accepted", gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_ACCEPTED, appport.GatewayCommandAccepted},
		{"executing", gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_EXECUTING, appport.GatewayCommandExecuting},
		{"succeeded", gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_SUCCEEDED, appport.GatewayCommandSucceeded},
		{"failed", gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_FAILED, appport.GatewayCommandFailed},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := &scriptedGatewayServer{statusResp: &gatewaypb.GetCommandStatusResponse{
				Status:       tc.pb,
				ErrorCode:    "ems_send_failed",
				ErrorMessage: "send failed",
				AcceptedAt:   timestamppb.New(acceptedAt),
				AckAt:        timestamppb.New(ackAt),
				FinishedAt:   timestamppb.New(finishedAt),
				Version:      7,
			}}
			client := newScriptedGatewayClient(t, srv)
			got, err := client.GetCommandStatus(context.Background(), "ten", "cmd-1")
			if err != nil {
				t.Fatalf("GetCommandStatus: %v", err)
			}
			if got.State != tc.want {
				t.Fatalf("state=%v want %v", got.State, tc.want)
			}
			if got.ErrorCode != "ems_send_failed" || got.ErrorMessage != "send failed" || got.Version != 7 {
				t.Fatalf("fields lost: %+v", got)
			}
			if got.AcceptedAt == nil || !got.AcceptedAt.Equal(acceptedAt) ||
				got.AckAt == nil || !got.AckAt.Equal(ackAt) ||
				got.FinishedAt == nil || !got.FinishedAt.Equal(finishedAt) {
				t.Fatalf("timestamps lost: %+v", got)
			}
			if srv.lastStatusReq == nil || srv.lastStatusReq.GetTenantID() != "ten" || srv.lastStatusReq.GetCommandID() != "cmd-1" {
				t.Fatalf("request = %+v", srv.lastStatusReq)
			}
		})
	}
}

func TestClient_GetCommandStatus_NotFoundIsDistinctFromQueryFailure(t *testing.T) {
	t.Parallel()

	t.Run("grpc NotFound", func(t *testing.T) {
		t.Parallel()
		srv := &scriptedGatewayServer{statusErr: status.Error(codes.NotFound, "not found")}
		client := newScriptedGatewayClient(t, srv)
		got, err := client.GetCommandStatus(context.Background(), "ten", "cmd-1")
		if err != nil {
			t.Fatalf("NotFound must map to state, not error: %v", err)
		}
		if got == nil || got.State != appport.GatewayCommandNotFound {
			t.Fatalf("got=%+v", got)
		}
	})

	for name, code := range map[string]codes.Code{
		"unavailable":     codes.Unavailable,
		"deadline":        codes.DeadlineExceeded,
		"unauthenticated": codes.Unauthenticated,
		"internal":        codes.Internal,
	} {
		code := code
		name := name
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := &scriptedGatewayServer{statusErr: status.Error(code, "failure")}
			client := newScriptedGatewayClient(t, srv)
			got, err := client.GetCommandStatus(context.Background(), "ten", "cmd-1")
			if err == nil {
				t.Fatalf("expected query failure error for %v", code)
			}
			if got != nil && got.State == appport.GatewayCommandNotFound {
				t.Fatalf("%v must not be treated as NotFound", code)
			}
		})
	}
}

func TestClient_GetCommandStatus_UnsupportedStatusIsError(t *testing.T) {
	t.Parallel()
	srv := &scriptedGatewayServer{statusResp: &gatewaypb.GetCommandStatusResponse{
		Status: gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_UNSPECIFIED,
	}}
	client := newScriptedGatewayClient(t, srv)
	if _, err := client.GetCommandStatus(context.Background(), "ten", "cmd-1"); err == nil {
		t.Fatal("unspecified status must not be accepted as a valid state")
	}
}

func TestClient_ExecuteCommand_ErrorClassification(t *testing.T) {
	t.Parallel()

	rejected := []codes.Code{codes.NotFound, codes.FailedPrecondition, codes.InvalidArgument, codes.AlreadyExists}
	for _, code := range rejected {
		code := code
		t.Run("rejected_"+code.String(), func(t *testing.T) {
			t.Parallel()
			client := newScriptedGatewayClient(t, &scriptedGatewayServer{executeErr: status.Error(code, "refused")})
			got, err := client.ExecuteCommand(context.Background(), testCommand())
			if err != nil {
				t.Fatalf("expected nil error for definitive rejection, got %v", err)
			}
			if got == nil || got.Status != appport.GatewayRejected || got.Message == "" {
				t.Fatalf("got=%+v", got)
			}
		})
	}

	unknown := []codes.Code{
		codes.DeadlineExceeded, codes.Unavailable, codes.Internal, codes.Unknown,
		codes.Canceled, codes.Unauthenticated, codes.PermissionDenied, codes.ResourceExhausted,
	}
	for _, code := range unknown {
		code := code
		t.Run("unknown_"+code.String(), func(t *testing.T) {
			t.Parallel()
			client := newScriptedGatewayClient(t, &scriptedGatewayServer{executeErr: status.Error(code, "uncertain")})
			got, err := client.ExecuteCommand(context.Background(), testCommand())
			if err == nil {
				t.Fatalf("expected an error (unknown outcome) for %v", code)
			}
			if got != nil {
				t.Fatalf("unknown outcome must not carry an acceptance result: %+v", got)
			}
		})
	}
}
