package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"zamazka/internal/app/qbadapter"
	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
	"zamazka/internal/infra/posterfetch"
	"zamazka/internal/infra/postfs"
	"zamazka/internal/infra/qbittorrent"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/infra/search"
	"zamazka/internal/logger"
	"zamazka/internal/mediaparse"
	"zamazka/internal/syncguard"
	"zamazka/internal/usecase/animeanalysis"
	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/environment"
	"zamazka/internal/usecase/externallookup"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/postactions"
	"zamazka/internal/usecase/processinghistory"
	"zamazka/internal/usecase/redownload"
	"zamazka/internal/usecase/revision"
	"zamazka/internal/usecase/seriesanalysis"
	"zamazka/internal/web"
)

const (
	defaultAppVersion                = "dev"
	animeProcessingShutdownTimeout   = 5 * time.Second
	orphanScannerShutdownTimeout     = 5 * time.Second
	redownloadScannerShutdownTimeout = 5 * time.Second
	startupConnectMaxBudget          = 18 * time.Second
	startupRetryDelay1               = 500 * time.Millisecond
	startupRetryDelay2               = 1 * time.Second
	startupRetryDelay3               = 2 * time.Second
	startupRetryDelay4               = 3 * time.Second
	startupRetryDelay5               = 4 * time.Second
)

type startupRetryPolicy struct {
	delays    []time.Duration
	maxBudget time.Duration
}

func defaultStartupRetryPolicy() startupRetryPolicy {
	return startupRetryPolicy{
		delays: []time.Duration{
			startupRetryDelay1,
			startupRetryDelay2,
			startupRetryDelay3,
			startupRetryDelay4,
			startupRetryDelay5,
		},
		maxBudget: startupConnectMaxBudget,
	}
}

func singleAttemptStartupPolicy() startupRetryPolicy {
	return startupRetryPolicy{}
}

var (
	_ downloads.MutationGuard         = (*syncguard.Guard)(nil)
	_ processinghistory.MutationGuard = (*syncguard.Guard)(nil)
	_ applyprocessing.MutationGuard   = (*syncguard.Guard)(nil)
	_ animeprocessing.MutationGuard   = (*syncguard.Guard)(nil)
	_ postactions.MutationGuard       = (*syncguard.Guard)(nil)
	_ revision.MutationGuard          = (*syncguard.Guard)(nil)
)

// startupConnection is retained for the startup overview without another login.
type startupConnection struct {
	Client  qbtypes.Client
	Failure string
}

func connectQBittorrent(ctx context.Context, cfg *config.QBittorrentConfig, appLog *slog.Logger) startupConnection {
	return connectQBittorrentWithPolicy(ctx, cfg, appLog, defaultStartupRetryPolicy())
}

func connectQBittorrentWithPolicy(
	ctx context.Context,
	cfg *config.QBittorrentConfig,
	appLog *slog.Logger,
	policy startupRetryPolicy,
) startupConnection {
	if ctx.Err() != nil {
		return startupConnection{}
	}
	settings := *cfg // The adapter normalizes its address; keep the caller's settings unchanged.
	client, err := qbittorrent.New(&settings, appLog)
	if err != nil {
		if ctx.Err() != nil {
			return startupConnection{}
		}
		return startupConnection{Failure: startupConnectionFailure(err)}
	}

	budgetCtx := ctx
	if policy.maxBudget > 0 && len(policy.delays) > 0 {
		var cancelBudget context.CancelFunc
		budgetCtx, cancelBudget = context.WithTimeout(ctx, policy.maxBudget)
		defer cancelBudget()
	}

	var lastErr error
	for attempt := 0; attempt <= len(policy.delays); attempt++ {
		loginErr, parentCanceled := attemptStartupLogin(ctx, budgetCtx, client, settings.Timeout)
		if parentCanceled {
			return startupConnection{}
		}
		if loginErr == nil {
			return startupConnection{Client: client}
		}
		lastErr = loginErr
		if !shouldRetryStartupAttempt(budgetCtx, policy, attempt, loginErr) {
			break
		}
		delay := policy.delays[attempt]
		logStartupRetry(appLog, attempt+1, len(policy.delays)+1, loginErr, delay)
		if !waitStartupRetryDelay(ctx, budgetCtx, delay) {
			if ctx.Err() != nil {
				return startupConnection{}
			}
			break
		}
	}
	if ctx.Err() != nil {
		return startupConnection{}
	}
	return startupConnection{Failure: startupConnectionFailure(lastErr)}
}

func attemptStartupLogin(
	parentCtx context.Context,
	budgetCtx context.Context,
	client qbtypes.Client,
	timeout time.Duration,
) (err error, parentCanceled bool) {
	attemptCtx, cancelAttempt := startupLoginContext(budgetCtx, timeout)
	err = client.Login(attemptCtx)
	attemptErr := attemptCtx.Err()
	cancelAttempt()
	// Process shutdown is not a failed connection, even if both deadlines expired.
	if parentCtx.Err() != nil {
		return nil, true
	}
	if attemptErr != nil {
		err = attemptErr
	}
	return err, false
}

func shouldRetryStartupAttempt(budgetCtx context.Context, policy startupRetryPolicy, attempt int, err error) bool {
	if !isRetryableStartupError(err) || attempt >= len(policy.delays) || budgetCtx.Err() != nil {
		return false
	}
	if deadline, ok := budgetCtx.Deadline(); ok && time.Until(deadline) <= policy.delays[attempt] {
		return false
	}
	return true
}

func logStartupRetry(appLog *slog.Logger, attempt, maxAttempts int, err error, delay time.Duration) {
	if appLog == nil {
		return
	}
	appLog.Warn(
		"qBittorrent startup connection attempt failed; retrying",
		"attempt", attempt,
		"max_attempts", maxAttempts,
		"reason", startupConnectionFailure(err),
		"retry_in", delay.String(),
	)
}

func waitStartupRetryDelay(parentCtx, budgetCtx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-parentCtx.Done():
		return false
	case <-budgetCtx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func isRetryableStartupError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var connectionErr *qbtypes.ConnectionError
	if errors.As(err, &connectionErr) {
		return connectionErr.Kind == qbtypes.ConnectionNetwork || connectionErr.Kind == qbtypes.ConnectionTimeout
	}
	return false
}

func startupLoginContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func startupConnectionFailure(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "qBittorrent connection timed out"
	}
	var adapterErr *qbtypes.AdapterError
	if errors.As(err, &adapterErr) {
		return "qBittorrent client creation failed: unsupported API adapter or invalid connection settings"
	}
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return "qBittorrent authentication failed: server rejected login or did not provide a valid session cookie"
	}
	var connectionErr *qbtypes.ConnectionError
	if errors.As(err, &connectionErr) {
		switch connectionErr.Kind {
		case qbtypes.ConnectionNetwork:
			return "qBittorrent network connection failed"
		case qbtypes.ConnectionTLS:
			return "qBittorrent TLS connection failed"
		case qbtypes.ConnectionTimeout:
			return "qBittorrent connection timed out"
		}
	}
	// Never expose an unknown error's text or its underlying transport cause.
	return "qBittorrent connection failed"
}

const cliUsage = `Usage: zamazka [--example-config | --help]

Options:
  --example-config  Print an example configuration to stdout and exit
  -h, --help        Show this help message and exit
`

// Run запускает CLI-обработку аргументов или основной жизненный цикл приложения.
func Run(ctx context.Context, args []string, stdout io.Writer, version string) error {
	if strings.TrimSpace(version) == "" {
		version = defaultAppVersion
	}
	switch len(args) {
	case 0:
		return runWithVersion(ctx, version)
	case 1:
		switch args[0] {
		case "--example-config":
			return config.WriteExample(stdout)
		case "--help", "-h":
			_, err := io.WriteString(stdout, cliUsage)
			return err
		}
	}
	return fmt.Errorf("unexpected arguments\n%s", cliUsage)
}

func runCommand(ctx context.Context, args []string, stdout io.Writer) error {
	return Run(ctx, args, stdout, defaultAppVersion)
}

func run(ctx context.Context) error {
	return runWithVersion(ctx, defaultAppVersion)
}

func runWithVersion(ctx context.Context, version string) error {
	cfg, err := config.Load()
	if err != nil {
		return startupConfigError(err)
	}
	logMgr, err := logger.NewManager(cfg.Logging.Level, cfg.Logging.File, cfg.Logging.ModuleLevels)
	if err != nil {
		return fmt.Errorf("failed to init logger: %w", err)
	}
	defer func() {
		if errClose := logMgr.Close(); errClose != nil {
			fmt.Fprintf(os.Stderr, "fatal error closing logger: %v\n", errClose)
		}
	}()

	appLogger := logMgr.Logger("app")

	appLogger.Info("application starting", "version", version)

	if ctx.Err() != nil {
		appLogger.Info("shutting down gracefully")
		return nil
	}

	// History must be ready before any network attempt or dependent service.
	store, err := db.NewWithContext(ctx, cfg.Data.Dir, logMgr.Logger("db"))
	if err != nil {
		if ctx.Err() != nil {
			appLogger.Info("shutting down gracefully")
			return nil
		}
		appLogger.Error("failed to initialize database", "err", err)
		return fmt.Errorf("failed to initialize database: %w", err)
	}
	appLogger.Info("database initialized successfully")

	defer func() {
		if errClose := store.Close(); errClose != nil {
			appLogger.Error("fatal error closing database", "err", errClose)
		}
	}()

	// Retain the single startup result here for welcome and future consumers;
	// an overview must not perform another login to discover this state.
	connection := connectQBittorrent(ctx, &cfg.QBittorrent, logMgr.Logger("qbittorrent"))
	if ctx.Err() != nil {
		appLogger.Info("shutting down gracefully")
		return nil
	}

	if connection.Failure != "" {
		appLogger.Error("qBittorrent unavailable; continuing without connection", "reason", connection.Failure)
	} else if connection.Client != nil {
		appLogger.Info("qBittorrent authentication successful")
	}

	info := buildWelcomeInfo(version, cfg, connection, "")
	if connection.Client == nil {
		// При неудачном стартовом входе включается режим «Только Обзор»:
		// фоновые задачи, восстановление финализации и остальные сценарии не запускаются.
		return startWebUI(ctx, cfg.Web, web.Dependencies{
			Overview:           info,
			OverviewOnly:       true,
			OverviewOnlyReason: web.OverviewOnlyReasonQBittorrentFailed,
			ExternalLookup:     buildExternalLookupService(cfg, nil, nil, logMgr, appLogger),
			Logger:             logMgr.Logger("web"),
		}, appLogger)
	}

	return runConnected(ctx, cfg, store, connection.Client, &info, version, logMgr, appLogger)
}

func runConnected(
	ctx context.Context,
	cfg *config.Config,
	store *db.Store,
	qbClient qbtypes.Client,
	info *environment.Info,
	version string,
	logMgr *logger.Manager,
	appLogger *slog.Logger,
) error {
	repo := db.NewRepository(store, logMgr.Logger("repository"))
	guard := syncguard.New()
	historyCleaner := historyfs.New()
	mkvChecker := remuxer.NewMKVChecker()

	downloadsSvc := downloads.NewService(
		qbadapter.NewDownloads(qbClient),
		repo,
		downloads.Options{
			Categories: downloads.Categories{
				SeriesPending:  cfg.QBittorrent.CategorySeriesPending,
				SeriesEnriched: cfg.QBittorrent.CategorySeriesEnriched,
				MoviePending:   cfg.QBittorrent.CategoryMoviePending,
				MovieEnriched:  cfg.QBittorrent.CategoryMovieEnriched,
				AnimePending:   cfg.QBittorrent.CategoryAnimePending,
				AnimeEnriched:  cfg.QBittorrent.CategoryAnimeEnriched,
			},
			RemuxTag: cfg.AnimeProcessing.RemuxTag,
		},
	)
	downloadsSvc.SetMutationGuard(guard)
	downloadsSvc.SetScopeCleaner(historyCleaner)
	movieParser := NewMovieParser(cfg)
	seriesParser := NewSeriesParser(cfg)
	animeParser := NewAnimeParser(cfg)

	movieAnalysisSvc := movieanalysis.NewService(
		qbadapter.NewMovieAnalysis(qbClient, cfg.QBittorrent.CategoryMoviePending, cfg.QBittorrent.CategoryMovieEnriched, repo),
		movieParser,
	)
	seriesAnalysisSvc := seriesanalysis.NewService(
		qbadapter.NewSeriesAnalysis(qbClient, cfg.QBittorrent.CategorySeriesPending, cfg.QBittorrent.CategorySeriesEnriched, repo),
		seriesParser,
	)
	animeAnalysisSvc := animeanalysis.NewService(
		qbadapter.NewAnimeAnalysis(qbClient, cfg.QBittorrent.CategoryAnimePending, cfg.QBittorrent.CategoryAnimeEnriched, repo),
		repo,
		mkvChecker,
		animeParser,
		animeanalysis.Options{
			DefaultStrategy:  cfg.AnimeProcessing.Strategy,
			EnrichedCategory: cfg.QBittorrent.CategoryAnimeEnriched,
		},
		logMgr.Logger("animeanalysis"),
	)

	animeProcessingSvc := animeprocessing.NewService(
		ctx,
		qbadapter.NewAnimeProcessing(qbClient),
		repo,
		qbadapter.NewRemuxRunner(remuxer.New(logMgr.Logger("remuxer"))),
		mkvChecker,
		remuxer.NewDiskChecker(),
		animeprocessing.Options{
			PendingCategory:  cfg.QBittorrent.CategoryAnimePending,
			EnrichedCategory: cfg.QBittorrent.CategoryAnimeEnriched,
			DefaultStrategy:  cfg.AnimeProcessing.Strategy,
			RemuxTag:         cfg.AnimeProcessing.RemuxTag,
		},
		logMgr.Logger("animeprocessing"),
	)
	// Wait runs before store.Close() (LIFO defer order) so active remux tasks finish writing status.
	animeProcessingSvc.SetScopeCapturer(historyCleaner)
	animeProcessingSvc.SetScopeCleaner(historyCleaner)
	animeProcessingSvc.SetRemuxStageChecker(qbadapter.NewRemuxStageChecker(historyCleaner, mkvChecker))
	animeProcessingSvc.SetMutationGuard(guard)
	defer waitAnimeProcessing(animeProcessingSvc, animeProcessingShutdownTimeout, appLogger)

	if recoverErr := recoverStartupAnime(ctx, animeProcessingSvc, appLogger); recoverErr != nil {
		return recoverErr
	}
	if ctx.Err() != nil {
		appLogger.Info("shutting down gracefully")
		return nil
	}

	applyProcessingSvc := applyprocessing.NewService(
		qbadapter.NewApply(qbClient),
		repo,
		animeProcessingSvc,
		applyprocessing.Options{
			MoviePendingCategory:   cfg.QBittorrent.CategoryMoviePending,
			MovieEnrichedCategory:  cfg.QBittorrent.CategoryMovieEnriched,
			SeriesPendingCategory:  cfg.QBittorrent.CategorySeriesPending,
			SeriesEnrichedCategory: cfg.QBittorrent.CategorySeriesEnriched,
		},
		logMgr.Logger("applyprocessing"),
	)
	applyProcessingSvc.SetMutationGuard(guard)
	applyProcessingSvc.SetScopeCleaner(historyCleaner)
	applyProcessingSvc.SetLifecycleContext(ctx)

	redownloadSvc := redownload.NewService(
		qbadapter.NewRedownload(qbClient),
		repo,
		qbadapter.NewApplyRedownload(applyProcessingSvc),
		mkvChecker,
		redownload.Parsers{
			Movie:  movieParser,
			Series: seriesParser,
			Anime:  animeParser,
		},
		&redownload.Options{
			Strategy:        cfg.Redownload.Strategy,
			ScanIntervalMin: cfg.Redownload.ScanMin,
			Categories: redownload.Categories{
				SeriesPending:  cfg.QBittorrent.CategorySeriesPending,
				SeriesEnriched: cfg.QBittorrent.CategorySeriesEnriched,
				MoviePending:   cfg.QBittorrent.CategoryMoviePending,
				MovieEnriched:  cfg.QBittorrent.CategoryMovieEnriched,
				AnimePending:   cfg.QBittorrent.CategoryAnimePending,
				AnimeEnriched:  cfg.QBittorrent.CategoryAnimeEnriched,
			},
			RemuxTag:      cfg.AnimeProcessing.RemuxTag,
			ParserVersion: "redownload/v1",
			ConfigVersion: version,
		},
		logMgr.Logger("redownload"),
	)
	downloadsSvc.SetTargetRedownloadChecker(redownloadSvc.IsTargetRedownload)
	// Wait runs before store.Close() (LIFO defer order) so an in-flight redownload scan finishes before DB closes.
	defer waitRedownloadScanner(redownloadSvc, appLogger)
	if cfg.Redownload.Strategy == domain.RedownloadAuto {
		redownloadSvc.StartBackground(ctx)
	}

	historySvc, err := processinghistory.NewService(
		repo,
		qbadapter.NewHistory(qbClient),
		historyCleaner,
		guard,
		logMgr.Logger("processinghistory"),
	)
	if err != nil {
		appLogger.Error("failed to initialize processing history service", "err", err)
		return fmt.Errorf("failed to initialize processing history service: %w", err)
	}

	postActionsSvc, err := postactions.NewService(&postactions.Dependencies{
		Repo:         repo,
		Torrents:     qbadapter.NewPostActions(qbClient),
		Fetcher:      posterfetch.New(),
		Files:        postfs.New(),
		Guard:        guard,
		MovieParser:  movieParser,
		SeriesParser: seriesParser,
		AnimeParser:  animeParser,
		LifecycleCtx: ctx,
		Log:          logMgr.Logger("postactions"),
	})
	if err != nil {
		appLogger.Error("failed to initialize post-actions service", "err", err)
		return fmt.Errorf("failed to initialize post-actions service: %w", err)
	}

	orphanRevisionSvc := revision.NewService(
		repo,
		qbadapter.NewOrphanRevision(qbClient),
		historyCleaner,
		guard,
		cfg.Data.OrphanScanMin,
		logMgr.Logger("revision"),
	)
	// Wait runs before store.Close() (LIFO defer order) so an in-flight orphan scan finishes before DB closes.
	defer waitOrphanScanner(orphanRevisionSvc, appLogger)
	orphanRevisionSvc.StartBackground(ctx)

	externalLookupSvc := buildExternalLookupService(cfg, qbClient, postActionsSvc, logMgr, appLogger)

	return startWebUI(ctx, cfg.Web, web.Dependencies{
		Overview:        *info,
		CategoryPaths:   qbadapter.NewCategoryPaths(qbClient),
		Downloads:       downloadsSvc,
		Redownload:      redownloadSvc,
		MovieAnalysis:   movieAnalysisSvc,
		SeriesAnalysis:  seriesAnalysisSvc,
		AnimeAnalysis:   animeAnalysisSvc,
		AnimeProcessing: animeProcessingSvc,
		ApplyProcessing: applyProcessingSvc,
		History:         historySvc,
		PostActions:     postActionsSvc,
		OrphansService:  orphanRevisionSvc,
		ExternalLookup:  externalLookupSvc,
		Logger:          logMgr.Logger("web"),
	}, appLogger)
}

func recoverStartupAnime(ctx context.Context, svc *animeprocessing.Service, appLogger *slog.Logger) error {
	if _, recErr := svc.RecoverStaleProcessing(ctx); recErr != nil {
		if ctx.Err() != nil {
			appLogger.Info("shutting down gracefully")
			return nil
		}
		appLogger.Error("failed to recover stale anime processing", "err", recErr)
		return fmt.Errorf("failed to recover stale anime processing: %w", recErr)
	}
	if _, finErr := svc.RecoverRemuxFinalizations(ctx); finErr != nil {
		if ctx.Err() != nil {
			appLogger.Info("shutting down gracefully")
			return nil
		}
		appLogger.Error("failed to recover remux finalizations", "err", finErr)
		return fmt.Errorf("failed to recover remux finalizations: %w", finErr)
	}
	return nil
}

//nolint:gocritic // hugeParam: Dependencies передаётся один раз при старте веб-сервера
func startWebUI(ctx context.Context, cfg config.WebConfig, deps web.Dependencies, appLogger *slog.Logger) error {
	if err := runWebServer(ctx, cfg, deps, appLogger); err != nil {
		appLogger.Error("web UI server error", "err", err)
		return err
	}
	return nil
}

func waitAnimeProcessing(svc interface{ Wait() }, timeout time.Duration, appLogger *slog.Logger) {
	waitWithTimeout(svc, timeout, "timed out waiting for background anime processing tasks to stop", appLogger)
}

func waitOrphanScanner(svc interface{ Wait() }, appLogger *slog.Logger) {
	waitWithTimeout(svc, orphanScannerShutdownTimeout, "timed out waiting for background orphan scanner to stop", appLogger)
}

func waitRedownloadScanner(svc interface{ Wait() }, appLogger *slog.Logger) {
	waitWithTimeout(svc, redownloadScannerShutdownTimeout, "timed out waiting for background redownload scanner to stop", appLogger)
}

func waitWithTimeout(svc interface{ Wait() }, timeout time.Duration, timeoutMsg string, appLogger *slog.Logger) {
	if svc == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		svc.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		appLogger.Warn(timeoutMsg, "timeout", timeout)
	}
}

func mapParseStrategies(raw []config.Strategy) []mediaparse.ParseStrategy {
	strategies := make([]mediaparse.ParseStrategy, 0, len(raw))
	for _, st := range raw {
		strategies = append(strategies, mediaparse.ParseStrategy{
			Name:          st.Name,
			FolderPattern: st.FolderPattern,
			FilePattern:   st.FilePattern,
		})
	}
	return strategies
}

func mapMediaExtensions(ext config.ExtensionConfig) mediaparse.MediaExtensions {
	return mediaparse.MediaExtensions{
		Video:     ext.Extensions.Video,
		Audio:     ext.Extensions.Audio,
		Subtitles: ext.Extensions.Subtitles,
	}
}

// NewMovieParser создаёт парсер фильмов по конфигурации приложения.
func NewMovieParser(cfg *config.Config) *mediaparse.MovieParser {
	return mediaparse.NewMovieParser(
		mapParseStrategies(cfg.Kino.Strategies),
		mapMediaExtensions(cfg.Extensions),
	)
}

// NewSeriesParser создаёт парсер сериалов по конфигурации приложения.
func NewSeriesParser(cfg *config.Config) *mediaparse.SeriesParser {
	return mediaparse.NewSeriesParser(
		mapParseStrategies(cfg.Serial.Strategies),
		mapMediaExtensions(cfg.Extensions),
	)
}

func animeExtrasFromConfig(cfg *config.Config) mediaparse.AnimeExtrasRules {
	if cfg.Anime.HasExtras {
		return mediaparse.AnimeExtrasRules{
			Directories: cfg.Anime.Extras.Directories,
			Markers:     cfg.Anime.Extras.Markers,
		}
	}
	return mediaparse.DefaultAnimeExtrasRules()
}

// NewAnimeParser создаёт парсер аниме по конфигурации приложения.
func NewAnimeParser(cfg *config.Config) *mediaparse.AnimeParser {
	return mediaparse.NewAnimeParser(
		mapParseStrategies(cfg.Anime.Strategies),
		mapMediaExtensions(cfg.Extensions),
		animeExtrasFromConfig(cfg),
	)
}

func buildExternalLookupService(
	cfg *config.Config,
	qbClient qbtypes.Client,
	postActionsSvc *postactions.Service,
	logMgr *logger.Manager,
	appLogger *slog.Logger,
) *externallookup.Service {
	state := domain.ExternalLookupConfigState{
		Status:          cfg.ExternalLookup.Status,
		MisconfigReason: cfg.ExternalLookup.MisconfigReason,
		Provider:        cfg.ExternalLookup.Provider,
		Language:        cfg.ExternalLookup.Language,
	}
	if state.Status == "" {
		if cfg.ExternalLookup.Enabled {
			state.Status = domain.ExternalLookupReady
		} else {
			state.Status = domain.ExternalLookupDisabled
		}
	}
	if strings.TrimSpace(cfg.ExternalLookup.Endpoint) != "" {
		state.DisplayEndpoint = environment.FormatDisplayAddress(cfg.ExternalLookup.Endpoint)
	}
	if state.Status == domain.ExternalLookupDisabled {
		state.MisconfigReason = domain.ExternalLookupMisconfigNone
		state.Provider = ""
		state.DisplayEndpoint = ""
		state.Language = ""
	}

	var provider externallookup.Provider
	if state.Status == domain.ExternalLookupReady {
		client, err := search.NewOpenSERPClient(
			cfg.ExternalLookup.Provider,
			cfg.ExternalLookup.Endpoint,
			cfg.ExternalLookup.Language,
			cfg.ExternalLookup.Timeout,
			logMgr.Logger("search"),
		)
		if err != nil {
			if appLogger != nil {
				appLogger.Warn("external lookup disabled due to invalid client configuration", "err", err)
			}
			state.Status = domain.ExternalLookupMisconfigured
			if state.MisconfigReason == domain.ExternalLookupMisconfigNone {
				state.MisconfigReason = domain.ExternalLookupMisconfigInvalidEndpoint
			}
		} else {
			provider = client
		}
	}

	var torrents externallookup.TorrentLookupReader
	if qbClient != nil {
		torrents = qbadapter.NewExternalLookup(qbClient)
	}
	var postActions externallookup.PostActionLookupReader
	if postActionsSvc != nil {
		postActions = qbadapter.NewPostActionLookup(postActionsSvc)
	}
	extras := animeExtrasFromConfig(cfg)

	return externallookup.NewService(
		state,
		provider,
		torrents,
		postActions,
		mapMediaExtensions(cfg.Extensions),
		&extras,
		logMgr.Logger("externallookup"),
	)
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
	case config.IsEnvSource(loadErr.Source):
		hint = "; correct or unset the environment variable"
	case loadErr.Source != "" && loadErr.Source != config.EmbeddedSource:
		switch loadErr.Stage {
		case config.StageParse, config.StageDecode, config.StageValidate:
			hint = "; update the configuration file manually; see: zamazka --example-config"
		}
	}
	return fmt.Errorf("error loading config: %w%s", err, hint)
}
