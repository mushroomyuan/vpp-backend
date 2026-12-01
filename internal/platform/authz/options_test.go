package authz

import (
	"testing"
	"time"
)

func boolPtr(b bool) *bool { return &b }

func TestResolve_ManagementDefaults(t *testing.T) {
	r := Resolve(Options{}, ResolveParams{
		TrustProxyHeaders:   true,
		ServiceName:         "resource",
		DefaultHealthyAfter: 5 * time.Minute,
		DefaultStaleAfter:   30 * time.Minute,
	})
	if !r.Enabled || !r.Sync || !r.RegisterCatalog {
		t.Fatalf("switches: enabled=%v sync=%v register=%v", r.Enabled, r.Sync, r.RegisterCatalog)
	}
	if r.HealthyAfter != 5*time.Minute || r.StaleAfter != 30*time.Minute {
		t.Fatalf("tiers: healthy=%s stale=%s", r.HealthyAfter, r.StaleAfter)
	}
	if r.SyncInterval != 30*time.Second {
		t.Fatalf("sync interval=%s", r.SyncInterval)
	}
	if r.Owner != "default" || r.ModelFilter != "default/vpp-rbac" {
		t.Fatalf("owner=%q model=%q", r.Owner, r.ModelFilter)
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
		TrustProxyHeaders:          true,
		ServiceName:                "dispatch",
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
		TrustProxyHeaders:          true,
		DefaultDenyWritesWhenStale: true,
	})
	if r.DenyWritesWhenStale {
		t.Fatal("explicit deny-writes-when-stale: false must override the service default")
	}
}

func TestResolve_Disabled(t *testing.T) {
	r := Resolve(Options{Disabled: true}, ResolveParams{TrustProxyHeaders: true})
	if r.Enabled || r.Sync || r.RegisterCatalog {
		t.Fatalf("disabled must clear all switches: %+v", r)
	}
}

func TestResolve_NoTrustProxyHeaders(t *testing.T) {
	r := Resolve(Options{}, ResolveParams{TrustProxyHeaders: false})
	if r.Enabled || r.Sync || r.RegisterCatalog {
		t.Fatalf("trust-proxy-headers=false must clear all switches: %+v", r)
	}
}

func TestResolve_DisableRegisterCatalog(t *testing.T) {
	r := Resolve(Options{DisableRegisterCatalog: true}, ResolveParams{TrustProxyHeaders: true})
	if !r.Enabled || !r.Sync {
		t.Fatalf("enabled=%v sync=%v", r.Enabled, r.Sync)
	}
	if r.RegisterCatalog {
		t.Fatal("disable-register-catalog must clear RegisterCatalog only")
	}
}

func TestResolve_ExplicitDurationsAndFallback(t *testing.T) {
	r := Resolve(Options{
		SyncInterval: "10s",
		HealthyAfter: "2m",
		StaleAfter:   "bogus",
	}, ResolveParams{
		TrustProxyHeaders:   true,
		DefaultHealthyAfter: 5 * time.Minute,
		DefaultStaleAfter:   30 * time.Minute,
	})
	if r.SyncInterval != 10*time.Second || r.HealthyAfter != 2*time.Minute {
		t.Fatalf("explicit durations: sync=%s healthy=%s", r.SyncInterval, r.HealthyAfter)
	}
	if r.StaleAfter != 30*time.Minute {
		t.Fatalf("unparsable stale-after must fall back to service default, got %s", r.StaleAfter)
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
