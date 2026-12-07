package authz

import (
	"fmt"
	"strings"
	"time"
)

// ValidatePolicy rejects policy-source values that cannot be composed into a
// Casdoor model id. Empty values mean "use the default" and are allowed; the
// organization must not be duplicated inside the model name.
func (o Options) ValidatePolicy() error {
	owner := strings.TrimSpace(o.Policy.Owner)
	model := strings.TrimSpace(o.Policy.Model)
	if strings.Contains(owner, "/") {
		return fmt.Errorf("authz.policy.owner must be a Casdoor organization name without '/', got %q", owner)
	}
	if strings.Contains(model, "/") {
		return fmt.Errorf("authz.policy.model must be a bare model name without '/', got %q (put the organization in authz.policy.owner)", model)
	}
	return nil
}

// ValidateDurations rejects malformed or non-positive authz tuning values.
// Empty means "use the per-service default" (applied by Resolve); a non-empty
// value must parse and be greater than zero.
func (o Options) ValidateDurations() error {
	for _, item := range []struct{ name, value string }{
		{name: "authz.sync-interval", value: o.SyncInterval},
		{name: "authz.healthy-after", value: o.HealthyAfter},
		{name: "authz.stale-after", value: o.StaleAfter},
	} {
		if item.value == "" {
			continue
		}
		d, err := time.ParseDuration(item.value)
		if err != nil {
			return fmt.Errorf("%s: invalid duration %q: %w", item.name, item.value, err)
		}
		if d <= 0 {
			return fmt.Errorf("%s must be positive, got %q", item.name, item.value)
		}
	}
	return nil
}

// ValidateResolved checks the effective policy source and degradation policy.
// Resolve has already applied the per-service defaults, so this validates the
// values the Checker and Syncer will actually use.
func ValidateResolved(r Resolved) error {
	if r.PolicyOwner == "" {
		return fmt.Errorf("authz.policy.owner is required")
	}
	if r.ModelID == "" {
		return fmt.Errorf("authz.policy.model is required")
	}
	if !strings.HasPrefix(r.ModelID, r.PolicyOwner+"/") {
		return fmt.Errorf("authz.policy.model id %q must be prefixed by %q/", r.ModelID, r.PolicyOwner)
	}
	if r.StaleAfter < r.HealthyAfter {
		return fmt.Errorf("authz.stale-after (%s) must be >= authz.healthy-after (%s)", r.StaleAfter, r.HealthyAfter)
	}
	return nil
}
