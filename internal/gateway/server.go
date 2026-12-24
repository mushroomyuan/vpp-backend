package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	gatewaypb "github.com/mushroomyuan/vpp-backend/api/gateway/proto/gen"
	grpcpkg "github.com/mushroomyuan/vpp-backend/gateway/adapter/inbound/grpc"
	httppkg "github.com/mushroomyuan/vpp-backend/gateway/adapter/inbound/http"
	kafkasub "github.com/mushroomyuan/vpp-backend/gateway/adapter/inbound/kafka"
	emslog "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/ems_log"
	kafkapub "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/kafka"
	gatewaymetrics "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/metrics"
	adapterpostgres "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/postgres"
	resourcegrpc "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/resource_grpc"
	"github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/simulator"
	telemetrygrpc "github.com/mushroomyuan/vpp-backend/gateway/adapter/outbound/telemetry_grpc"
	"github.com/mushroomyuan/vpp-backend/gateway/application"
	"github.com/mushroomyuan/vpp-backend/gateway/application/worker"
	"github.com/mushroomyuan/vpp-backend/gateway/config"
	"github.com/mushroomyuan/vpp-backend/gateway/domain/binding"
	infrapg "github.com/mushroomyuan/vpp-backend/gateway/infrastructure/persistent/postgres"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authn/token"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/keyauth"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

type gatewayServer struct {
	app                   application.Application
	grpcSrv               *googlegrpc.Server
	httpSrv               *http.Server
	cfg                   *config.Config
	metricsClient         *metrics.Client
	metricsCancel         context.CancelFunc
	telemetryClient       *telemetrygrpc.TelemetryGRPCClient
	resourceClient        *resourcegrpc.Client
	lifecycleConsumer     *kafkasub.LifecycleConsumer
	mappingReconciler     *worker.MappingReconciler
	commandEventPublisher *kafkapub.CommandEventPublisher
	authzWiring           *authz.Wiring
}

type preparedServer struct {
	*gatewayServer
}

func createServer(
	appCfg *config.Config,
	dbCfg platformpostgres.Config,
	telemetryCfg telemetrygrpc.Config,
	resourceCfg resourcegrpc.Config,
	simulatorCfg simulator.Config,
) (*gatewayServer, error) {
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

	if err := authn.ValidateExternalForEnforce(cfg.Authn.Mode, cfg.Authn.ExternalEnabled); err != nil {
		return nil, err
	}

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

	consumerMetrics := platkafka.NewMetrics(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(consumerMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register kafka consumer metrics: %w", err)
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

	var tokenSrc token.Provider
	if cfg.Authn.ServiceEnabled {
		src, srcErr := token.NewSource(token.Config{
			TokenURL:      cfg.Authn.TokenURL,
			ClientID:      cfg.Authn.ClientID,
			ClientSecret:  cfg.Authn.ClientSecret,
			RefreshMargin: cfg.Authn.RefreshMargin,
		}, authnMetrics)
		if srcErr != nil {
			metricsCancel()
			return nil, fmt.Errorf("init service token source: %w", srcErr)
		}
		tokenSrc = src
	}

	// Outbound identity is mandatory under enforce: without service
	// credentials the interceptor is never installed and east-west calls leave
	// anonymously, failing at the callee as Unauthenticated.
	if err := authn.ValidateOutboundForEnforce(cfg.Authn.Mode, cfg.Authn.ServiceEnabled); err != nil {
		metricsCancel()
		return nil, err
	}

	telemetryCfg.TokenProvider = tokenSrc
	resourceCfg.TokenProvider = tokenSrc

	pg := infrapg.NewPostgres(dbCfg)
	if sqlDB, err := pg.SQLDb(); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: could not obtain sql.DB")
	} else if err := metricsClient.RegisterCollector(
		metrics.NewDBCollector(sqlDB, dbCfg.Driver, "primary"),
	); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: collector registration failed")
	}

	mappingInfra := infrapg.NewMappingRepository(pg)
	mappingRepo := adapterpostgres.NewMappingRepositoryPostgres(mappingInfra)
	commandExecutions := adapterpostgres.NewCommandExecutionRepositoryPostgres(infrapg.NewCommandExecutionRepository(pg))

	telemetryClient, err := telemetrygrpc.NewTelemetryGRPCClient(telemetryCfg)
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("init telemetry gRPC client: %w", err)
	}
	resourceClient, err := resourcegrpc.NewClient(resourceCfg)
	if err != nil {
		metricsCancel()
		_ = telemetryClient.Close()
		return nil, fmt.Errorf("init resource gRPC client: %w", err)
	}
	bindingCache := binding.NewCache(binding.CacheConfig{
		Catalog: resourceClient,
		TTL:     cfg.BindingCacheTTL,
		MaxAge:  cfg.BindingCacheMaxAge,
	})

	defaultClient := emslog.NewEMSLogClient()
	var simClient *simulator.Client
	if strings.TrimSpace(simulatorCfg.Addr) != "" {
		c, err := simulator.NewClient(simulatorCfg)
		if err != nil {
			metricsCancel()
			_ = telemetryClient.Close()
			_ = resourceClient.Close()
			return nil, fmt.Errorf("init simulator client: %w", err)
		}
		simClient = c
	}
	emsClient := simulator.NewRouter(simClient, defaultClient)

	commandEventPublisher := kafkapub.NewCommandEventPublisher(kafkapub.CommandEventPublisherConfig{
		Brokers:                appCfg.Kafka.Brokers,
		Topic:                  appCfg.Kafka.CommandTopic,
		AllowAutoTopicCreation: appCfg.Kafka.AllowAutoTopicCreation,
		MaxMessageBytes:        appCfg.Kafka.MaxMessageBytes,
	})
	commandOutboxRepo := adapterpostgres.NewCommandOutboxRepositoryPostgres(infrapg.NewCommandOutboxRepository(pg))
	commandOutboxMetrics := gatewaymetrics.NewCommandOutbox(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(commandOutboxMetrics.Collector()); err != nil {
		metricsCancel()
		_ = telemetryClient.Close()
		_ = resourceClient.Close()
		_ = commandEventPublisher.Close()
		return nil, fmt.Errorf("register command outbox metrics: %w", err)
	}
	commandOutboxRelay := worker.NewCommandOutboxRelay(commandOutboxRepo, commandEventPublisher, worker.CommandOutboxRelayConfig{
		PollInterval: cfg.CommandOutbox.PollInterval,
		BatchSize:    cfg.CommandOutbox.BatchSize,
	}, commandOutboxMetrics)
	commandExecutionMetrics := gatewaymetrics.NewCommandExecution(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(commandExecutionMetrics.Collector()); err != nil {
		metricsCancel()
		_ = telemetryClient.Close()
		_ = resourceClient.Close()
		_ = commandEventPublisher.Close()
		return nil, fmt.Errorf("register command execution metrics: %w", err)
	}
	commandExecutor := worker.NewCommandExecutor(commandExecutions, emsClient, worker.CommandExecutorConfig{
		PollInterval:   cfg.CommandExecution.PollInterval,
		BatchSize:      cfg.CommandExecution.BatchSize,
		Lease:          cfg.CommandExecution.Lease,
		AttemptTimeout: cfg.CommandExecution.AttemptTimeout,
		RetryMin:       cfg.CommandExecution.RetryMin,
		RetryMax:       cfg.CommandExecution.RetryMax,
	}, commandExecutionMetrics)

	app := application.NewApplication(application.Dependencies{
		MappingRepo:        mappingRepo,
		CommandExecutions:  commandExecutions,
		Bindings:           bindingCache,
		TelemetryClient:    telemetryClient,
		EMSClient:          emsClient,
		CommandOutboxRelay: commandOutboxRelay,
		CommandExecutor:    commandExecutor,
		Metrics:            metricsClient,
	})

	lifecycleConsumer := kafkasub.NewLifecycleConsumer(
		kafkasub.LifecycleConsumerConfig{
			Brokers:      appCfg.Kafka.Brokers,
			Topic:        appCfg.Kafka.Topic,
			GroupID:      appCfg.Kafka.GroupID,
			RetryBackoff: appCfg.Kafka.RetryBackoff,
		},
		app.Commands.DisableMappingByCUCode,
		bindingCache,
		consumerMetrics,
	)

	// Mapping reconciler: the convergence half of resource-event consumption. It
	// needs the same read-only resource client as the binding cache.
	reconcileMetrics := gatewaymetrics.NewReconcile(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(reconcileMetrics.Collector()); err != nil {
		metricsCancel()
		_ = telemetryClient.Close()
		_ = resourceClient.Close()
		_ = commandEventPublisher.Close()
		return nil, fmt.Errorf("register mapping reconcile metrics: %w", err)
	}
	mappingReconciler := worker.NewMappingReconciler(
		mappingRepo,
		resourceClient,
		worker.MappingReconcilerConfig{
			Interval:  cfg.MappingReconcile.Interval,
			BatchSize: cfg.MappingReconcile.BatchSize,
			DryRun:    cfg.MappingReconcile.DryRun,
		},
		reconcileMetrics,
	)

	gatewaySvc := grpcpkg.NewServer(app)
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
	// Reflection is a streaming service and is intentionally outside the unary
	// service-auth interceptor. It stays for local grpcurl only: it returns
	// descriptors, not business data, and is not routed through APISIX.
	reflection.Register(grpcSrv)
	gatewaypb.RegisterGatewayServiceServer(grpcSrv, gatewaySvc)

	var (
		permissionChecker authz.PermissionChecker
		authzWiring       *authz.Wiring
	)
	if cfg.Authz.Enabled {
		wired, err := authz.Wire(cfg.Authz,
			httppkg.AuthzCatalog(cfg.Authz.PolicyOwner, cfg.Authz.ModelID),
			cfg.ServiceName, metricsClient)
		if err != nil {
			metricsCancel()
			_ = telemetryClient.Close()
			_ = resourceClient.Close()
			_ = commandEventPublisher.Close()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.Checker
		authzWiring = wired
	}

	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)
	userAuth := httppkg.AuthMiddleware(httppkg.AuthConfig{
		Mode:     cfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker)

	var externalAuth gin.HandlerFunc
	if cfg.Authn.ExternalEnabled {
		externalAuth = keyauth.Middleware(keyauth.Config{
			Mode:     cfg.Authn.Mode,
			Resolver: keyauth.StaticKeys(cfg.Authn.ExternalKeys),
			Metrics:  authnMetrics,
		})
	}
	httppkg.RegisterRoutes(ginEngine, app, userAuth, externalAuth)

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: ginEngine,
	}

	return &gatewayServer{
		app:                   app,
		grpcSrv:               grpcSrv,
		httpSrv:               httpSrv,
		cfg:                   cfg,
		metricsClient:         metricsClient,
		metricsCancel:         metricsCancel,
		telemetryClient:       telemetryClient,
		resourceClient:        resourceClient,
		lifecycleConsumer:     lifecycleConsumer,
		mappingReconciler:     mappingReconciler,
		commandEventPublisher: commandEventPublisher,
		authzWiring:           authzWiring,
	}, nil
}

func (s *gatewayServer) PrepareRun() *preparedServer {
	return &preparedServer{s}
}

func (s *preparedServer) Run() error {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	workerCtx, workerCancel := context.WithCancel(rootCtx)
	defer workerCancel()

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

	eg.Go(func() error {
		if err := s.lifecycleConsumer.Run(egCtx); err != nil {
			return fmt.Errorf("lifecycle consumer: %w", err)
		}
		return nil
	})

	// The reconciler is a supervised worker: a failed sweep is logged and retried,
	// never fatal. It exits on egCtx cancellation like the other servers.
	eg.Go(func() error {
		s.mappingReconciler.Start(egCtx)
		return nil
	})

	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		s.app.Workers.CommandOutboxRelay.Start(workerCtx)
	}()
	executorDone := make(chan struct{})
	go func() {
		defer close(executorDone)
		s.app.Workers.CommandExecutor.Start(workerCtx)
	}()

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

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		s.grpcSrv.GracefulStop()
		if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Error("HTTP graceful shutdown error")
		}
		if err := s.telemetryClient.Close(); err != nil {
			logrus.WithError(err).Warn("telemetry gRPC client close error")
		}
		if err := s.resourceClient.Close(); err != nil {
			logrus.WithError(err).Warn("resource gRPC client close error")
		}
		if err := s.lifecycleConsumer.Close(); err != nil {
			logrus.WithError(err).Warn("lifecycle consumer close error")
		}
		workerCancel()
		<-relayDone
		<-executorDone
		if err := s.commandEventPublisher.Close(); err != nil {
			logrus.WithError(err).Warn("command event publisher close error")
		}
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
