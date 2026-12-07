package authz

import (
	"testing"
	"time"
)

func boolPtr(b bool) *bool { return &b }

func TestResolve_ManagementDefaults(t *testing.T) {
	r := Resolve(Options{}, ResolveParams{
		AuthEnabled:         true,
		DefaultHealthyAfter: 5 * time.Minute,
		DefaultStaleAfter:   30 * time.Minute,
	})
	if !r.Enabled || !r.RegisterCatalog {
		t.Fatalf("switches: enabled=%v register=%v", r.Enabled, r.RegisterCatalog)
	}
	if r.HealthyAfter != 5*time.Minute || r.StaleAfter != 30*time.Minute {
		t.Fatalf("tiers: healthy=%s stale=%s", r.HealthyAfter, r.StaleAfter)
	}
	if r.SyncInterval != 30*time.Second {
		t.Fatalf("sync interval=%s", r.SyncInterval)
	}
	if r.PolicyOwner != "default" || r.ModelID != "default/vpp-rbac" {
		t.Fatalf("policy owner=%q model=%q", r.PolicyOwner, r.ModelID)
	}
	if r.DenyWritesWhenStale {
		t.Fatal("management-class services default DenyWritesWhenStale=false")
	}
	if r.SnapshotPath != "" {
		t.Fatalf("snapshot=%q", r.SnapshotPath)
	}
	c := r.Client
	if c.BaseURL != DefaultCasdoorURL || c.Organization != DefaultCasdoorOrg ||
		c.Application != DefaultCasdoorApp || c.Username != DefaultCasdoorUsername ||
		c.Password != DefaultCasdoorPassword {
		t.Fatalf("casdoor defaults: %+v", c)
	}
}

func TestResolve_ControlClassDefaults(t *testing.T) {
	r := Resolve(Options{}, ResolveParams{
		AuthEnabled:                true,
		DefaultHealthyAfter:        time.Minute,
		DefaultStaleAfter:          5 * time.Minute,
		DefaultDenyWritesWhenStale: true,
	})
	if !r.DenyWritesWhenStale {
		t.Fatal("control-class services default DenyWritesWhenStale=true")
	}
	if r.HealthyAfter != time.Minute || r.StaleAfter != 5*time.Minute {
		t.Fatalf("tiers: healthy=%s stale=%s", r.HealthyAfter, r.StaleAfter)
	}
}

func TestResolve_ExplicitDenyWritesOverridesDefault(t *testing.T) {
	r := Resolve(Options{DenyWritesWhenStale: boolPtr(false)}, ResolveParams{
		AuthEnabled:                true,
		DefaultDenyWritesWhenStale: true,
	})
	if r.DenyWritesWhenStale {
		t.Fatal("explicit deny-writes-when-stale: false must override the service default")
	}
}

func TestResolve_AuthDisabled(t *testing.T) {
	r := Resolve(Options{}, ResolveParams{AuthEnabled: false})
	if r.Enabled || r.RegisterCatalog {
		t.Fatalf("auth disabled must clear all switches: %+v", r)
	}
}

func TestResolve_RegisterCatalogDefaultAndOverride(t *testing.T) {
	defaultOn := Resolve(Options{}, ResolveParams{AuthEnabled: true})
	if !defaultOn.RegisterCatalog {
		t.Fatal("register-catalog must default to true when authz is enabled")
	}

	off := Resolve(Options{RegisterCatalog: boolPtr(false)}, ResolveParams{AuthEnabled: true})
	if !off.Enabled || off.RegisterCatalog {
		t.Fatalf("register-catalog=false must keep the checker but clear registration: %+v", off)
	}

	on := Resolve(Options{RegisterCatalog: boolPtr(true)}, ResolveParams{AuthEnabled: true})
	if !on.RegisterCatalog {
		t.Fatal("register-catalog=true must keep registration enabled")
	}
}

func TestResolve_ExplicitDurationsAndFallback(t *testing.T) {
	r := Resolve(Options{
		SyncInterval: "10s",
		HealthyAfter: "2m",
	}, ResolveParams{
		AuthEnabled:         true,
		DefaultHealthyAfter: 5 * time.Minute,
		DefaultStaleAfter:   30 * time.Minute,
	})
	if r.SyncInterval != 10*time.Second || r.HealthyAfter != 2*time.Minute {
		t.Fatalf("explicit durations: sync=%s healthy=%s", r.SyncInterval, r.HealthyAfter)
	}
	if r.StaleAfter != 30*time.Minute {
		t.Fatalf("empty stale-after must use service default, got %s", r.StaleAfter)
	}
}

func TestResolve_SnapshotPathPrecedence(t *testing.T) {
	explicit := Resolve(Options{SnapshotPath: "/tmp/x.json"}, ResolveParams{
		DefaultSnapshotPath: "/tmp/default.json",
	})
	if explicit.SnapshotPath != "/tmp/x.json" {
		t.Fatalf("explicit snapshot=%q", explicit.SnapshotPath)
	}
	fromDefault := Resolve(Options{}, ResolveParams{DefaultSnapshotPath: "/tmp/default.json"})
	if fromDefault.SnapshotPath != "/tmp/default.json" {
		t.Fatalf("default snapshot=%q", fromDefault.SnapshotPath)
	}
}

func TestValidateDurations(t *testing.T) {
	if err := (Options{}).ValidateDurations(); err != nil {
		t.Fatalf("empty durations must be allowed: %v", err)
	}
	if err := (Options{
		SyncInterval: "10s",
		HealthyAfter: "1m",
		StaleAfter:   "5m",
	}).ValidateDurations(); err != nil {
		t.Fatalf("valid durations: %v", err)
	}
	for _, o := range []Options{
		{SyncInterval: "bogus"},
		{HealthyAfter: "0s"},
		{StaleAfter: "-1s"},
	} {
		if err := o.ValidateDurations(); err == nil {
			t.Fatalf("expected error for %+v", o)
		}
	}
}

func TestResolve_CasdoorBlock(t *testing.T) {
	r := Resolve(Options{
		Casdoor: CasdoorOptions{
			URL:          "http://casdoor:8000",
			Organization: "org",
			Application:  "app",
			Username:     "user",
			Password:     "pass",
		},
	}, ResolveParams{})
	c := r.Client
	if c.BaseURL != "http://casdoor:8000" || c.Organization != "org" ||
		c.Application != "app" || c.Username != "user" || c.Password != "pass" {
		t.Fatalf("casdoor block: %+v", c)
	}
}

func TestResolve_PolicyBlock(t *testing.T) {
	r := Resolve(Options{Policy: PolicyOptions{Owner: "tenant-a", Model: "vpp-rbac"}}, ResolveParams{AuthEnabled: true})
	if r.PolicyOwner != "tenant-a" || r.ModelID != "tenant-a/vpp-rbac" {
		t.Fatalf("policy owner=%q model=%q", r.PolicyOwner, r.ModelID)
	}
}

func TestValidatePolicy(t *testing.T) {
	cases := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{"empty uses defaults", Options{}, false},
		{"valid", Options{Policy: PolicyOptions{Owner: "default", Model: "vpp-rbac"}}, false},
		{"owner with slash", Options{Policy: PolicyOptions{Owner: "a/b"}}, true},
		{"model with slash", Options{Policy: PolicyOptions{Model: "default/vpp-rbac"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.opts.ValidatePolicy()
			if tc.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateResolved_PolicySource(t *testing.T) {
	valid := Resolved{Config: Config{PolicyOwner: "default", ModelID: "default/vpp-rbac"}}
	if err := ValidateResolved(valid); err != nil {
		t.Fatalf("valid policy source: %v", err)
	}
	cases := []struct {
		name string
		r    Resolved
	}{
		{"missing owner", Resolved{Config: Config{ModelID: "default/vpp-rbac"}}},
		{"missing model", Resolved{Config: Config{PolicyOwner: "default"}}},
		{"owner mismatch", Resolved{Config: Config{PolicyOwner: "tenant-a", ModelID: "default/vpp-rbac"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateResolved(tc.r); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestValidateResolved_DegradationOrder(t *testing.T) {
	cases := []struct {
		name    string
		healthy time.Duration
		stale   time.Duration
		wantErr bool
	}{
		{"stale after healthy", 5 * time.Minute, 30 * time.Minute, false},
		{"stale equals healthy", 5 * time.Minute, 5 * time.Minute, false},
		{"stale before healthy", 30 * time.Minute, 5 * time.Minute, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Resolved{Config: Config{PolicyOwner: "default", ModelID: "default/vpp-rbac", HealthyAfter: tc.healthy, StaleAfter: tc.stale}}
			err := ValidateResolved(r)
			if tc.wantErr && err == nil {
				t.Fatal("expected an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
