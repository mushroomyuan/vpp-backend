package options

import (
	"strings"
	"testing"
	"time"

	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

func TestValidateKafkaRetryBackoff(t *testing.T) {
	t.Setenv("APP_ENV", "dev")

	opts := NewOptions()
	if opts.Kafka.RetryBackoff != platkafka.DefaultRetryBackoff {
		t.Fatalf("default retry-backoff = %v, want %v", opts.Kafka.RetryBackoff, platkafka.DefaultRetryBackoff)
	}
	if joined := joinedErrors(opts.Validate()); strings.Contains(joined, "kafka.retry-backoff") {
		t.Fatalf("default should be valid: %s", joined)
	}

	opts.Kafka.RetryBackoff = -time.Second
	if joined := joinedErrors(opts.Validate()); !strings.Contains(joined, "kafka.retry-backoff") {
		t.Fatalf("negative retry-backoff should be rejected: %s", joined)
	}
}

func joinedErrors(errs []error) string {
	var b strings.Builder
	for _, err := range errs {
		b.WriteString(err.Error())
		b.WriteByte('\n')
	}
	return b.String()
}
