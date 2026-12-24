package port

import (
	"context"
	"errors"
	"fmt"
)

// EMSClient sends control commands to an external system (EMS, IoT platform,
// vpp-simulator, or a single-device CU endpoint).
//
// Implementations:
//   - ems_log: log-only stub for paths without a real outbound target
//   - simulator: HTTP client to vpp-simulator (ExternalSystem = "simulator")
//   - future ems_xxx / iot_xxx adapters for production systems
//
// Gateway routes by DeviceMapping.ExternalSystem (see adapter/outbound/simulator.Router).
type EMSClient interface {
	// SendCommand delivers a control command to the external device identified by
	// (externalSystem, externalID). commandID is the idempotency key and correlates
	// the request with the gateway's persisted execution plan. command is the
	// device external address and value is the raw setpoint, both already
	// converted from the canonical metric.
	SendCommand(ctx context.Context, commandID, externalSystem, externalID, command string, value float64) error

	// IdempotentSubmit reports whether this adapter guarantees that repeating
	// SendCommand with the same commandID cannot apply the external effect twice
	// and returns the same outcome. Only such adapters may enter gateway's
	// automatic retry/recovery path.
	IdempotentSubmit(externalSystem string) bool
}

// EMSRejectedError is a definitive refusal from an external adapter. It means
// the adapter guarantees the command was not applied and must not be retried.
// Every other SendCommand error is treated as an unknown outcome and retried.
type EMSRejectedError struct {
	Code    string
	Message string
}

func (e *EMSRejectedError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("ems rejected command (%s)", e.Code)
	}
	return fmt.Sprintf("ems rejected command (%s): %s", e.Code, e.Message)
}

func IsEMSRejected(err error) bool {
	var target *EMSRejectedError
	return errors.As(err, &target)
}
