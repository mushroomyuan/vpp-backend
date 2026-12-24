package gatewaygrpc

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/sony/gobreaker/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"google.golang.org/protobuf/types/known/timestamppb"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	appport "github.com/mushroomyuan/vpp-backend/dispatch/application/port"
	"github.com/mushroomyuan/vpp-backend/dispatch/domain/model"
	"github.com/mushroomyuan/vpp-backend/platform/authn/token"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	"github.com/mushroomyuan/vpp-backend/platform/resilience"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

// Config holds the connection parameters for the upstream gateway gRPC service.
type Config struct {
	Addr string // e.g. "127.0.0.1:5005"

	// DialOptions carries additional grpc.DialOption values appended after the
	// platform defaults (insecure creds, otel stats handler). Production callers
	// leave this nil; tests use it to inject grpc.WithContextDialer for bufconn.
	DialOptions []grpc.DialOption

	// Timeout bounds outbound gateway calls that don't already carry a
	// context deadline. 0 disables (no timeout added).
	Timeout time.Duration
	// TokenProvider injects a service bearer token on outbound calls.
	// nil leaves calls anonymous (local debugging only).
	TokenProvider token.Provider
	// Breaker short-circuits gateway calls once too many failures accumulate.
	// nil disables (no circuit breaking). See platform/resilience.NewBreaker.
	Breaker *gobreaker.CircuitBreaker[any]
}

// Client implements application/port.GatewayPort by calling GatewayService.
type Client struct {
	client gatewaypb.GatewayServiceClient
	conn   *grpc.ClientConn
}

var _ appport.GatewayPort = (*Client)(nil)

// NewClient dials the gateway gRPC service. Caller must Close() on shutdown.
// The connection is instrumented with otelgrpc so outbound ExecuteCommand
// creates a client span and propagates trace context.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Addr == "" {
		return nil, fmt.Errorf("gateway_grpc: addr is required")
	}
	var interceptors []grpc.UnaryClientInterceptor
	if cfg.TokenProvider != nil {
		interceptors = append(interceptors, grpcauth.ServiceTokenUnaryClientInterceptor(cfg.TokenProvider))
	}
	if cfg.Timeout > 0 {
		interceptors = append(interceptors, resilience.UnaryClientTimeoutInterceptor(cfg.Timeout))
	}
	if cfg.Breaker != nil {
		interceptors = append(interceptors, resilience.UnaryClientBreakerInterceptor(cfg.Breaker))
	}
	dialOpts := cfg.DialOptions
	if len(interceptors) > 0 {
		dialOpts = append([]grpc.DialOption{grpc.WithChainUnaryInterceptor(interceptors...)}, dialOpts...)
	}
	conn, err := platformserver.DialGRPC(cfg.Addr, dialOpts...)
	if err != nil {
		return nil, fmt.Errorf("gateway_grpc: %w", err)
	}
	logrus.Infof("gateway_grpc: connected to %s (otel client enabled)", cfg.Addr)
	return &Client{
		client: gatewaypb.NewGatewayServiceClient(conn),
		conn:   conn,
	}, nil
}

// Close releases the underlying gRPC connection.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// ExecuteCommand forwards the ControlCommand to Gateway.
//
// Mapping:
//   - RPC success → GatewayAccepted (the final outcome arrives via Kafka and can
//     be queried with GetCommandStatus)
//   - gRPC business errors (NotFound, FailedPrecondition, InvalidArgument,
//     AlreadyExists) → GatewayRejected (definitive: gateway did not accept it)
//   - any other error (DeadlineExceeded, Canceled, Unavailable, Internal,
//     Unknown, Unauthenticated, PermissionDenied, ...) → returned as error.
//     The application treats that as an UNKNOWN outcome, never as a task
//     failure: it leaves the command Dispatching and reconciles via
//     GetCommandStatus.
func (c *Client) ExecuteCommand(
	ctx context.Context,
	cmd *model.ControlCommand,
) (*appport.GatewayExecuteResult, error) {
	req, err := toProtoRequest(cmd)
	if err != nil {
		return &appport.GatewayExecuteResult{
			Status:  appport.GatewayRejected,
			Message: err.Error(),
		}, nil
	}

	_, err = c.client.ExecuteCommand(ctx, req)
	if err != nil {
		if st, ok := status.FromError(err); ok {
			switch st.Code() {
			case codes.NotFound, codes.FailedPrecondition, codes.InvalidArgument, codes.AlreadyExists:
				return &appport.GatewayExecuteResult{
					Status:  appport.GatewayRejected,
					Message: st.Message(),
				}, nil
			}
		}
		return nil, fmt.Errorf("gateway ExecuteCommand: %w", err)
	}

	return &appport.GatewayExecuteResult{
		Status: appport.GatewayAccepted,
	}, nil
}

// GetCommandStatus reads the gateway-owned execution record for a command.
//
// A gRPC NotFound is the definitive "gateway has no record for this
// (tenant, command)" answer and is returned as GatewayCommandNotFound with a
// nil error. Every other failure is an error: the reconciler must NOT treat a
// failed query as proof that gateway never accepted the command.
func (c *Client) GetCommandStatus(
	ctx context.Context,
	tenantID, commandID string,
) (*appport.GatewayCommandStatus, error) {
	resp, err := c.client.GetCommandStatus(ctx, &gatewaypb.GetCommandStatusRequest{
		CommandID: commandID,
		TenantID:  tenantID,
	})
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			return &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}, nil
		}
		return nil, fmt.Errorf("gateway GetCommandStatus: %w", err)
	}

	state, ok := gatewayCommandStateToPort(resp.GetStatus())
	if !ok {
		return nil, fmt.Errorf("gateway GetCommandStatus: unsupported status %v", resp.GetStatus())
	}
	return commandStatusFromProto(resp, state), nil
}

// AbandonUnacceptedCommand asks gateway to atomically insert a "never
// accepted" tombstone when no execution exists, or return the existing state.
func (c *Client) AbandonUnacceptedCommand(
	ctx context.Context,
	tenantID, commandID string,
) (*appport.GatewayCommandStatus, error) {
	resp, err := c.client.AbandonUnacceptedCommand(ctx, &gatewaypb.GetCommandStatusRequest{
		CommandID: commandID,
		TenantID:  tenantID,
	})
	if err != nil {
		if st, ok := status.FromError(err); ok && st.Code() == codes.NotFound {
			return &appport.GatewayCommandStatus{State: appport.GatewayCommandNotFound}, nil
		}
		return nil, fmt.Errorf("gateway AbandonUnacceptedCommand: %w", err)
	}
	state, ok := gatewayCommandStateToPort(resp.GetStatus())
	if !ok {
		return nil, fmt.Errorf("gateway AbandonUnacceptedCommand: unsupported status %v", resp.GetStatus())
	}
	return commandStatusFromProto(resp, state), nil
}

func commandStatusFromProto(resp *gatewaypb.GetCommandStatusResponse, state appport.GatewayCommandState) *appport.GatewayCommandStatus {
	return &appport.GatewayCommandStatus{
		State:        state,
		ErrorCode:    resp.GetErrorCode(),
		ErrorMessage: resp.GetErrorMessage(),
		AcceptedAt:   protoTimestampToTime(resp.GetAcceptedAt()),
		AckAt:        protoTimestampToTime(resp.GetAckAt()),
		FinishedAt:   protoTimestampToTime(resp.GetFinishedAt()),
		Version:      resp.GetVersion(),
	}
}

func gatewayCommandStateToPort(status gatewaypb.CommandExecutionStatus) (appport.GatewayCommandState, bool) {
	switch status {
	case gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_ACCEPTED:
		return appport.GatewayCommandAccepted, true
	case gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_EXECUTING:
		return appport.GatewayCommandExecuting, true
	case gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_SUCCEEDED:
		return appport.GatewayCommandSucceeded, true
	case gatewaypb.CommandExecutionStatus_COMMAND_EXECUTION_STATUS_FAILED:
		return appport.GatewayCommandFailed, true
	default:
		return 0, false
	}
}

func protoTimestampToTime(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil {
		return nil
	}
	t := ts.AsTime()
	return &t
}

func toProtoRequest(cmd *model.ControlCommand) (*gatewaypb.ExecuteCommandRequest, error) {
	req := &gatewaypb.ExecuteCommandRequest{
		CommandID: cmd.ID,
		TenantID:  cmd.TenantID,
		CUCode:    cmd.CUCode,
		PointKey:  cmd.PointKey,
	}
	switch {
	case cmd.Value.BoolValue != nil:
		req.Value = &gatewaypb.ExecuteCommandRequest_BoolValue{BoolValue: *cmd.Value.BoolValue}
	case cmd.Value.IntValue != nil:
		req.Value = &gatewaypb.ExecuteCommandRequest_IntValue{IntValue: *cmd.Value.IntValue}
	case cmd.Value.FloatValue != nil:
		req.Value = &gatewaypb.ExecuteCommandRequest_FloatValue{FloatValue: *cmd.Value.FloatValue}
	case cmd.Value.StringValue != nil:
		req.Value = &gatewaypb.ExecuteCommandRequest_StringValue{StringValue: *cmd.Value.StringValue}
	default:
		return nil, fmt.Errorf("command value is unset")
	}
	return req, nil
}
