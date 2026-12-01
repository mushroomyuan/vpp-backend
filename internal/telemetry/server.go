package telemetry

import (
	"context"
	"fmt"
	"net"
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
	"github.com/mushroomyuan/vpp-backend/platform/authn/casdoor"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	platformredis "github.com/mushroomyuan/vpp-backend/platform/redis"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
	grpcpkg "github.com/mushroomyuan/vpp-backend/telemetry/adapter/inbound/grpc"
	kafka "github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/kafka"
	redisadapter "github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/redis"
	"github.com/mushroomyuan/vpp-backend/telemetry/adapter/outbound/timescaledb"
	"github.com/mushroomyuan/vpp-backend/telemetry/application"
	"github.com/mushroomyuan/vpp-backend/telemetry/config"
)

type telemetryServer struct {
	grpcSrv        *googlegrpc.Server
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
			grpcpkg.AuthzCatalog(appCfg.Authz.Owner, appCfg.Authz.ModelFilter),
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

	var extraUnary []googlegrpc.UnaryServerInterceptor
	if appCfg.TrustProxyHeaders {
		pep := grpcauth.UnaryServerInterceptor(
			grpcauth.Config{TrustProxyHeaders: true},
			casdoor.ParseUserinfo,
			permissionChecker,
			grpcpkg.CatalogOf,
			grpcauth.ProtoTenantID,
		)
		extraUnary = append(extraUnary, grpcpkg.WithMachineBypass(pep))
	}
	grpcSrv := platformserver.NewGRPCServer(extraUnary...)
	reflection.Register(grpcSrv)
	telemetrypb.RegisterTelemetryServiceServer(grpcSrv, telemetrySvc)

	return &telemetryServer{
		grpcSrv:        grpcSrv,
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

		_, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer shutdownCancel()

		s.grpcSrv.GracefulStop()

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
