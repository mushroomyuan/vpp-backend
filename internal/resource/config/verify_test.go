package config

import (
	"testing"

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
	if len(cfg.Authn.Rules) != 2 {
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
