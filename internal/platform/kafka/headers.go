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

// HeadersToCarrier renders Kafka headers as a propagation carrier so a consumer
// can continue the producer's trace. It is the inverse of MapToHeaders.
func HeadersToCarrier(headers []segkafka.Header) plattelemetry.MapCarrier {
	if len(headers) == 0 {
		return nil
	}
	c := make(plattelemetry.MapCarrier, len(headers))
	for _, h := range headers {
		c[h.Key] = string(h.Value)
	}
	return c
}
