package alarm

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

	httppkg "github.com/mushroomyuan/vpp-backend/alarm/adapter/inbound/http"
	kafkasub "github.com/mushroomyuan/vpp-backend/alarm/adapter/inbound/kafka"
	"github.com/mushroomyuan/vpp-backend/alarm/adapter/outbound/notify"
	adapterpostgres "github.com/mushroomyuan/vpp-backend/alarm/adapter/outbound/postgres"
	"github.com/mushroomyuan/vpp-backend/alarm/application"
	"github.com/mushroomyuan/vpp-backend/alarm/config"
	alarmmetrics "github.com/mushroomyuan/vpp-backend/alarm/metrics"
	"github.com/mushroomyuan/vpp-backend/platform/authn"
	"github.com/mushroomyuan/vpp-backend/platform/authn/jwt"
	"github.com/mushroomyuan/vpp-backend/platform/authz"
	platkafka "github.com/mushroomyuan/vpp-backend/platform/kafka"
	"github.com/mushroomyuan/vpp-backend/platform/metrics"
	platformpostgres "github.com/mushroomyuan/vpp-backend/platform/postgres"
	platformserver "github.com/mushroomyuan/vpp-backend/platform/server"
)

type alarmServer struct {
	httpSrv          *http.Server
	cfg              *config.Config
	metricsClient    *metrics.Client
	metricsCancel    context.CancelFunc
	dispatchConsumer *kafkasub.DispatchConsumer
	soeConsumer      *kafkasub.SOEConsumer
	authzWiring      *authz.Wiring
}

type preparedServer struct {
	*alarmServer
}

func createServer(appCfg *config.Config, dbCfg platformpostgres.Config) (*alarmServer, error) {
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

	pg := platformpostgres.NewPostgres(dbCfg)
	if sqlDB, err := pg.SQLDb(); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: could not obtain sql.DB")
	} else if err := metricsClient.RegisterCollector(
		metrics.NewDBCollector(sqlDB, dbCfg.Driver, "primary"),
	); err != nil {
		logrus.WithError(err).Warn("skipping DB metrics: collector registration failed")
	}

	alarmObs := alarmmetrics.New()
	if err := metricsClient.RegisterCollector(alarmObs.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register alarm metrics: %w", err)
	}

	kafkaMetrics := platkafka.NewMetrics(cfg.ServiceName)
	if err := metricsClient.RegisterCollector(kafkaMetrics.Collector()); err != nil {
		metricsCancel()
		return nil, fmt.Errorf("register kafka consumer metrics: %w", err)
	}

	repo := adapterpostgres.NewAlarmRepository(pg)
	app := application.NewApplication(application.Dependencies{
		Repo:     repo,
		Notifier: notify.NewLogNotifier(),
		Rules:    &cfg.Rules,
		Metrics:  metricsClient,
		Observer: alarmObs,
	})

	if err := app.CalibrateOpenAlarms(context.Background()); err != nil {
		metricsCancel()
		return nil, err
	}

	dispatchConsumer := kafkasub.NewDispatchConsumer(kafkasub.DispatchConsumerConfig{
		Brokers:      cfg.Kafka.Brokers,
		Topic:        cfg.Kafka.DispatchTopic,
		GroupID:      cfg.Kafka.DispatchGroupID,
		RetryBackoff: cfg.Kafka.RetryBackoff,
	}, app.Commands.IngestEvent, alarmObs, kafkaMetrics)

	soeConsumer := kafkasub.NewSOEConsumer(kafkasub.SOEConsumerConfig{
		Brokers:      cfg.Kafka.Brokers,
		Topic:        cfg.Kafka.SOETopic,
		GroupID:      cfg.Kafka.SOEGroupID,
		RetryBackoff: cfg.Kafka.RetryBackoff,
	}, app.Commands.IngestEvent, alarmObs, kafkaMetrics)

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
			_ = dispatchConsumer.Close()
			_ = soeConsumer.Close()
			return nil, fmt.Errorf("wire authz: %w", err)
		}
		permissionChecker = wired.Checker
		authzWiring = wired
	}

	logger := logrus.NewEntry(logrus.StandardLogger())
	ginEngine := platformserver.NewGinEngine(cfg.ServiceName, logger)
	authMW := httppkg.AuthMiddleware(httppkg.AuthConfig{
		Mode:     cfg.Authn.Mode,
		Verifier: userVerifier,
	}, permissionChecker)
	httppkg.RegisterRoutes(ginEngine, app, authMW)

	httpSrv := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: ginEngine,
	}

	return &alarmServer{
		httpSrv:          httpSrv,
		cfg:              cfg,
		metricsClient:    metricsClient,
		metricsCancel:    metricsCancel,
		dispatchConsumer: dispatchConsumer,
		soeConsumer:      soeConsumer,
		authzWiring:      authzWiring,
	}, nil
}

func (s *alarmServer) PrepareRun() *preparedServer {
	return &preparedServer{s}
}

func (s *preparedServer) Run() error {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	eg, egCtx := errgroup.WithContext(rootCtx)

	eg.Go(func() error {
		logrus.Infof("HTTP server listening on %s", s.cfg.HTTPAddr)
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP server: %w", err)
		}
		return nil
	})

	eg.Go(func() error {
		if err := s.dispatchConsumer.Run(egCtx); err != nil {
			return fmt.Errorf("dispatch consumer: %w", err)
		}
		return nil
	})

	eg.Go(func() error {
		if err := s.soeConsumer.Run(egCtx); err != nil {
			return fmt.Errorf("soe consumer: %w", err)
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
		if err := s.dispatchConsumer.Close(); err != nil {
			logrus.WithError(err).Warn("dispatch consumer close error")
		}
		if err := s.soeConsumer.Close(); err != nil {
			logrus.WithError(err).Warn("soe consumer close error")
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
