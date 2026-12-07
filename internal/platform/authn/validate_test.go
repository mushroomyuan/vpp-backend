package authn

import (
	"strings"
	"testing"
)

func TestValidateMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    Mode
		env     string
		wantErr string
	}{
		{name: "enforce prod", mode: ModeEnforce, env: "prod"},
		{name: "enforce empty env", mode: ModeEnforce, env: ""},
		{name: "off dev", mode: ModeOff, env: "dev"},
		{name: "off local", mode: ModeOff, env: "local"},
		{name: "off test", mode: ModeOff, env: "test"},
		{name: "off ci", mode: ModeOff, env: "ci"},
		{name: "off prod", mode: ModeOff, env: "prod", wantErr: "only allowed"},
		{name: "off empty env", mode: ModeOff, env: "", wantErr: "only allowed"},
		{name: "empty", mode: "", env: "dev", wantErr: "required"},
		{name: "legacy observe", mode: "observe", env: "dev", wantErr: "must be enforce|off"},
		{name: "wrong case", mode: "Enforce", env: "prod", wantErr: "must be enforce|off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateMode(tt.mode, tt.env)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateResolved(t *testing.T) {
	base := Resolved{
		Mode:       ModeEnforce,
		JWTEnabled: true,
		Audience:   "vpp-resource-dev-client",
	}
	if err := ValidateResolved(base); err != nil {
		t.Fatalf("valid resolved: %v", err)
	}
	if err := ValidateResolved(Resolved{Mode: ModeOff}); err != nil {
		t.Fatalf("off must not require JWT: %v", err)
	}
	noJWT := base
	noJWT.JWTEnabled = false
	if err := ValidateResolved(noJWT); err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("missing JWT err = %v", err)
	}
	noAud := base
	noAud.Audience = ""
	if err := ValidateResolved(noAud); err == nil || !strings.Contains(err.Error(), "audience") {
		t.Fatalf("missing audience err = %v", err)
	}
	if err := ValidateResolved(Resolved{Mode: "observe"}); err == nil {
		t.Fatal("legacy observe must fail")
	}
	clash := base
	clash.ServiceAudiences = []string{clash.Audience}
	if err := ValidateResolved(clash); err == nil || !strings.Contains(err.Error(), "must not be a gRPC service caller") {
		t.Fatalf("user audience as service caller err = %v", err)
	}
}

func TestResolveServiceAudiences(t *testing.T) {
	got := Resolve(Options{
		RPCAllowlist: []RPCAllow{
			{Method: "/a", Callers: []string{"vpp-b-svc", "vpp-a-svc"}},
			{Method: "/b", Callers: []string{"vpp-a-svc", " "}},
		},
	}).ServiceAudiences
	if len(got) != 2 || got[0] != "vpp-a-svc" || got[1] != "vpp-b-svc" {
		t.Fatalf("service audiences = %v, want [vpp-a-svc vpp-b-svc]", got)
	}
	if got := Resolve(Options{}).ServiceAudiences; got != nil {
		t.Fatalf("empty rules audiences = %v, want nil", got)
	}
}

func TestValidateExternalForEnforce(t *testing.T) {
	if err := ValidateExternalForEnforce(ModeEnforce, true); err != nil {
		t.Fatalf("enforce with keys: %v", err)
	}
	if err := ValidateExternalForEnforce(ModeEnforce, false); err == nil {
		t.Fatal("enforce without external keys must fail")
	}
	if err := ValidateExternalForEnforce(ModeOff, false); err != nil {
		t.Fatalf("off must not require external keys: %v", err)
	}
}

func TestValidateDurations(t *testing.T) {
	if err := (JWTConfig{}).ValidateDurations(); err != nil {
		t.Fatalf("empty jwt durations must be allowed: %v", err)
	}
	if err := (ServiceConfig{}).ValidateDurations(); err != nil {
		t.Fatalf("empty service durations must be allowed: %v", err)
	}
	if err := (JWTConfig{JWKSRefresh: "15m", ClockSkew: "30s"}).ValidateDurations(); err != nil {
		t.Fatalf("valid jwt durations: %v", err)
	}
	if err := (ServiceConfig{RefreshMargin: "30s"}).ValidateDurations(); err != nil {
		t.Fatalf("valid service durations: %v", err)
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"jwks-refresh", (JWTConfig{JWKSRefresh: "15M"}).ValidateDurations(), "auth.jwt.jwks-refresh"},
		{"clock-skew", (JWTConfig{ClockSkew: "0s"}).ValidateDurations(), "auth.jwt.clock-skew"},
		{"refresh-margin", (ServiceConfig{RefreshMargin: "-1s"}).ValidateDurations(), "auth.service.refresh-margin"},
	}
	for _, tc := range cases {
		if tc.err == nil || !strings.Contains(tc.err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want contains %q", tc.name, tc.err, tc.want)
		}
	}
}
