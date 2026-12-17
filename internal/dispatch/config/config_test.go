package config

import (
	"os"
	"testing"

	"github.com/spf13/viper"

	"github.com/mushroomyuan/vpp-backend/dispatch/options"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
)

// TestRepoYAML_OutboundServiceCredentials guards the auth.service block:
// dispatch→gateway ExecuteCommand has to carry a service token, so token-url
// and client-id must survive the YAML → options → config path.
func TestRepoYAML_OutboundServiceCredentials(t *testing.T) {
	path := repoYAML(t)
	v := viper.New()
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	opts := options.NewOptions()
	if err := v.Unmarshal(opts); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg := CreateFromOptions(opts)

	if !cfg.Authn.ServiceEnabled {
		t.Fatal("repo YAML must enable the outbound service token source")
	}
	if cfg.Authn.ClientID != "vpp-dispatch-svc" {
		t.Fatalf("client-id=%q, want vpp-dispatch-svc", cfg.Authn.ClientID)
	}
	if len(cfg.Authn.ServiceAudiences) != 1 || cfg.Authn.ServiceAudiences[0] != "vpp-decision-svc" {
		t.Fatalf("service audiences=%v", cfg.Authn.ServiceAudiences)
	}
	if cfg.Kafka.RetryBackoff != opts.Kafka.RetryBackoff || cfg.Kafka.RetryBackoff != platkafka.DefaultRetryBackoff {
		t.Fatalf("kafka retry-backoff %v", cfg.Kafka.RetryBackoff)
	}
}

func repoYAML(t *testing.T) string {
	t.Helper()
	for _, p := range []string{
		"../../../config/dispatch.yaml",
		"../../config/dispatch.yaml",
		"config/dispatch.yaml",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Fatal("could not find config/dispatch.yaml relative to the test cwd")
	return ""
}
