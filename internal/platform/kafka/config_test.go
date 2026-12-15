package kafka

import (
	"testing"
	"time"
)

func TestConfigDefaults(t *testing.T) {
	t.Parallel()

	var cfg Config
	if cfg.Enabled() {
		t.Fatal("a config without brokers must report Enabled()=false")
	}
	if got := cfg.EffectiveBatchBytes(); got != DefaultBatchBytes {
		t.Fatalf("EffectiveBatchBytes() = %d, want %d", got, DefaultBatchBytes)
	}
	if got := cfg.EffectiveMaxMessageBytes(); got != DefaultMaxMessageBytes {
		t.Fatalf("EffectiveMaxMessageBytes() = %d, want %d", got, DefaultMaxMessageBytes)
	}
	if got := cfg.LogPrefixOrDefault(); got != DefaultLogPrefix {
		t.Fatalf("LogPrefixOrDefault() = %q, want %q", got, DefaultLogPrefix)
	}
	if got := cfg.batchTimeout(); got != DefaultBatchTimeout {
		t.Fatalf("batchTimeout() = %v, want %v", got, DefaultBatchTimeout)
	}
	if got := cfg.maxAttempts(); got != DefaultMaxAttempts {
		t.Fatalf("maxAttempts() = %d, want %d", got, DefaultMaxAttempts)
	}
	if got := cfg.writeTimeout(); got != DefaultWriteTimeout {
		t.Fatalf("writeTimeout() = %v, want %v", got, DefaultWriteTimeout)
	}
	if got := cfg.readTimeout(); got != DefaultReadTimeout {
		t.Fatalf("readTimeout() = %v, want %v", got, DefaultReadTimeout)
	}
}

func TestConfigOverrides(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Brokers:      []string{"127.0.0.1:9092"},
		BatchBytes:   2 << 20,
		MaxAttempts:  7,
		BatchTimeout: 10 * time.Millisecond,
		WriteTimeout: time.Second,
		ReadTimeout:  2 * time.Second,
		LogPrefix:    "kafka-test",
	}
	if !cfg.Enabled() {
		t.Fatal("brokers set: Enabled() must be true")
	}
	if got := cfg.EffectiveMaxMessageBytes(); got != (2<<20)-framingHeadroom {
		t.Fatalf("EffectiveMaxMessageBytes() = %d, want %d", got, (2<<20)-framingHeadroom)
	}
	if got := cfg.maxAttempts(); got != 7 {
		t.Fatalf("maxAttempts() = %d, want 7", got)
	}
	if got := cfg.batchTimeout(); got != 10*time.Millisecond {
		t.Fatalf("batchTimeout() = %v", got)
	}
	if got := cfg.writeTimeout(); got != time.Second {
		t.Fatalf("writeTimeout() = %v", got)
	}
	if got := cfg.readTimeout(); got != 2*time.Second {
		t.Fatalf("readTimeout() = %v", got)
	}
	if got := cfg.LogPrefixOrDefault(); got != "kafka-test" {
		t.Fatalf("LogPrefixOrDefault() = %q", got)
	}
}

func TestConfigExplicitMaxMessageBytesWins(t *testing.T) {
	t.Parallel()

	cfg := Config{MaxMessageBytes: 5 << 20}
	if got := cfg.EffectiveMaxMessageBytes(); got != 5<<20 {
		t.Fatalf("EffectiveMaxMessageBytes() = %d, want %d", got, 5<<20)
	}
}
