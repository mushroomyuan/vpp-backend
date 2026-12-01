package authz

import (
	"context"
	"errors"
	"fmt"

	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/sirupsen/logrus"
)

// Wiring bundles the authz components assembled for one service (C7):
// the local PDP checker, the optional Casdoor client/syncer, and the
// service's permission catalog.
type Wiring struct {
	Checker *Checker
	Syncer  *Syncer
	Admin   PermissionAdmin
	Catalog Catalog
	// RegisterCatalog mirrors Resolved.RegisterCatalog for Start.
	RegisterCatalog bool
}

// Wire assembles the authz stack from a Resolved config and registers authz
// metrics when mc is non-nil. The service-specific permission catalog is
// supplied by the caller.
func Wire(r Resolved, catalog Catalog, serviceName string, mc *metrics.Client) (*Wiring, error) {
	out := &Wiring{
		Catalog:         catalog,
		RegisterCatalog: r.RegisterCatalog,
	}

	authzMetrics := NewMetrics(serviceName)
	if mc != nil {
		if err := mc.RegisterCollector(authzMetrics.Collector()); err != nil {
			return nil, fmt.Errorf("register authz metrics: %w", err)
		}
	}

	checker, err := NewCheckerWithMetrics(r.Config, authzMetrics)
	if err != nil {
		return nil, err
	}
	out.Checker = checker

	if r.Sync || r.RegisterCatalog {
		client, err := NewCasdoorClient(r.Client)
		if err != nil {
			return nil, err
		}
		out.Admin = client
		if r.Sync {
			out.Syncer = NewSyncerWithMetrics(client, checker, r.Config, authzMetrics)
			logrus.Infof("authz syncer configured (casdoor=%s owner=%s interval=%s register-catalog=%v)",
				r.Client.BaseURL, r.Config.Owner, r.Config.SyncInterval, r.RegisterCatalog)
		} else {
			logrus.Infof("authz catalog register enabled without syncer (casdoor=%s)", r.Client.BaseURL)
		}
	}
	if out.Syncer == nil {
		logrus.Warn("authz checker enabled without syncer — using snapshot/safety-net only")
	}
	return out, nil
}

// Start registers the permission catalog (C9, warn-and-continue on failure)
// and then runs the Casdoor policy syncer (B1 pull) until ctx is cancelled.
// It is a no-op when neither is configured, so callers may invoke it
// unconditionally inside an errgroup.
func (w *Wiring) Start(ctx context.Context) error {
	if w == nil {
		return nil
	}
	if w.RegisterCatalog && w.Admin != nil {
		res, err := RegisterCatalog(ctx, w.Admin, w.Catalog)
		if err != nil {
			logrus.WithError(err).Warn("authz catalog register failed (continuing with sync)")
		} else {
			logrus.Infof("authz catalog registered: added=%d updated=%d skipped=%d",
				res.Added, res.Updated, res.Skipped)
		}
	}
	if w.Syncer == nil {
		return nil
	}
	if err := w.Syncer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logrus.WithError(err).Warn("authz syncer stopped")
	}
	return nil
}
