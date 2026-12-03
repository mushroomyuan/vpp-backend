package config

import (
	"os"
	"testing"

	"github.com/spf13/viper"

	"github.com/mushroomyuan/vpp-backend/alarm/options"
)

// TestRepoYAML_ServiceSideAuth guards the auth.mode + auth.jwt wiring: in
// observe/enforce the service verifies the user JWT itself instead of trusting
// APISIX's X-Userinfo header.
func TestRepoYAML_ServiceSideAuth(t *testing.T) {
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
	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("repo YAML should validate: %v", errs)
	}
	cfg, err := CreateFromOptions(opts)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.Authn.Enabled() {
		t.Fatal("repo YAML must enable service-side auth.mode")
	}
	if !cfg.Authn.JWTEnabled {
		t.Fatal("repo YAML must configure auth.jwt so the verifier can be built")
	}
	// Turning on auth.mode also turns on the local PDP: it used to be gated on
	// trust-proxy-headers, which stays false once the service verifies JWTs.
	if !cfg.Authz.Enabled {
		t.Fatal("auth.mode != off must enable the authorization checker")
	}
}

func repoYAML(t *testing.T) string {
	t.Helper()
	for _, p := range []string{
		"../../../config/alarm.yaml",
		"../../config/alarm.yaml",
		"config/alarm.yaml",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Fatal("could not find config/alarm.yaml relative to the test cwd")
	return ""
}
