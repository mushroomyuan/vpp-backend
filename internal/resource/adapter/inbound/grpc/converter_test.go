package grpc

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mushroomyuan/vpp-backend/resource/domain"
)

func TestToGRPCErrorMapsDomainErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		// The mapping reconciler in gateway relies on this: a soft-deleted CU must
		// surface as NotFound, otherwise drift looks like a transient failure.
		{"node not found", domain.ErrNodeNotFound, codes.NotFound},
		{"resource not found", domain.ErrResourceNotFound, codes.NotFound},
		{"cu not found", domain.ErrCUNotFound, codes.NotFound},
		{"version conflict", domain.ErrVersionConflict, codes.Aborted},
		{"invalid argument", errors.New("tenant_id is required"), codes.InvalidArgument},
		{"unknown", errors.New("boom"), codes.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := status.Code(toGRPCError(tc.err)); got != tc.want {
				t.Fatalf("toGRPCError(%v) code = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	if toGRPCError(nil) != nil {
		t.Fatal("nil error must map to nil")
	}
}
