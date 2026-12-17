package kafka

import (
	"testing"

	segkafka "github.com/segmentio/kafka-go"

	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

func TestMapToHeadersEmpty(t *testing.T) {
	t.Parallel()

	if got := MapToHeaders(plattelemetry.MapCarrier{}); got != nil {
		t.Fatalf("MapToHeaders(empty) = %v, want nil", got)
	}
}

func TestMapToHeaders(t *testing.T) {
	t.Parallel()

	carrier := plattelemetry.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":  "vendor=value",
	}
	headers := MapToHeaders(carrier)
	if len(headers) != len(carrier) {
		t.Fatalf("len(headers) = %d, want %d", len(headers), len(carrier))
	}
	got := map[string]string{}
	for _, h := range headers {
		got[h.Key] = string(h.Value)
	}
	for k, v := range carrier {
		if got[k] != v {
			t.Fatalf("header %q = %q, want %q", k, got[k], v)
		}
	}
}

func TestHeadersToCarrier(t *testing.T) {
	t.Parallel()

	if got := HeadersToCarrier(nil); got != nil {
		t.Fatalf("HeadersToCarrier(nil) = %v, want nil", got)
	}

	header := segkafka.Header{Key: "traceparent", Value: []byte("tp")}
	got := HeadersToCarrier([]segkafka.Header{header})
	if string(got["traceparent"]) != "tp" {
		t.Fatalf("carrier = %v", got)
	}
}
