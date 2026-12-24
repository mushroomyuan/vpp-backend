package options

import (
	"strings"
	"testing"
	"time"

	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

func TestValidateMappingReconcile(t *testing.T) {
	cases := []struct {
		name      string
		configure func(*Options)
		wantErr   string
	}{
		{
			name:      "defaults are valid",
			configure: func(*Options) {},
		},
		{
			name:      "zero interval rejected",
			configure: func(o *Options) { o.MappingReconcile.Interval = 0 },
			wantErr:   "mapping-reconcile.interval",
		},
		{
			name:      "zero batch rejected",
			configure: func(o *Options) { o.MappingReconcile.BatchSize = 0 },
			wantErr:   "mapping-reconcile.batch-size",
		},
		{
			name:      "explicit values accepted",
			configure: func(o *Options) { o.MappingReconcile.Interval = time.Minute; o.MappingReconcile.BatchSize = 1 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_ENV", "dev")
			opts := NewOptions()
			tc.configure(opts)

			joined := ""
			for _, err := range opts.Validate() {
				joined += err.Error() + "\n"
			}
			if tc.wantErr == "" {
				if strings.Contains(joined, "mapping-reconcile") {
					t.Fatalf("unexpected error: %s", joined)
				}
				return
			}
			if !strings.Contains(joined, tc.wantErr) {
				t.Fatalf("expected %q, got %s", tc.wantErr, joined)
			}
		})
	}
}

func TestValidateCommandOutbox(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	opts := NewOptions()
	if opts.Gateway.OutboxPollInterval != time.Second || opts.Gateway.OutboxBatchSize != 100 {
		t.Fatalf("outbox defaults=%v/%d", opts.Gateway.OutboxPollInterval, opts.Gateway.OutboxBatchSize)
	}
	for _, tc := range []struct {
		name    string
		change  func(*Options)
		wantErr string
	}{
		{name: "poll interval", change: func(o *Options) { o.Gateway.OutboxPollInterval = 0 }, wantErr: "gateway.outbox-poll-interval"},
		{name: "batch size", change: func(o *Options) { o.Gateway.OutboxBatchSize = 0 }, wantErr: "gateway.outbox-batch-size"},
		{name: "message size", change: func(o *Options) { o.Kafka.MaxMessageBytes = -1 }, wantErr: "kafka.max-message-bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := NewOptions()
			tc.change(opts)
			joined := ""
			for _, err := range opts.Validate() {
				joined += err.Error() + "\n"
			}
			if !strings.Contains(joined, tc.wantErr) {
				t.Fatalf("errors=%s, want %s", joined, tc.wantErr)
			}
		})
	}
}

func TestValidateKafkaRetryBackoff(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	opts := NewOptions()
	if opts.Kafka.RetryBackoff != platkafka.DefaultRetryBackoff {
		t.Fatalf("default retry-backoff = %v, want %v", opts.Kafka.RetryBackoff, platkafka.DefaultRetryBackoff)
	}
	joined := ""
	for _, err := range opts.Validate() {
		joined += err.Error() + "\n"
	}
	if strings.Contains(joined, "kafka.retry-backoff") {
		t.Fatalf("default should be valid: %s", joined)
	}
	opts.Kafka.RetryBackoff = 0
	joined = ""
	for _, err := range opts.Validate() {
		joined += err.Error() + "\n"
	}
	if !strings.Contains(joined, "kafka.retry-backoff") {
		t.Fatalf("zero retry-backoff should be rejected: %s", joined)
	}
}
