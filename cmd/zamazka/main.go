package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/qbittorrent"
	"zamazka/internal/logger"
)

var appVersion string = "dev"

func main() {
	if err := runCommand(os.Args[1:], os.Stdout); err != nil {
		log.Printf("Application failed: %v", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return startupConfigError(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("runnig zamazka version: %s", appVersion)

	log.Printf("DATA_DIR: %s", cfg.Data.Dir)
	log.Printf("WEB_PORT: %d", cfg.Web.Port)
	log.Printf("QBIT_ADDRESS: %s", cfg.QBittorrent.Address)

	logCloser, err := logger.Init(cfg.Logging.Level, cfg.Logging.File, cfg.Logging.ModuleLevels)
	if err != nil {
		return fmt.Errorf("failed to init logger: %w", err)
	}
	defer func() {
		if errClose := logCloser.Close(); errClose != nil {
			fmt.Fprintf(os.Stderr, "fatal error closing logger: %v\n", errClose)
		}
	}()

	appLogger := logger.New("app")

	appLogger.Info("application starting", "version", appVersion)

	// Инициализация БД
	store, err := db.New(cfg.Data.Dir, logger.New("db"))
	if err != nil {
		return fmt.Errorf("failed to initialize database: %w", err)
	}
	appLogger.Info("database initialized successfully")

	defer func() {
		if errClose := store.Close(); errClose != nil {
			appLogger.Error("fatal error closing database", "err", errClose)
		}
	}()

	// Инициализация qBittorrent
	qbClient, err := qbittorrent.New(&cfg.QBittorrent, logger.New("qbittorrent"))
	if err != nil {
		return fmt.Errorf("warning: qBittorrent client not initialized: %w", err)
	}
	if err := qbClient.Login(ctx); err != nil {
		return fmt.Errorf("warning: qBittorrent authentication failed: %w", err)
	}
	appLogger.Info("qBittorrent authentication successful")

	appLogger.Info("application ready")

	// Ожидание завершения контекста
	<-ctx.Done()
	appLogger.Info("shutting down gracefully")

	return nil
}

func runCommand(args []string, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "--example-config" {
		return config.WriteExample(stdout)
	}
	return run()
}

func startupConfigError(err error) error {
	var loadErr *config.LoadError
	if !errors.As(err, &loadErr) {
		return fmt.Errorf("error loading config: %w", err)
	}

	hint := ""
	switch {
	case loadErr.Stage == config.StageRead:
		hint = "; check the configuration path and access permissions"
	case loadErr.Source == "WEB_PORT":
		hint = "; correct or unset the environment variable"
	case loadErr.Source != "" && loadErr.Source != config.EmbeddedSource:
		switch loadErr.Stage {
		case config.StageParse, config.StageDecode, config.StageValidate:
			hint = "; update the configuration file manually; see: zamazka --example-config"
		}
	}
	return fmt.Errorf("error loading config: %w%s", err, hint)
}
