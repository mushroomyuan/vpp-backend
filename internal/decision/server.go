package decision

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"

	grpcpkg "github.com/mushroomyuan/vpp-backend/decision/adapter/inbound/grpc"
	httpgw "github.com/mushroomyuan/vpp-backend/decision/adapter/inbound/http"
	approvalstub "github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/approval_stub"
	dispatchgrpc "github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/dispatch_grpc"
	policyrepo "github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/postgres"
	resourcegrpc "github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/resource_grpc"
	telemetrygrpc "github.com/mushroomyuan/vpp-backend/decision/adapter/outbound/telemetry_grpc"
	"github.com/mushroomyuan/vpp-backend/decision/application"
	"github.com/mushroomyuan/vpp-backend/decision/application/command"
	"github.com/mushroomyuan/vpp-backend/decision/config"
	"github.com/mushroomyuan/vpp-backend/decision/domain/allocation"
	dctx "github.com/mushroomyuan/vpp-backend/decision/domain/context"
	"github.com/mushroomyuan/vpp-backend/decision/domain/evaluation"
	"github.com/mushroomyuan/vpp-backend/decision/domain/planning"
	decisionmetrics "github.com/mushroomyuan/vpp-backend/decision/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authn/token"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	"github.com/mushroomyuan/vpp-backend/platform/idgen"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

type decisionServer struct {
	httpSrv       *http.Server
	cfg           *config.Config
	metricsClient *metrics.Client
	metricsCancel context.CancelFunc
	gatewayCancel context.CancelFunc
	telemetry     *telemetrygrpc.Client
	resource      *resourcegrpc.Client
	dispatch      *dispatchgrpc.Client
	authzWiring   *authz.Wiring
	decisionLoop  *command.DecisionLoop
	executionLoop *command.PlanExecutionLoop
}

type preparedServer struct {
	*decisionServer
}

var (
	_ command.CycleObserver = (*decisionmetrics.Metrics)(nil)
	_ dctx.ResolveObserver  = (*decisionmetrics.Metrics)(nil)
)

func createServer(appCfg *config.Config) (*decisionServer, error) {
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

	// ── authentication (service-side user JWT verification) ──────────────────
	authnMetrics := authn.NewMetrics(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(authnMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register authn metrics: %w", err)
	}

	var userVerifier *jwt.Verifier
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
	}

	// East-west identity: one cached client_credentials source shared by the
	// resource / telemetry / dispatch clients below.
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

	pg := platformpostgres.NewPostgres(postgresConfig(cfg.Database))
	if sqlDB, err := pg.SQLDb(); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: could not obtain sql.DB")
	} else if err := metricsClient.RegisterCollector(metrics.NewDBCollector(sqlDB, cfg.Database.Driver, "primary")); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: collector registration failed")
	}

	telClient, err := telemetrygrpc.NewClient(telemetrygrpc.Config{
		Addr:          cfg.Telemetry.Addr,
		TokenProvider: tokenSrc,
		Timeout:       cfg.Telemetry.Timeout,
		Breaker:       cfg.Telemetry.Breaker,
	})
	if err != nil {
		metricsCancel()
		return nil, fmt.Errorf("init telemetry gRPC client: %w", err)
	}
	resClient, err := resourcegrpc.NewClient(resourcegrpc.Config{
		Addr:          cfg.Resource.Addr,
		TokenProvider: tokenSrc,
		Timeout:       cfg.Resource.Timeout,
		Breaker:       cfg.Resource.Breaker,
	})
	if err != nil {
		metricsCancel()
		_ = telClient.Close()
		return nil, fmt.Errorf("init resource gRPC client: %w", err)
	}
	disClient, err := dispatchgrpc.NewClient(dispatchgrpc.Config{
		Addr:          cfg.Dispatch.Addr,
		TokenProvider: tokenSrc,
		Timeout:       cfg.Dispatch.Timeout,
		Breaker:       cfg.Dispatch.Breaker,
	})
	if err != nil {
		metricsCancel()
		_ = telClient.Close()
		_ = resClient.Close()
		return nil, fmt.Errorf("init dispatch gRPC client: %w", err)
	}

	policies := policyrepo.NewPolicyRepository(pg)
	plans := policyrepo.NewPlanRepository(pg)
	cooldown := policyrepo.NewCooldownStore(pg)
	planner := planning.NewImmediatePlanner(allocation.NewHeuristicAllocator(), idgen.Must)
	submit := command.NewSubmitObjectiveHandler(planner, plans, approvalstub.New(), metricsClient)
	evaluators := evaluation.NewRegistry(
		evaluation.NewSOCEvaluator(cooldown, cfg.DefaultCooldown, idgen.Must),
	)
	app := application.New(application.Dependencies{
		Policies:   policies,
		Resource:   resClient,
		Evaluators: evaluators,
		Metrics:    metricsClient,
	})
	decisionSvc := grpcpkg.NewServer(app)

	obs := decisionmetrics.New()
	if err := metricsClient.RegisterCollector(obs.Collector()); err != nil {
		metricsCancel()
		_ = telClient.Close()
		_ = resClient.Close()
		_ = disClient.Close()
		return nil, fmt.Errorf("register decision metrics: %w", err)
	}
	cycle := command.NewRunDecisionCycle(command.CycleDependencies{
		Policies: policies,
		Resolver: dctx.NewCachingScopeResolver(dctx.CachingResolverConfig{
			Resource: resClient,
			TTL:      cfg.ScopeCacheTTL,
			MaxAge:   cfg.ScopeCacheMaxAge,
			Observer: obs,
		}),
		Collector:       dctx.NewSnapshotCollector(telClient),
		Evaluators:      evaluators,
		Submit:          submit,
		Observer:        obs,
		StaleAge:        cfg.TelemetryStaleAge,
		Window:          cfg.DecisionInterval,
		DefaultCooldown: cfg.DefaultCooldown,
	})
	decisionLoop := command.NewDecisionLoop(cycle, cfg.DecisionInterval)
	executionLoop := command.NewPlanExecutionLoop(command.ExecutionDependencies{
		Plans:      plans,
		Resource:   resClient,
		Dispatch:   disClient,
		Lease:      cfg.ExecutionLease,
		RetryAfter: cfg.ExecutionRetryAfter,
		Interval:   cfg.ExecutionPollInterval,
		WorkerID:   idgen.Must(),
	})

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
			_ = telClient.Close()
			_ = resClient.Close()
			_ = disClient.Close()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.Checker
		authzWiring = wired
	}

	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)
	ginEngine.Use(httpgw.AuthMiddleware(httpgw.AuthConfig{
		Mode:     cfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker))

	gwCtx, gwCancel := context.WithCancel(context.Background())
	if err := httpgw.Mount(gwCtx, ginEngine, decisionSvc); err != nil {
		gwCancel()
		metricsCancel()
		_ = telClient.Close()
		_ = resClient.Close()
		_ = disClient.Close()
		return nil, fmt.Errorf("mount grpc-gateway: %w", err)
	}

	return &decisionServer{
		httpSrv:       &http.Server{Addr: cfg.HTTPAddr, Handler: ginEngine},
		cfg:           cfg,
		metricsClient: metricsClient,
		metricsCancel: metricsCancel,
		gatewayCancel: gwCancel,
		telemetry:     telClient,
		resource:      resClient,
		dispatch:      disClient,
		authzWiring:   authzWiring,
		decisionLoop:  decisionLoop,
		executionLoop: executionLoop,
	}, nil
}

func postgresConfig(c config.DatabaseConfig) platformpostgres.Config {
	params := make(map[string]string, len(c.Params))
	for k, v := range c.Params {
		params[k] = v
	}
	return platformpostgres.Config{
		Driver:                 c.Driver,
		Host:                   c.Host,
		Port:                   c.Port,
		User:                   c.User,
		Password:               c.Password,
		DBName:                 c.DBName,
		Params:                 params,
		DSN:                    c.DSN,
		MaxOpenConns:           c.MaxOpenConns,
		MaxIdleConns:           c.MaxIdleConns,
		ConnMaxLifetimeSeconds: c.ConnMaxLifetimeSeconds,
		ConnMaxIdleTimeSeconds: c.ConnMaxIdleTimeSeconds,
	}
}

func (s *decisionServer) PrepareRun() *preparedServer {
	return &preparedServer{s}
}

func (s *preparedServer) Run() error {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	eg, egCtx := errgroup.WithContext(rootCtx)

	eg.Go(func() error {
		logrus.Infof("decision loop interval %s; execution poll %s", s.cfg.DecisionInterval, s.cfg.ExecutionPollInterval)
		return s.decisionLoop.Run(egCtx)
	})

	eg.Go(func() error {
		return s.executionLoop.Run(egCtx)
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

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
			logrus.WithError(err).Error("HTTP graceful shutdown error")
		}
		s.shutdownClients()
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

func (s *decisionServer) shutdownClients() {
	if s.gatewayCancel != nil {
		s.gatewayCancel()
	}
	s.closeClients()
	if s.metricsCancel != nil {
		s.metricsCancel()
	}
}

func (s *decisionServer) closeClients() {
	if s.telemetry != nil {
		if err := s.telemetry.Close(); err != nil {
			logrus.WithError(err).Warn("telemetry gRPC client close error")
		}
	}
	if s.resource != nil {
		if err := s.resource.Close(); err != nil {
			logrus.WithError(err).Warn("resource gRPC client close error")
		}
	}
	if s.dispatch != nil {
		if err := s.dispatch.Close(); err != nil {
			logrus.WithError(err).Warn("dispatch gRPC client close error")
		}
	}
}
