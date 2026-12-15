package options

import (
	"strings"
	"testing"

	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
)

func TestValidateRejectsEmptyBrokersOutsideLocalEnvironments(t *testing.T) {
	// An unset APP_ENV is rejected as well: production deployments that forget
	// the variable must not silently accumulate an undeliverable outbox.
	for _, env := range []string{"prod", ""} {
		t.Run("env="+env, func(t *testing.T) {
			t.Setenv("APP_ENV", env)

			opts := NewOptions()
			opts.Kafka.Brokers = nil

			errs := opts.Validate()
			joined := make([]string, 0, len(errs))
			for _, err := range errs {
				joined = append(joined, err.Error())
			}
			if !strings.Contains(strings.Join(joined, "\n"), "kafka.brokers") {
				t.Fatalf("expected a kafka.brokers error, got %v", joined)
			}
		})
	}
}

func TestValidateAllowsEmptyBrokersInLocalEnvironments(t *testing.T) {
	for _, env := range []string{"dev", "local", "test", "ci"} {
		t.Run("env="+env, func(t *testing.T) {
			t.Setenv("APP_ENV", env)

			opts := NewOptions()
			opts.Kafka.Brokers = nil

			for _, err := range opts.Validate() {
				if strings.Contains(err.Error(), "kafka.brokers") {
					t.Fatalf("APP_ENV=%q must allow an empty broker list, got %v", env, err)
				}
			}
		})
	}
}

func TestValidateRejectsNegativeMaxMessageBytes(t *testing.T) {
	t.Setenv("APP_ENV", "local")

	opts := NewOptions()
	opts.Kafka.MaxMessageBytes = -1

	for _, err := range opts.Validate() {
		if strings.Contains(err.Error(), "kafka.max-message-bytes") {
			return
		}
	}
	t.Fatal("expected a kafka.max-message-bytes error")
}

func TestNewOptionsUsesContractTopicAndSafeKafkaDefaults(t *testing.T) {
	opts := NewOptions()

	if opts.Kafka.Topic != resEvent.TopicResourceEvents {
		t.Fatalf("kafka topic = %q, want the shared contract topic %q", opts.Kafka.Topic, resEvent.TopicResourceEvents)
	}
	if opts.Kafka.AllowAutoTopicCreation {
		t.Fatal("allow-auto-topic-creation must default to false; only config YAML may opt in")
	}
	if opts.Kafka.MaxMessageBytes != 0 {
		t.Fatalf("max-message-bytes default = %d, want 0 (= shared batch default)", opts.Kafka.MaxMessageBytes)
	}
}
