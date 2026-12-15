package resource

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sirupsen/logrus"
	googlegrpc "google.golang.org/grpc"

	resourcepb "github.com/mushroomyuan/vpp-backend/api/resource/proto/gen"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
	grpcpkg "github.com/mushroomyuan/vpp-backend/resource/adapter/inbound/grpc"
	httpgateway "github.com/mushroomyuan/vpp-backend/resource/adapter/inbound/http"
	kafka "github.com/mushroomyuan/vpp-backend/resource/adapter/outbound/kafka"
	outboxmetrics "github.com/mushroomyuan/vpp-backend/resource/adapter/outbound/metrics"
	adapter "github.com/mushroomyuan/vpp-backend/resource/adapter/outbound/postgres"
	"github.com/mushroomyuan/vpp-backend/resource/application"
	"github.com/mushroomyuan/vpp-backend/resource/config"
	"github.com/mushroomyuan/vpp-backend/resource/infrastructure/persistent/postgres"
)

// server.go：组装（wiring）——createServer 把各层组件装配成 resourceServer。
// 生命周期编排（启动顺序、优雅关停）在 lifecycle.go。

// ─── server structs ───────────────────────────────────────────────────────────

type resourceServer struct {
	grpcSrv        *googlegrpc.Server
	httpSrv        *http.Server
	app            application.Application
	cfg            *config.Config
	metricsClient  *metrics.Client
	metricsCancel  context.CancelFunc
	eventPublisher *kafka.EventPublisher
	authzWiring    *authz.Wiring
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

	if err := authn.ValidateResolved(cfg.Authn); err != nil {
		return nil, err
	}
	if err := authz.ValidateResolved(cfg.Authz); err != nil {
		return nil, err
	}
	authz.LogResolved(cfg.Authz)
	if cfg.Authn.Mode == authn.ModeOff {
		logrus.Warn("auth.mode=off: authentication and authorization are disabled (dev/test only)")
	}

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

	// ── authentication (service-side JWT verify + east-west service token) ────
	authnMetrics := authn.NewMetrics(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(authnMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register authn metrics: %w", err)
	}

	var userVerifier, serviceVerifier *jwt.Verifier
	if cfg.Authn.IDPEnabled {
		userVerifier, err = jwt.NewVerifier(jwt.Config{
			Kind:        authn.VerifyKindUser,
			Issuer:      cfg.Authn.Issuer,
			Audience:    cfg.Authn.UserAudience,
			JWKSURL:     cfg.Authn.JWKSURL,
			JWKSRefresh: cfg.Authn.JWKSRefresh,
			ClockSkew:   cfg.Authn.ClockSkew,
		}, authnMetrics)
		if err != nil {
			metricsCancel()
			return nil, fmt.Errorf("init user jwt verifier: %w", err)
		}
		if len(cfg.Authn.ServiceAudiences) > 0 {
			serviceVerifier, err = jwt.NewVerifier(jwt.Config{
				Kind:             authn.VerifyKindService,
				Issuer:           cfg.Authn.Issuer,
				JWKSURL:          cfg.Authn.JWKSURL,
				AllowedAudiences: cfg.Authn.ServiceAudiences,
				JWKSRefresh:      cfg.Authn.JWKSRefresh,
				ClockSkew:        cfg.Authn.ClockSkew,
			}, authnMetrics)
			if err != nil {
				metricsCancel()
				return nil, fmt.Errorf("init service jwt verifier: %w", err)
			}
		}
	}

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
	nodeInfra := postgres.NewNodeRepository(pg)
	outboxInfra := postgres.NewOutboxRepository(pg)

	// ── adapter (port.XxxRepository implementations) ─────────────────────────
	siteRepo := adapter.NewSiteRepositoryPostgres(siteInfra, nodeInfra)
	assetRepo := adapter.NewAssetRepositoryPostgres(assetInfra, nodeInfra)
	cuRepo := adapter.NewCURepositoryPostgres(cuInfra, nodeInfra)
	capabilityRepo := adapter.NewCUCapabilityRepositoryPostgres(capabilityInfra)
	pointRepo := adapter.NewPointRepositoryPostgres(pointInfra, nodeInfra)
	scopeRepo := adapter.NewScopeRepositoryPostgres(scopeInfra)
	nodeRepo := adapter.NewNodeRepositoryPostgres(nodeInfra, pointInfra)
	outboxRepo := adapter.NewOutboxRepositoryPostgres(outboxInfra)

	// ── outbox relay metrics (backlog is the signal that events are stuck) ────
	outboxMetrics := outboxmetrics.New(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(outboxMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register outbox metrics: %w", err)
	}

	// ── event publisher (Kafka; disabled when brokers are empty) ──────────────
	eventPublisher := kafka.NewEventPublisher(kafka.Config{
		Brokers:                cfg.Kafka.Brokers,
		Topic:                  cfg.Kafka.Topic,
		AllowAutoTopicCreation: cfg.Kafka.AllowAutoTopicCreation,
		MaxMessageBytes:        cfg.Kafka.MaxMessageBytes,
	})

	// ── application layer (all CQRS handlers + background workers) ────────────
	app := application.NewApplication(application.Dependencies{
		SiteRepo:          siteRepo,
		AssetRepo:         assetRepo,
		CURepo:            cuRepo,
		CUCapabilityRepo:  capabilityRepo,
		PointRepo:         pointRepo,
		ScopeRepo:         scopeRepo,
		NodeRepo:          nodeRepo,
		Metrics:           metricsClient,
		OutboxRelayConfig: cfg.OutboxRelayConfig,
		EventPublisher:    eventPublisher,
		OutboxRepo:        outboxRepo,
		OutboxMetrics:     outboxMetrics,
	})

	// ── gRPC service implementation ───────────────────────────────────────────
	resourceSvc := grpcpkg.NewServer(app)

	var serviceResolver grpcauth.ServiceIdentityResolver
	if serviceVerifier != nil {
		serviceResolver = grpcauth.NewJWTServiceResolver(serviceVerifier)
	}
	grpcSrv := platformserver.NewGRPCServer(
		grpcauth.ServiceAuthUnaryServerInterceptor(grpcauth.ServiceConfig{
			Mode:     cfg.Authn.Mode,
			Resolver: serviceResolver,
			Rules:    cfg.Authn.Rules,
			Metrics:  authnMetrics,
		}),
	)
	resourcepb.RegisterResourceServiceServer(grpcSrv, resourceSvc)

	// ── HTTP layer (gin + grpc-gateway in-process) ────────────────────────────
	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)

	var permissionChecker authz.PermissionChecker
	var authzWiring *authz.Wiring
	if cfg.Authz.Enabled {
		wired, err := authz.Wire(cfg.Authz,
			httpgateway.AuthzCatalog(cfg.Authz.PolicyOwner, cfg.Authz.ModelID),
			cfg.ServiceName, metricsClient)
		if err != nil {
			metricsCancel()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		authzWiring = wired
		permissionChecker = wired.Checker
	}

	ginEngine.Use(httpgateway.AuthMiddleware(httpgateway.AuthConfig{
		Mode:     cfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker))

	if err := httpgateway.MountGateway(context.Background(), ginEngine, resourceSvc); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("mount grpc-gateway: %w", err)
	}

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: ginEngine,
	}

	return &resourceServer{
		grpcSrv:        grpcSrv,
		httpSrv:        httpSrv,
		app:            app,
		cfg:            cfg,
		metricsClient:  metricsClient,
		metricsCancel:  metricsCancel,
		eventPublisher: eventPublisher,
		authzWiring:    authzWiring,
	}, nil
}
