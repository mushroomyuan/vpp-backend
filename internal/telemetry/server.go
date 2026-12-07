package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	telemetrypb "github.com/mushroomyuan/vpp-backend/api/telemetry/proto/gen"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	platformredis "github.com/mushroomyuan/vpp-backend/platform/redis"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
	grpcpkg "github.com/mushroomyuan/vpp-backend/telemetry/adapter/inbound/grpc"
	httpgw "github.com/mushroomyuan/vpp-backend/telemetry/adapter/inbound/http"
	kafka "github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/kafka"
	redisadapter "github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/redis"
	"github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/timescaledb"
	"github.com/mushroomyuan/vpp-backend/telemetry/application"
	"github.com/mushroomyuan/vpp-backend/telemetry/config"
)

type telemetryServer struct {
	grpcSrv        *googlegrpc.Server
	httpSrv        *http.Server
	gatewayCancel  context.CancelFunc
	cfg            *config.Config
	metricsClient  *metrics.Client
	metricsCancel  context.CancelFunc
	redisClient    *platformredis.Client
	tsPool         *pgxpool.Pool
	kafkaPublisher *kafka.EventPublisher
	authzWiring    *authz.Wiring
}

type preparedServer struct {
	*telemetryServer
}

func createServer(
	appCfg *config.Config,
	tsCfg timescaledb.Config,
	redisCfg platformredis.Config,
	kafkaCfg kafka.Config,
) (*telemetryServer, error) {
	if err := authn.ValidateResolved(appCfg.Authn); err != nil {
		return nil, err
	}
	if err := authz.ValidateResolved(appCfg.Authz); err != nil {
		return nil, err
	}
	authz.LogResolved(appCfg.Authz)
	if appCfg.Authn.Mode == authn.ModeOff {
		logrus.Warn("auth.mode=off: authentication and authorization are disabled (dev/test only)")
	}

	metricsCtx, metricsCancel := context.WithCancel(context.Background())
	metricsClient, err := metrics.New(metricsCtx, metrics.Config{
		Addr:            appCfg.MetricsAddr,
		EnableGoMetrics: true,
	})
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("start metrics server: %w", err)
	}
	logrus.Infof("metrics server listening on %s", appCfg.MetricsAddr)

	tsPool, err := timescaledb.NewPool(context.Background(), tsCfg)
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("init timescaledb pool: %w", err)
	}
	logrus.Infof("timescaledb pool connected to %s:%d/%s", tsCfg.Host, tsCfg.Port, tsCfg.DBName)

	if err := timescaledb.ApplySchema(context.Background(), tsPool); err != nil {
		tsPool.Close()
		metricsCancel()
		return nil, fmt.Errorf("apply timescaledb schema: %w", err)
	}
	logrus.Info("timescaledb schema verified")

	redisClient, err := platformredis.New(redisCfg)
	if err != nil {
		metricsCancel()
		tsPool.Close()
		return nil, fmt.Errorf("init redis client: %w", err)
	}
	logrus.Infof("redis client connected to %s (db=%d)", redisCfg.Addr, redisCfg.DB)

	telemetryStore, aggregationStore := timescaledb.NewStores(tsPool)
	snapshotStore := redisadapter.NewSnapshotStore(redisClient.Client(), 0)
	eventPublisher := kafka.NewEventPublisher(kafkaCfg)

	app := application.NewApplication(application.Dependencies{
		TelemetryRepo:           telemetryStore,
		SnapshotRepo:            snapshotStore,
		AggregationRepo:         aggregationStore,
		EventPublisher:          eventPublisher,
		Metrics:                 metricsClient,
		IngestLimiter:           appCfg.RateLimit.Ingest,
		QueryAggregationLimiter: appCfg.RateLimit.QueryAggregation,
		GetFleetSnapshotLimiter: appCfg.RateLimit.GetFleetSnapshot,
		MetricStaleAge:          appCfg.MetricStaleAge,
	})

	var (
		permissionChecker authz.PermissionChecker
		authzWiring       *authz.Wiring
	)
	if appCfg.Authz.Enabled {
		wired, err := authz.Wire(appCfg.Authz,
			httpgw.AuthzCatalog(appCfg.Authz.PolicyOwner, appCfg.Authz.ModelID),
			appCfg.ServiceName, metricsClient)
		if err != nil {
			metricsCancel()
			_ = redisClient.Close()
			tsPool.Close()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.Checker
		authzWiring = wired
	}

	telemetrySvc := grpcpkg.NewServer(app)

	// ── authentication (east-west service tokens + northbound user JWT) ──────
	authnMetrics := authn.NewMetrics(appCfg.ServiceName)
	if err := metricsClient.RegisterCollector(authnMetrics.Collector()); err != nil {
		metricsCancel()
		_ = redisClient.Close()
		tsPool.Close()
		return nil, fmt.Errorf("register authn metrics: %w", err)
	}

	var userVerifier, serviceVerifier *jwt.Verifier
	if appCfg.Authn.IDPEnabled {
		userVerifier, err = jwt.NewVerifier(jwt.Config{
			Kind:        authn.VerifyKindUser,
			Issuer:      appCfg.Authn.Issuer,
			Audience:    appCfg.Authn.UserAudience,
			JWKSURL:     appCfg.Authn.JWKSURL,
			JWKSRefresh: appCfg.Authn.JWKSRefresh,
			ClockSkew:   appCfg.Authn.ClockSkew,
		}, authnMetrics)
		if err != nil {
			metricsCancel()
			_ = redisClient.Close()
			tsPool.Close()
			return nil, fmt.Errorf("init user jwt verifier: %w", err)
		}
		if len(appCfg.Authn.ServiceAudiences) > 0 {
			serviceVerifier, err = jwt.NewVerifier(jwt.Config{
				Kind:             authn.VerifyKindService,
				Issuer:           appCfg.Authn.Issuer,
				JWKSURL:          appCfg.Authn.JWKSURL,
				AllowedAudiences: appCfg.Authn.ServiceAudiences,
				JWKSRefresh:      appCfg.Authn.JWKSRefresh,
				ClockSkew:        appCfg.Authn.ClockSkew,
			}, authnMetrics)
			if err != nil {
				metricsCancel()
				_ = redisClient.Close()
				tsPool.Close()
				return nil, fmt.Errorf("init service jwt verifier: %w", err)
			}
		}
	}

	var serviceResolver grpcauth.ServiceIdentityResolver
	if serviceVerifier != nil {
		serviceResolver = grpcauth.NewJWTServiceResolver(serviceVerifier)
	}
	grpcSrv := platformserver.NewGRPCServer(
		grpcauth.ServiceAuthUnaryServerInterceptor(grpcauth.ServiceConfig{
			Mode:     appCfg.Authn.Mode,
			Resolver: serviceResolver,
			Rules:    appCfg.Authn.Rules,
			Metrics:  authnMetrics,
		}),
	)
	// Reflection is a streaming service and is intentionally outside the unary
	// service-auth interceptor. It stays for local grpcurl only: it returns
	// descriptors, not business data, and is not routed through APISIX.
	reflection.Register(grpcSrv)
	telemetrypb.RegisterTelemetryServiceServer(grpcSrv, telemetrySvc)

	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(appCfg.ServiceName, logger)
	ginEngine.Use(httpgw.AuthMiddleware(httpgw.AuthConfig{
		Mode:     appCfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker))

	gwCtx, gwCancel := context.WithCancel(context.Background())
	if err := httpgw.Mount(gwCtx, ginEngine, telemetrySvc); err != nil {
		gwCancel()
		metricsCancel()
		_ = redisClient.Close()
		tsPool.Close()
		return nil, fmt.Errorf("mount grpc-gateway: %w", err)
	}

	return &telemetryServer{
		grpcSrv:        grpcSrv,
		httpSrv:        &http.Server{Addr: appCfg.HTTPAddr, Handler: ginEngine},
		gatewayCancel:  gwCancel,
		cfg:            appCfg,
		metricsClient:  metricsClient,
		metricsCancel:  metricsCancel,
		redisClient:    redisClient,
		tsPool:         tsPool,
		kafkaPublisher: eventPublisher,
		authzWiring:    authzWiring,
	}, nil
}

func (s *telemetryServer) PrepareRun() *preparedServer {
	return &preparedServer{s}
}

func (s *preparedServer) Run() error {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	eg, egCtx := errgroup.WithContext(rootCtx)

	lis, err := net.Listen("tcp", s.cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen gRPC on %s: %w", s.cfg.GRPCAddr, err)
	}
	eg.Go(func() error {
		logrus.Infof("gRPC server listening on %s", s.cfg.GRPCAddr)
		if err := s.grpcSrv.Serve(lis); err != nil {
			return fmt.Errorf("gRPC server: %w", err)
		}
		return nil
	})

	eg.Go(func() error {
		logrus.Infof("HTTP server listening on %s", s.cfg.HTTPAddr)
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP server: %w", err)
		}
		return nil
	})

	eg.Go(func() error {
		select {
		case err := <-s.metricsClient.Errors():
			return fmt.Errorf("metrics server: %w", err)
		case <-egCtx.Done():
			return nil
		}
	})

	if s.authzWiring != nil {
		eg.Go(func() error {
			return s.authzWiring.Start(egCtx)
		})
	}

	eg.Go(func() error {
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(quit)
		select {
		case sig := <-quit:
			logrus.Infof("received signal %v — initiating graceful shutdown", sig)
			rootCancel()
			return nil
		case <-egCtx.Done():
			return nil
		}
	})

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-egCtx.Done()

		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer shutdownCancel()

		s.grpcSrv.GracefulStop()
		if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Error("HTTP graceful shutdown error")
		}
		if s.gatewayCancel != nil {
			s.gatewayCancel()
		}

		if err := s.redisClient.Close(); err != nil {
			logrus.WithError(err).Warn("redis close error")
		}
		if err := s.kafkaPublisher.Close(); err != nil {
			logrus.WithError(err).Warn("kafka publisher close error")
		}
		s.tsPool.Close()
		s.metricsCancel()
	}()

	if err := eg.Wait(); err != nil {
		logrus.WithError(err).Error("server stopped with error")
		<-shutdownDone
		return err
	}

	<-shutdownDone
	logrus.Info("server exited cleanly")
	return nil
}
