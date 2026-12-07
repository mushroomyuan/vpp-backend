package authz

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
)

// Syncer periodically pulls Casdoor permissions into a Checker (B1).
type Syncer struct {
	src     PermissionSource
	checker *Checker
	cfg     Config
	log     logrus.FieldLogger
	metrics *Metrics
}

// NewSyncer wires a permission source to checker. cfg should match the checker.
// NewSyncerWithMetrics wires a permission source to checker and optionally records C8 sync metrics.
func NewSyncerWithMetrics(src PermissionSource, checker *Checker, cfg Config, metrics *Metrics) *Syncer {
	cfg = cfg.withDefaults()
	return &Syncer{
		src:     src,
		checker: checker,
		cfg:     cfg,
		log:     logrus.WithField("component", "authz.syncer"),
		metrics: metrics,
	}
}

// SyncOnce fetches permissions and replaces local policies on success.
func (s *Syncer) SyncOnce(ctx context.Context) error {
	perms, err := s.src.FetchPermissions(ctx, s.cfg.PolicyOwner)
	if err != nil {
		if s.metrics != nil {
			s.metrics.ObserveSyncFailure()
		}
		return err
	}
	rules := PoliciesFromPermissions(perms, s.cfg.ModelID)
	now := time.Now().UTC()
	if err := s.checker.ReplacePolicies(rules, now); err != nil {
		if s.metrics != nil {
			s.metrics.ObserveSyncFailure()
		}
		return err
	}
	if len(rules) == 0 {
		fields := logrus.Fields{
			"owner": s.cfg.PolicyOwner,
			"model": s.cfg.ModelID,
			"perms": len(perms),
		}
		if len(perms) == 0 {
			s.log.WithFields(fields).Warn("authz policy sync returned no permissions; check authz.policy.owner")
		} else {
			s.log.WithFields(fields).Warn("authz policy sync imported 0 rules; check authz.policy.model")
		}
	}
	if s.metrics != nil {
		s.metrics.ObserveSyncSuccess(now, len(rules))
		prev, cur := s.metrics.RefreshFromChecker(s.checker)
		if prev != cur && (cur == TierStale || cur == TierInvalid) {
			s.log.WithFields(logrus.Fields{
				"from_tier":    prev.String(),
				"to_tier":      cur.String(),
				"last_success": s.checker.LastSuccess(),
			}).Error("authz policy sync tier degraded")
		}
	}
	s.log.WithFields(logrus.Fields{
		"owner":    s.cfg.PolicyOwner,
		"model":    s.cfg.ModelID,
		"rules":    len(rules),
		"perms":    len(perms),
		"syncedAt": now,
	}).Info("authz policy sync ok")
	return nil
}

// Run syncs immediately, then on interval until ctx is cancelled.
func (s *Syncer) Run(ctx context.Context) error {
	if err := s.SyncOnce(ctx); err != nil {
		s.log.WithError(err).Error("authz initial policy sync failed")
		// Continue into the loop so later intervals can recover.
	}
	t := time.NewTicker(s.cfg.SyncInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			if err := s.SyncOnce(ctx); err != nil {
				s.log.WithError(err).Error("authz policy sync failed")
			}
		}
	}
}

// MustSyncOnce is like SyncOnce but wraps errors for startup fail-fast callers.
func (s *Syncer) MustSyncOnce(ctx context.Context) error {
	if err := s.SyncOnce(ctx); err != nil {
		return fmt.Errorf("authz sync: %w", err)
	}
	return nil
}
