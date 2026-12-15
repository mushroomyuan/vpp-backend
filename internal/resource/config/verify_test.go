package config

import (
	"testing"

	resEvent "github.com/mushroomyuan/vpp-backend/platform/event/resource"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/resource/options"
	"github.com/spf13/viper"
)

func TestLoadAuthConfig(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../../config/resource.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read config: %v", err)
	}
	opts := options.NewOptions()
	if err := v.Unmarshal(opts); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg := CreateFromOptions(opts)

	if cfg.Authn.Mode != "enforce" {
		t.Fatalf("mode=%q", cfg.Authn.Mode)
	}
	if !cfg.Authn.IDPEnabled {
		t.Fatal("IDPEnabled should be true")
	}
	if cfg.Authn.UserAudience != "vpp-resource-dev-client" {
		t.Fatalf("audience=%q", cfg.Authn.UserAudience)
	}
	if cfg.Authn.Issuer != "http://host.docker.internal:8000" {
		t.Fatalf("issuer=%q", cfg.Authn.Issuer)
	}
	if len(cfg.Authn.Rules) != 3 {
		t.Fatalf("rules=%d", len(cfg.Authn.Rules))
	}
	rule := cfg.Authn.Rules["/resourcepb.ResourceService/ListPoints"]
	if len(rule.Callers) != 1 || rule.Callers[0] != "vpp-gateway-svc" {
		t.Fatalf("ListPoints rule=%+v", rule)
	}
	if len(cfg.Authn.ServiceAudiences) != 2 ||
		cfg.Authn.ServiceAudiences[0] != "vpp-decision-svc" ||
		cfg.Authn.ServiceAudiences[1] != "vpp-gateway-svc" {
		t.Fatalf("service audiences=%v", cfg.Authn.ServiceAudiences)
	}
	if !cfg.Authz.Enabled {
		t.Fatal("Authz should be enabled when auth.mode=enforce")
	}
}

// TestLoadKafkaConfig guards the two knobs that used to be hard-coded in the
// producer adapter: the topic comes from the shared contract, and the local
// YAML opts into broker-side topic creation while pinning the message limit to
// one batch minus framing headroom.
func TestLoadKafkaConfig(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../../config/resource.yaml")
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read config: %v", err)
	}
	opts := options.NewOptions()
	if err := v.Unmarshal(opts); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg := CreateFromOptions(opts)

	if cfg.Kafka.Topic != resEvent.TopicResourceEvents {
		t.Fatalf("kafka.topic = %q, want %q", cfg.Kafka.Topic, resEvent.TopicResourceEvents)
	}
	if !cfg.Kafka.AllowAutoTopicCreation {
		t.Fatal("config/resource.yaml must opt into allow-auto-topic-creation for local development")
	}
	if cfg.Kafka.MaxMessageBytes != platkafka.DefaultMaxMessageBytes {
		t.Fatalf("kafka.max-message-bytes = %d, want %d (one batch minus framing headroom)",
			cfg.Kafka.MaxMessageBytes, platkafka.DefaultMaxMessageBytes)
	}
}
