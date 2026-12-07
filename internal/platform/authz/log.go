package authz

import "github.com/sirupsen/logrus"

// LogResolved records the effective degradation policy once at startup so the
// per-service defaults are visible without reading ResolveParams.
func LogResolved(r Resolved) {
	if !r.Enabled {
		return
	}
	logrus.WithFields(logrus.Fields{
		"policy_owner":            r.PolicyOwner,
		"policy_model":            r.ModelID,
		"healthy_after":           r.HealthyAfter.String(),
		"stale_after":             r.StaleAfter.String(),
		"deny_writes_when_stale":  r.DenyWritesWhenStale,
		"allow_read_when_invalid": r.AllowReadWhenInvalid,
	}).Info("authz degradation policy")
}
