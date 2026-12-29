package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	"zamazka/internal/web"
)

const (
	webListenHost        = domain.DefaultWebHost
	minWebPort           = 1
	maxWebPort           = 65535
	webReadHeaderTimeout = 5 * time.Second
	webReadTimeout       = 15 * time.Second
	webIdleTimeout       = 60 * time.Second
	webShutdownTimeout   = 5 * time.Second
)

//nolint:gocritic // hugeParam: Dependencies передаётся один раз при старте веб-сервера
func runWebServer(ctx context.Context, cfg config.WebConfig, deps web.Dependencies, appLogger *slog.Logger) error {
	if ctx.Err() != nil {
		appLogger.Info("shutting down gracefully")
		return nil
	}
	if cfg.Port < minWebPort || cfg.Port > maxWebPort {
		return fmt.Errorf("failed to start web UI: invalid port %d (must be between %d and %d)", cfg.Port, minWebPort, maxWebPort)
	}

	webLogger := deps.Logger
	if webLogger == nil {
		webLogger = slog.Default()
		deps.Logger = webLogger
	}
	handler, err := web.NewHandler(cfg.BasePath, deps)
	if err != nil {
		return fmt.Errorf("failed to start web UI: %w", err)
	}

	if ctx.Err() != nil {
		appLogger.Info("shutting down gracefully")
		return nil
	}

	normalizedHost, err := domain.NormalizeWebHost(cfg.Host)
	if err != nil {
		return fmt.Errorf("failed to start web UI: invalid host: %w", err)
	}
	addr := domain.WebListenAddr(normalizedHost, cfg.Port)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			appLogger.Info("shutting down gracefully")
			return nil
		}
		return fmt.Errorf("failed to start web UI on %s: %w", addr, err)
	}

	return serveWebServer(ctx, ln, cfg.BasePath, handler, appLogger, webLogger, webShutdownTimeout)
}

func serveWebServer(
	ctx context.Context,
	ln net.Listener,
	basePath string,
	handler http.Handler,
	appLogger, webLogger *slog.Logger,
	shutdownTimeout time.Duration,
) error {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: webReadHeaderTimeout,
		ReadTimeout:       webReadTimeout,
		IdleTimeout:       webIdleTimeout,
		ErrorLog:          slog.NewLogLogger(webLogger.Handler(), slog.LevelError),
	}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- srv.Serve(ln)
	}()

	appLogger.Info("application ready", "listen_addr", ln.Addr().String(), "base_path", basePath)

	select {
	case err := <-serveErrCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("web UI server failed: %w", err)
	case <-ctx.Done():
		appLogger.Info("shutting down gracefully")
		return shutdownWebServer(srv, shutdownTimeout, webLogger, serveErrCh)
	}
}

func shutdownWebServer(srv *http.Server, timeout time.Duration, webLogger *slog.Logger, serveErrCh <-chan error) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		webLogger.Warn("web UI graceful shutdown timed out; closing active connections", "err", err)
		if closeErr := srv.Close(); closeErr != nil {
			<-serveErrCh
			return fmt.Errorf("close web UI server: %w", closeErr)
		}
	}

	serveErr := <-serveErrCh
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("web UI server failed: %w", serveErr)
	}
	return nil
}
