package config

import (
	"testing"
	"time"

	"github.com/mushroomyuan/vpp-backend/gateway/options"
	"github.com/spf13/viper"
)

func TestLoadAuthConfig(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../../config/gateway.yaml")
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
	if !cfg.Authn.ServiceEnabled {
		t.Fatal("ServiceEnabled should be true (gateway is an outbound caller)")
	}
	if cfg.Authn.ClientID != "vpp-gateway-svc" {
		t.Fatalf("client-id=%q", cfg.Authn.ClientID)
	}
	if len(cfg.Authn.ServiceAudiences) != 1 || cfg.Authn.ServiceAudiences[0] != "vpp-dispatch-svc" {
		t.Fatalf("service audiences=%v", cfg.Authn.ServiceAudiences)
	}
	if len(cfg.Authn.Rules) != 3 {
		t.Fatalf("rules=%d", len(cfg.Authn.Rules))
	}
	for _, method := range []string{
		"/gatewaypb.GatewayService/ExecuteCommand",
		"/gatewaypb.GatewayService/GetCommandStatus",
		"/gatewaypb.GatewayService/AbandonUnacceptedCommand",
	} {
		rule := cfg.Authn.Rules[method]
		if len(rule.Callers) != 1 || rule.Callers[0] != "vpp-dispatch-svc" {
			t.Fatalf("%s rule=%+v", method, rule)
		}
	}
	if !cfg.Authn.ExternalEnabled {
		t.Fatal("ExternalEnabled should be true (gateway verifies EMS ingest API keys)")
	}
	if cfg.Authn.ExternalKeys["vpp-dev-simulator-key"] != "vpp-simulator" {
		t.Fatalf("external keys=%v", cfg.Authn.ExternalKeys)
	}
	if !cfg.Authz.Enabled {
		t.Fatal("Authz should be enabled when auth.mode=enforce")
	}
	if cfg.CommandOutbox.PollInterval != time.Second || cfg.CommandOutbox.BatchSize != 100 {
		t.Fatalf("command outbox=%+v", cfg.CommandOutbox)
	}
	if cfg.Kafka.MaxMessageBytes != 0 {
		t.Fatalf("max message bytes=%d", cfg.Kafka.MaxMessageBytes)
	}
}
