package resource

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sirupsen/logrus"
	googlegrpc "google.golang.org/grpc"

	resourcepb "github.com/mushroomyuan/vpp-backend/api/resource/proto/gen"
	"github.com/mushroomyuan/vpp-backend/platform/authn/casdoor"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
	grpcpkg "github.com/mushroomyuan/vpp-backend/resource/adapter/inbound/grpc"
	kafka "github.com/mushroomyuan/vpp-backend/resource/adapter/outbound/kafka"
	adapter "github.com/mushroomyuan/vpp-backend/resource/adapter/outbound/postgres"
	"github.com/mushroomyuan/vpp-backend/resource/application"
	"github.com/mushroomyuan/vpp-backend/resource/config"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"

	// gateway.go declares `package ports` — alias for clarity
	gatewaypkg "github.com/mushroomyuan/vpp-backend/resource/adapter/inbound/http"
)

// server.go：组装（wiring）——createServer 把各层组件装配成 resourceServer。
// 生命周期编排（启动顺序、优雅关停）在 lifecycle.go。

// ─── server structs ───────────────────────────────────────────────────────────

type resourceServer struct {
	grpcSrv              *googlegrpc.Server
	httpSrv              *http.Server
	app                  application.Application
	cfg                  *config.Config
	metricsClient        *metrics.Client
	metricsCancel        context.CancelFunc
	eventPublisher       *kafka.EventPublisher
	authzSyncer          *authz.Syncer
	authzAdmin           authz.PermissionAdmin
	authzCatalog         authz.Catalog
	authzRegisterCatalog bool
}

type preparedServer struct {
	*resourceServer
}

// ─── wiring ───────────────────────────────────────────────────────────────────

// createServer wires every layer (postgres → infra repos → adapter →
// application → gRPC/HTTP servers) and returns a fully initialised but not-yet-
// started server. No goroutines are spawned here except for the metrics HTTP
// server, which has its own cancel function stored in resourceServer.
//
// dbCfg is driver-agnostic and intentionally separate from appCfg so that
// infrastructure details never leak into the application config type.
func createServer(appCfg *config.Config, dbCfg platformpostgres.Config) (*resourceServer, error) {
	cfg := appCfg

	// ── metrics ───────────────────────────────────────────────────────────────
	// The metrics server owns a dedicated context so it can be shut down
	// independently and cleanly before the process exits.
	metricsCtx, metricsCancel := context.WithCancel(context.Background())
	metricsClient, err := metrics.New(metricsCtx, metrics.Config{
		Addr:            cfg.MetricsAddr,
		EnableGoMetrics: true,
	})
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("start metrics server: %w", err)
	}
	logrus.Infof("metrics server listening on %s", cfg.MetricsAddr)

	// ── infrastructure layer ──────────────────────────────────────────────────
	pg := postgres.NewPostgres(dbCfg)

	// Register DB connection-pool metrics on the same /metrics endpoint.
	if sqlDB, err := pg.SQLDb(); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: could not obtain sql.DB")
	} else if err := metricsClient.RegisterCollector(
		metrics.NewDBCollector(sqlDB, dbCfg.Driver, "primary"),
	); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: collector registration failed")
	}

	siteInfra := postgres.NewSiteRepository(pg)
	assetInfra := postgres.NewAssetRepository(pg)
	cuInfra := postgres.NewCURepository(pg)
	capabilityInfra := postgres.NewCUCapabilityRepository(pg)
	pointInfra := postgres.NewPointRepository(pg)
	scopeInfra := postgres.NewScopeRepository(pg)
	jobInfra := postgres.NewJobRepository(pg, cfg.JobStuckTimeout)
	nodeInfra := postgres.NewNodeRepository(pg)
	outboxInfra := postgres.NewOutboxRepository(pg)

	// ── adapter (port.XxxRepository implementations) ─────────────────────────
	siteRepo := adapter.NewSiteRepositoryPostgres(siteInfra, nodeInfra)
	assetRepo := adapter.NewAssetRepositoryPostgres(assetInfra, nodeInfra)
	cuRepo := adapter.NewCURepositoryPostgres(cuInfra, nodeInfra)
	capabilityRepo := adapter.NewCUCapabilityRepositoryPostgres(capabilityInfra)
	pointRepo := adapter.NewPointRepositoryPostgres(pointInfra, nodeInfra)
	scopeRepo := adapter.NewScopeRepositoryPostgres(scopeInfra)
	jobRepo := adapter.NewJobRepositoryPostgres(jobInfra)
	nodeRepo := adapter.NewNodeRepositoryPostgres(nodeInfra, pointInfra)
	outboxRepo := adapter.NewOutboxRepositoryPostgres(outboxInfra)

	// ── event publisher (Kafka; no-op when brokers empty) ─────────────────────
	eventPublisher := kafka.NewEventPublisher(kafka.Config{
		Brokers: cfg.Kafka.Brokers,
		Topic:   cfg.Kafka.Topic,
	})

	// ── application layer (all CQRS handlers + background workers) ────────────
	app := application.NewApplication(application.Dependencies{
		SiteRepo:           siteRepo,
		AssetRepo:          assetRepo,
		CURepo:             cuRepo,
		CUCapabilityRepo:   capabilityRepo,
		PointRepo:          pointRepo,
		ScopeRepo:          scopeRepo,
		JobRepo:            jobRepo,
		NodeRepo:           nodeRepo,
		Metrics:            metricsClient,
		ImportWorkerConfig: cfg.WorkerConfig,
		OutboxRelayConfig:  cfg.OutboxRelayConfig,
		EventPublisher:     eventPublisher,
		OutboxRepo:         outboxRepo,
	})

	// ── gRPC service implementation ───────────────────────────────────────────
	// resourceRepo, cuRepo, pointRepo are passed explicitly because the gRPC
	// batch handlers (BatchCreateResources / CUs / Points) call repo methods
	// directly rather than going through CQRS command handlers.
	resourceSvc := grpcpkg.NewServer(app)

	grpcSrv := platformserver.NewGRPCServer()
	resourcepb.RegisterResourceServiceServer(grpcSrv, resourceSvc)

	// ── HTTP layer (gin + grpc-gateway in-process) ────────────────────────────
	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)

	var permissionChecker authz.PermissionChecker
	var authzSyncer *authz.Syncer
	var authzAdmin authz.PermissionAdmin
	var authzCatalog authz.Catalog
	if cfg.Authz.Enabled {
		wired, err := wireAuthz(cfg.Authz, cfg.ServiceName, metricsClient)
		if err != nil {
			metricsCancel()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.checker
		authzSyncer = wired.syncer
		authzAdmin = wired.admin
		authzCatalog = wired.catalog
	}

	ginEngine.Use(gatewaypkg.AuthMiddleware(gatewaypkg.AuthConfig{
		TrustProxyHeaders: cfg.TrustProxyHeaders,
	}, casdoor.ParseUserinfo, permissionChecker))

	if err := gatewaypkg.MountGateway(context.Background(), ginEngine, resourceSvc); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("mount grpc-gateway: %w", err)
	}

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: ginEngine,
	}

	return &resourceServer{
		grpcSrv:              grpcSrv,
		httpSrv:              httpSrv,
		app:                  app,
		cfg:                  cfg,
		metricsClient:        metricsClient,
		metricsCancel:        metricsCancel,
		eventPublisher:       eventPublisher,
		authzSyncer:          authzSyncer,
		authzAdmin:           authzAdmin,
		authzCatalog:         authzCatalog,
		authzRegisterCatalog: cfg.Authz.RegisterCatalog,
	}, nil
}

type authzWiring struct {
	checker *authz.Checker
	syncer  *authz.Syncer
	admin   authz.PermissionAdmin
	catalog authz.Catalog
}

func wireAuthz(cfg config.AuthzConfig, serviceName string, metricsClient *metrics.Client) (authzWiring, error) {
	var out authzWiring
	authzMetrics := authz.NewMetrics(serviceName)
	if metricsClient != nil {
		if err := metricsClient.RegisterCollector(authzMetrics.Collector()); err != nil {
			return out, fmt.Errorf("register authz metrics: %w", err)
		}
	}

	authzCfg := authz.Config{
		HealthyAfter:         cfg.HealthyAfter,
		StaleAfter:           cfg.StaleAfter,
		AllowReadWhenInvalid: cfg.AllowReadWhenInvalid,
		SnapshotPath:         cfg.SnapshotPath,
		SyncInterval:         cfg.SyncInterval,
		Owner:                cfg.Owner,
		ModelFilter:          cfg.ModelFilter,
	}
	checker, err := authz.NewCheckerWithMetrics(authzCfg, authzMetrics)
	if err != nil {
		return out, err
	}
	out.checker = checker
	out.catalog = gatewaypkg.AuthzCatalog(cfg.Owner, cfg.ModelFilter)

	if cfg.Sync || cfg.RegisterCatalog {
		client, err := authz.NewCasdoorClient(authz.CasdoorClientConfig{
			BaseURL:      cfg.CasdoorURL,
			Organization: cfg.CasdoorOrg,
			Application:  cfg.CasdoorApp,
			Username:     cfg.CasdoorUsername,
			Password:     cfg.CasdoorPassword,
		})
		if err != nil {
			return out, err
		}
		out.admin = client
		if cfg.Sync {
			out.syncer = authz.NewSyncerWithMetrics(client, checker, authzCfg, authzMetrics)
			logrus.Infof("authz syncer configured (casdoor=%s owner=%s interval=%s register-catalog=%v)",
				cfg.CasdoorURL, cfg.Owner, cfg.SyncInterval, cfg.RegisterCatalog)
		} else {
			logrus.Infof("authz catalog register enabled without syncer (casdoor=%s)", cfg.CasdoorURL)
		}
	}
	if out.syncer == nil {
		logrus.Warn("authz checker enabled without syncer — using snapshot/safety-net only")
	}
	return out, nil
}
