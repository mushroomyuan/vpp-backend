package dispatch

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

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	dispatchpb "github.com/mushroomyuan/vpp-backend/api/dispatch/proto/gen"
	grpcpkg "github.com/mushroomyuan/vpp-backend/dispatch/adapter/inbound/grpc"
	httpgw "github.com/mushroomyuan/vpp-backend/dispatch/adapter/inbound/http"
	kafkasub "github.com/mushroomyuan/vpp-backend/dispatch/adapter/inbound/kafka"
	gatewaygrpc "github.com/mushroomyuan/vpp-backend/dispatch/adapter/outbound/gateway_grpc"
	kafkapub "github.com/mushroomyuan/vpp-backend/dispatch/adapter/outbound/kafka"
	adapterpostgres "github.com/mushroomyuan/vpp-backend/dispatch/adapter/outbound/postgres"
	"github.com/mushroomyuan/vpp-backend/dispatch/application"
	"github.com/mushroomyuan/vpp-backend/dispatch/application/command"
	"github.com/mushroomyuan/vpp-backend/dispatch/config"
	infrapg "github.com/mushroomyuan/vpp-backend/dispatch/infrastructure/persistent/postgres"
	dispatchmetrics "github.com/mushroomyuan/vpp-backend/dispatch/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authn/token"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/middleware/grpcauth"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

type dispatchServer struct {
	grpcSrv               *googlegrpc.Server
	httpSrv               *http.Server
	cfg                   *config.Config
	metricsClient         *metrics.Client
	metricsCancel         context.CancelFunc
	gatewayClient         *gatewaygrpc.Client
	eventPublisher        *kafkapub.EventPublisher
	commandResultConsumer *kafkasub.CommandResultConsumer
	timeoutScanner        *command.TimeoutScanner
	authzWiring           *authz.Wiring
}

type preparedServer struct {
	*dispatchServer
}

func createServer(
	appCfg *config.Config,
	dbCfg platformpostgres.Config,
	gatewayCfg gatewaygrpc.Config,
) (*dispatchServer, error) {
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

	// ── authentication (east-west service tokens + northbound user JWT) ──────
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
	dispatchMetrics := dispatchmetrics.New()
	if err := metricsClient.RegisterCollector(dispatchMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register dispatch command metrics: %w", err)
	}

	// Outbound identity for the dispatch→gateway ExecuteCommand call.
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

	gatewayCfg.TokenProvider = tokenSrc

	pg := infrapg.NewPostgres(dbCfg)
	if sqlDB, err := pg.SQLDb(); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: could not obtain sql.DB")
	} else if err := metricsClient.RegisterCollector(
		metrics.NewDBCollector(sqlDB, dbCfg.Driver, "primary"),
	); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: collector registration failed")
	}

	taskInfra := infrapg.NewTaskRepository(pg)
	actionInfra := infrapg.NewActionRepository(pg)
	commandInfra := infrapg.NewCommandRepository(pg)

	taskRepo := adapterpostgres.NewTaskRepositoryPostgres(taskInfra, commandInfra, actionInfra)

	gatewayClient, err := gatewaygrpc.NewClient(gatewayCfg)
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("init gateway gRPC client: %w", err)
	}

	eventPublisher := kafkapub.NewEventPublisher(kafkapub.Config{
		Brokers:                cfg.Kafka.Brokers,
		Topic:                  cfg.Kafka.DispatchTopic,
		AllowAutoTopicCreation: cfg.Kafka.AllowAutoTopicCreation,
	})

	app := application.NewApplication(application.Dependencies{
		TaskRepo:              taskRepo,
		Gateway:               gatewayClient,
		Publisher:             eventPublisher,
		Metrics:               metricsClient,
		CommandMetrics:        dispatchMetrics,
		SubmitTaskLimiter:     cfg.RateLimit.SubmitTask,
		CancelTaskLimiter:     cfg.RateLimit.CancelTask,
		TimeoutScanInterval:   cfg.TimeoutScanInterval,
		DefaultCommandTimeout: cfg.DefaultCommandTimeout,
		DefaultMaxRetries:     cfg.DefaultMaxRetries,
		ExecutionWaitLimit:    cfg.ExecutionWaitLimit,
	})

	commandResultConsumer := kafkasub.NewCommandResultConsumer(
		kafkasub.CommandResultConsumerConfig{
			Brokers:      cfg.Kafka.Brokers,
			Topic:        cfg.Kafka.CommandTopic,
			GroupID:      cfg.Kafka.GroupID,
			RetryBackoff: cfg.Kafka.RetryBackoff,
		},
		app.Commands.HandleCommandResult,
		consumerMetrics,
	)

	var (
		permissionChecker authz.PermissionChecker
		authzWiring       *authz.Wiring
	)
	if cfg.Authz.Enabled {
		wired, err := authz.Wire(cfg.Authz,
			httpgw.AuthzCatalog(cfg.Authz.PolicyOwner, cfg.Authz.ModelID),
			cfg.ServiceName, metricsClient)
		if err != nil {
			metricsCancel()
			_ = gatewayClient.Close()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.Checker
		authzWiring = wired
	}

	dispatchSvc := grpcpkg.NewServer(app)

	// ── northbound user JWT + east-west caller verification ──────────────────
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
			_ = gatewayClient.Close()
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
				_ = gatewayClient.Close()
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
	dispatchpb.RegisterDispatchServiceServer(grpcSrv, dispatchSvc)

	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)
	userAuth := httpgw.AuthMiddleware(httpgw.AuthConfig{
		Mode:     cfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker)
	httpgw.RegisterRoutes(ginEngine, dispatchSvc, userAuth)

	return &dispatchServer{
		grpcSrv:               grpcSrv,
		httpSrv:               &http.Server{Addr: cfg.HTTPAddr, Handler: ginEngine},
		cfg:                   cfg,
		metricsClient:         metricsClient,
		metricsCancel:         metricsCancel,
		gatewayClient:         gatewayClient,
		eventPublisher:        eventPublisher,
		commandResultConsumer: commandResultConsumer,
		timeoutScanner:        app.TimeoutScanner,
		authzWiring:           authzWiring,
	}, nil
}

func (s *dispatchServer) PrepareRun() *preparedServer {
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

	eg.Go(func() error {
		if err := s.timeoutScanner.Run(egCtx); err != nil {
			return fmt.Errorf("timeout scanner: %w", err)
		}
		return nil
	})

	eg.Go(func() error {
		if err := s.commandResultConsumer.Run(egCtx); err != nil {
			return fmt.Errorf("command result consumer: %w", err)
		}
		return nil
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

		s.grpcSrv.GracefulStop()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Error("HTTP graceful shutdown error")
		}
		if err := s.gatewayClient.Close(); err != nil {
			logrus.WithError(err).Warn("gateway gRPC client close error")
		}
		if err := s.eventPublisher.Close(); err != nil {
			logrus.WithError(err).Warn("event publisher close error")
		}
		if err := s.commandResultConsumer.Close(); err != nil {
			logrus.WithError(err).Warn("command result consumer close error")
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
