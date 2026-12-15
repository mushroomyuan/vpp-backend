package kafka

import (
	segkafka "github.com/segmentio/kafka-go"

	plattelemetry "github.com/mushroomyuan/vpp-backend/platform/telemetry"
)

// MapToHeaders renders a propagation carrier as Kafka headers so a consumer can
// continue the trace. Producers call it with
// platform/telemetry.InjectToMap(spanCtx).
func MapToHeaders(c plattelemetry.MapCarrier) []segkafka.Header {
	if len(c) == 0 {
		return nil
	}
	out := make([]segkafka.Header, 0, len(c))
	for k, v := range c {
		out = append(out, segkafka.Header{Key: k, Value: []byte(v)})
	}
	return out
}
