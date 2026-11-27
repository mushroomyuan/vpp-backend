package resource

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

	"github.com/mushroomyuan/vpp-backend/platform/authz"
)

// ─── lifecycle ────────────────────────────────────────────────────────────────

// PrepareRun returns a preparedServer. Add pre-flight checks (DB ping,
// readiness probe registration) here before calling Run.
func (s *resourceServer) PrepareRun() *preparedServer {
	return &preparedServer{s}
}

// Run starts all servers and blocks until a shutdown signal or a fatal server
// error, then performs an ordered graceful shutdown.
//
// Supervision model: gRPC, HTTP, and the metrics error watcher all run inside
// an errgroup. Any component returning a non-nil error — or a SIGINT/SIGTERM —
// cancels the shared context and triggers the shutdown coordinator.
//
// Shutdown order (so metrics stays live the longest):
//  1. Stop accepting new traffic  — gRPC GracefulStop + HTTP Shutdown
//  2. Drain background workers    — workerCancel stops claiming new work,
//     the in-flight import job gets up to WorkerConfig.ShutdownGrace to
//     finish before it is interrupted (stuck-job reclaim covers the rest)
//  3. Flush + close Kafka publisher
//  4. Stop metrics server         — metricsCancel
func (s *preparedServer) Run() error {
	// rootCtx is the single lifecycle context; cancelling it cascades to
	// workerCtx and the errgroup context simultaneously.
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	workerCtx, workerCancel := context.WithCancel(rootCtx)
	defer workerCancel()

	eg, egCtx := errgroup.WithContext(rootCtx)

	if err := s.startGRPCServer(eg); err != nil {
		return err
	}
	s.startHTTPServer(eg)
	s.startMetricsWatcher(eg, egCtx)
	s.startSignalWatcher(eg, egCtx, rootCancel)
	workerDone, relayDone := s.startWorkers(workerCtx)
	s.startAuthzSync(eg, egCtx)

	// ── Shutdown coordinator ──────────────────────────────────────────────────
	// Fires as soon as egCtx is cancelled (signal or any server error).
	// Runs concurrently with eg.Wait() so that the goroutines above can return.
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-egCtx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		s.stopTraffic(shutdownCtx)
		s.drainWorkers(shutdownCtx, workerCancel, workerDone, relayDone)
		s.closeEventPublisher()
		s.stopMetrics()
	}()

	// Wait for all supervised goroutines to exit.
	if err := eg.Wait(); err != nil {
		logrus.WithError(err).Error("server stopped with error")
		<-shutdownDone
		return err
	}

	<-shutdownDone
	logrus.Info("server exited cleanly")
	return nil
}

// ─── startup ──────────────────────────────────────────────────────────────────

func (s *preparedServer) startGRPCServer(eg *errgroup.Group) error {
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
	return nil
}

func (s *preparedServer) startHTTPServer(eg *errgroup.Group) {
	eg.Go(func() error {
		logrus.Infof("HTTP server listening on %s", s.cfg.HTTPAddr)
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP server: %w", err)
		}
		return nil
	})
}

// startMetricsWatcher is not the metrics server itself (that one is started in
// createServer with its own context). It only propagates a real metrics server
// error into the errgroup so it triggers the same shutdown path as a signal.
func (s *preparedServer) startMetricsWatcher(eg *errgroup.Group, egCtx context.Context) {
	eg.Go(func() error {
		select {
		case err := <-s.metricsClient.Errors():
			return fmt.Errorf("metrics server: %w", err)
		case <-egCtx.Done():
			return nil
		}
	})
}

// startSignalWatcher cancels rootCtx (and therefore egCtx) on SIGINT/SIGTERM,
// which wakes the shutdown coordinator in Run.
func (s *preparedServer) startSignalWatcher(eg *errgroup.Group, egCtx context.Context, rootCancel context.CancelFunc) {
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
}

// startWorkers launches the background workers (import worker + transactional
// outbox relay). They are deliberately not in the errgroup: their transient
// errors must not kill the process, and their shutdown is a multi-step drain
// orchestrated by the coordinator. The returned channels close when each
// worker goroutine has fully exited.
func (s *preparedServer) startWorkers(workerCtx context.Context) (workerDone, relayDone <-chan struct{}) {
	wd := make(chan struct{})
	go func() {
		defer close(wd)
		s.app.Workers.ImportWorker.Start(workerCtx)
	}()
	rd := make(chan struct{})
	if s.app.Workers.OutboxRelay != nil {
		go func() {
			defer close(rd)
			s.app.Workers.OutboxRelay.Start(workerCtx)
		}()
	} else {
		close(rd)
	}
	return wd, rd
}

// startAuthzSync registers the permission catalog (C9) and runs the Casdoor
// policy syncer (B1 pull). Optional: no-op when authz is not wired.
func (s *preparedServer) startAuthzSync(eg *errgroup.Group, egCtx context.Context) {
	if s.authzSyncer == nil && !(s.authzRegisterCatalog && s.authzAdmin != nil) {
		return
	}
	eg.Go(func() error {
		if s.authzRegisterCatalog && s.authzAdmin != nil {
			res, err := authz.RegisterCatalog(egCtx, s.authzAdmin, s.authzCatalog)
			if err != nil {
				logrus.WithError(err).Warn("authz catalog register failed (continuing with sync)")
			} else {
				logrus.Infof("authz catalog registered: added=%d updated=%d skipped=%d",
					res.Added, res.Updated, res.Skipped)
			}
		}
		if s.authzSyncer == nil {
			return nil
		}
		if err := s.authzSyncer.Run(egCtx); err != nil && !errors.Is(err, context.Canceled) {
			logrus.WithError(err).Warn("authz syncer stopped")
		}
		return nil
	})
}

// ─── shutdown steps (invoked by the coordinator in Run, strictly in order) ───

// stopTraffic stops accepting new requests first: gRPC graceful stop, then
// HTTP shutdown bounded by the shutdown deadline.
func (s *preparedServer) stopTraffic(shutdownCtx context.Context) {
	s.grpcSrv.GracefulStop()
	if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
		logrus.WithError(err).Error("HTTP graceful shutdown error")
	}
}

// drainWorkers stops the background workers after traffic has drained.
// Cancelling workerCtx only stops claiming new work; the ImportWorker's
// in-flight job runs on a detached context and is given up to ShutdownGrace
// to finish. Past that (or if the overall shutdown deadline hits first) the
// job is interrupted and left for the stuck-job reclaim after restart.
func (s *preparedServer) drainWorkers(shutdownCtx context.Context, workerCancel context.CancelFunc, workerDone, relayDone <-chan struct{}) {
	workerCancel()
	select {
	case <-workerDone:
		logrus.Info("import worker drained")
	case <-time.After(s.app.Workers.ImportWorker.ShutdownGrace()):
		logrus.Warn("import worker shutdown grace expired — interrupting in-flight job")
		s.app.Workers.ImportWorker.Interrupt()
	case <-shutdownCtx.Done():
		logrus.Warn("shutdown deadline reached — interrupting in-flight job")
		s.app.Workers.ImportWorker.Interrupt()
	}
	// After Interrupt the executor's in-flight DB call fails fast; bound the
	// final wait so a context-ignoring executor cannot block exit.
	select {
	case <-workerDone:
	case <-time.After(5 * time.Second):
		logrus.Error("import worker did not exit after interrupt — proceeding with shutdown")
	}
	// The relay stops promptly on ctx cancel; wait for it so it cannot publish
	// into a Kafka writer that is already closed by closeEventPublisher.
	<-relayDone
}

// closeEventPublisher flushes buffered Kafka messages and closes the writer.
func (s *preparedServer) closeEventPublisher() {
	if err := s.eventPublisher.Close(); err != nil {
		logrus.WithError(err).Warn("event publisher close error")
	}
}

// stopMetrics stops the metrics server last, so /metrics stays scrapeable
// for the whole drain.
func (s *preparedServer) stopMetrics() {
	s.metricsCancel()
}
