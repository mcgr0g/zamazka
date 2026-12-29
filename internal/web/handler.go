package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/environment"
	"zamazka/internal/usecase/redownload"
)

const (
	maxFormBytes          = 1 << 20
	contentSecurityPolicy = "default-src 'none'; style-src 'self' 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'self'"
	cssCacheControl       = "public, max-age=86400"
)

// DownloadsService — минимальный потребительский интерфейс прикладного сервиса списков загрузок.
type DownloadsService interface {
	List(ctx context.Context, contentType domain.DownloadCategory) ([]downloads.Item, error)
	GetDeleteCandidate(ctx context.Context, contentType domain.DownloadCategory, hash string) (downloads.Item, error)
	Delete(ctx context.Context, contentType domain.DownloadCategory, hash string) error
}

// AnalysisHandler принимает выбранную загрузку для передачи в экран анализа.
type AnalysisHandler func(w http.ResponseWriter, r *http.Request, selection domain.DownloadSelection)

// AnimeRetryHandler принимает хеш сбойной переупаковки аниме для прямого повтора.
type AnimeRetryHandler func(w http.ResponseWriter, r *http.Request, hash string)

// MovieAnalysisService — минимальный потребительский интерфейс прикладного сервиса анализа фильма.
type MovieAnalysisService interface {
	AnalyzeMovie(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error)
	BuildMovieSnapshot(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error)
}

// MovieApplyHandler принимает подтверждённый план переименования фильма и признак пробного запуска (DryRun).
type MovieApplyHandler func(w http.ResponseWriter, r *http.Request, plan domain.MovieRenamePlan, dryRun bool)

// SeriesAnalysisService — минимальный потребительский интерфейс прикладного сервиса анализа сериала.
type SeriesAnalysisService interface {
	AnalyzeSeries(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error)
	BuildSeriesSnapshot(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error)
}

// SeriesApplyHandler принимает подтверждённый план переименования сериала и признак пробного запуска (DryRun).
type SeriesApplyHandler func(w http.ResponseWriter, r *http.Request, plan domain.SeriesRenamePlan, dryRun bool)

// AnimeAnalysisService — минимальный потребительский интерфейс прикладного сервиса анализа сложного аниме.
type AnimeAnalysisService interface {
	AnalyzeAnime(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error)
	BuildAnimeSnapshot(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error)
}

// AnimeApplyHandler принимает подтверждённый план обогащения аниме и признак пробного запуска (DryRun).
type AnimeApplyHandler func(w http.ResponseWriter, r *http.Request, plan domain.AnimeEnrichmentPlan, dryRun bool)

// AnimeProcessingService — минимальный потребительский интерфейс прикладного сервиса обработки сложных аниме.
type AnimeProcessingService interface {
	ProcessAnime(ctx context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error)
	RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}

// ApplyProcessingService — минимальный потребительский интерфейс прикладного сервиса применения планов обогащения.
type ApplyProcessingService interface {
	ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
	RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}

// HistoryService — минимальный потребительский интерфейс прикладного сервиса истории обогащений.
type HistoryService interface {
	List(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error)
	Detail(ctx context.Context, key domain.HistoryKey) (domain.HistorySummary, error)
	Report(ctx context.Context, key domain.HistoryKey) (*domain.HistoryReport, error)
	Confirmation(ctx context.Context, key domain.HistoryKey, action domain.HistoryAction) (domain.HistoryConfirmation, error)
	Execute(ctx context.Context, command domain.HistoryCommand) (domain.HistoryOutcome, error)
}

// PostActionsService — минимальный потребительский интерфейс прикладного сервиса пост-действий.
type PostActionsService interface {
	InspectCardState(ctx context.Context, key domain.HistoryKey) (*domain.PostActionCardState, error)
	LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error)
	PreviewRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error)
	ApplyRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error)
	SavePoster(ctx context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error)
	SaveNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)
	DeleteNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)
}

// OrphansService — минимальный потребительский интерфейс прикладного сервиса ревизии потеряшек.
type OrphansService interface {
	Scan(ctx context.Context) (domain.OrphanScanSummary, error)
	ScanStatus() domain.OrphanScanStatus
	ListOrphans(ctx context.Context) ([]domain.OrphanItem, error)
	Confirmation(ctx context.Context, key domain.HistoryKey) (domain.OrphanItem, error)
	Execute(ctx context.Context, cmd domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error)
}

// CategoryPathsReader читает фактические пути сохранения категорий qBittorrent для диагностики на экране «Обзор».
type CategoryPathsReader interface {
	GetCategorySavePaths(ctx context.Context) (map[string]string, error)
}

// ExternalLookupService — минимальный потребительский интерфейс прикладного сервиса внешнего поиска названия.
type ExternalLookupService interface {
	ConfigState() domain.ExternalLookupConfigState
	CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult
	LookupForAnalysis(ctx context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error)
	LookupForPostAction(ctx context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error)
}

// RedownloadService — минимальный потребительский интерфейс прикладного сервиса перезагрузок.
type RedownloadService interface {
	EvaluateSection(
		ctx context.Context,
		contentType domain.DownloadCategory,
		pendingTorrents []redownload.TorrentDownload,
	) (domain.RedownloadSectionResult, error)
	Inspect(ctx context.Context, contentType domain.DownloadCategory, hash string) (*domain.RedownloadEvaluation, error)
	Apply(ctx context.Context, req *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error)
}

// OverviewOnlyReason задаёт фактическую причину работы Web UI в режиме «Только Обзор».
type OverviewOnlyReason string

const (
	// OverviewOnlyReasonNone — режим «Только Обзор» не активирован.
	OverviewOnlyReasonNone OverviewOnlyReason = ""
	// OverviewOnlyReasonQBittorrentFailed — не удался начальный вход в qBittorrent.
	OverviewOnlyReasonQBittorrentFailed OverviewOnlyReason = "qbittorrent_failed"
	// OverviewOnlyReasonRestricted — режим «Только Обзор» включён явно или для ограниченного запуска с неполными зависимостями.
	OverviewOnlyReasonRestricted OverviewOnlyReason = "restricted"
)

// Dependencies содержит зависимости веб-слоя, передаваемые при сборке HTTP-обработчика.
type Dependencies struct {
	Overview           environment.Info
	OverviewOnly       bool
	OverviewOnlyReason OverviewOnlyReason
	OverviewOnlyDetail string
	CategoryPaths      CategoryPathsReader
	ExternalLookup     ExternalLookupService
	Downloads          DownloadsService
	Redownload         RedownloadService
	MovieAnalysis      MovieAnalysisService
	SeriesAnalysis     SeriesAnalysisService
	AnimeAnalysis      AnimeAnalysisService
	AnimeProcessing    AnimeProcessingService
	ApplyProcessing    ApplyProcessingService
	History            HistoryService
	PostActions        PostActionsService
	OrphansService     OrphansService
	AnalysisHandler    AnalysisHandler
	MovieApplyHandler  MovieApplyHandler
	SeriesApplyHandler SeriesApplyHandler
	AnimeApplyHandler  AnimeApplyHandler
	AnimeRetryHandler  AnimeRetryHandler
	Logger             *slog.Logger
}

type pageTemplates struct {
	welcome            *template.Template
	downloads          *template.Template
	downloadDelete     *template.Template
	redownload         *template.Template
	handoffUnavailable *template.Template
	movieAnalysis      *template.Template
	seriesAnalysis     *template.Template
	animeAnalysis      *template.Template
	animeResult        *template.Template
	applyResult        *template.Template
	historyList        *template.Template
	historyDetail      *template.Template
	historyConfirm     *template.Template
	postActionEdit     *template.Template
	postActionResult   *template.Template
	externalLookup     *template.Template
	orphansList        *template.Template
	orphanConfirm      *template.Template
}

type appHandler struct {
	prefix             string
	overview           environment.Info
	overviewOnly       bool
	overviewOnlyReason OverviewOnlyReason
	overviewOnlyDetail string
	categoryPaths      CategoryPathsReader
	externalLookup     ExternalLookupService
	downloads          DownloadsService
	redownload         RedownloadService
	movieAnalysis      MovieAnalysisService
	seriesAnalysis     SeriesAnalysisService
	animeAnalysis      AnimeAnalysisService
	animeProcessing    AnimeProcessingService
	applyProcessing    ApplyProcessingService
	history            HistoryService
	postActions        PostActionsService
	orphansService     OrphansService
	analysisHandler    AnalysisHandler
	movieApplyHandler  MovieApplyHandler
	seriesApplyHandler SeriesApplyHandler
	animeApplyHandler  AnimeApplyHandler
	animeRetryHandler  AnimeRetryHandler
	logger             *slog.Logger
	pages              *pageTemplates
}

// NewHandler собирает единый HTTP-обработчик Web UI под basePath:
// валидирует префикс и разбирает все встроенные шаблоны до открытия сокета.
//
//nolint:gocritic // hugeParam: Dependencies передаётся один раз при сборке приложения
func NewHandler(basePath string, deps Dependencies) (http.Handler, error) {
	pages, err := loadPageTemplates()
	if err != nil {
		return nil, err
	}
	return newHandler(basePath, &deps, pages)
}

func loadPageTemplates() (*pageTemplates, error) {
	pages := &pageTemplates{}
	defs := []struct {
		name string
		src  string
		dst  **template.Template
	}{
		{"welcome.html", welcomeTemplateSource, &pages.welcome},
		{"downloads.html", downloadsTemplateSource, &pages.downloads},
		{"download_delete.html", downloadDeleteTemplateSource, &pages.downloadDelete},
		{"redownload.html", redownloadTemplateSource, &pages.redownload},
		{"handoff_unavailable.html", handoffUnavailableTemplateSource, &pages.handoffUnavailable},
		{"movie_analysis.html", movieAnalysisTemplateSource, &pages.movieAnalysis},
		{"series_analysis.html", seriesAnalysisTemplateSource, &pages.seriesAnalysis},
		{"anime_analysis.html", animeAnalysisTemplateSource, &pages.animeAnalysis},
		{"anime_result.html", animeResultTemplateSource, &pages.animeResult},
		{"apply_result.html", applyResultTemplateSource, &pages.applyResult},
		{"history_list.html", historyListTemplateSource, &pages.historyList},
		{"history_detail.html", historyDetailTemplateSource, &pages.historyDetail},
		{"history_confirm.html", historyConfirmTemplateSource, &pages.historyConfirm},
		{"post_action_edit.html", postActionEditTemplateSource, &pages.postActionEdit},
		{"post_action_result.html", postActionResultTemplateSource, &pages.postActionResult},
		{"external_lookup.html", externalLookupTemplateSource, &pages.externalLookup},
		{"orphans_list.html", orphansListTemplateSource, &pages.orphansList},
		{"orphan_confirm.html", orphanConfirmTemplateSource, &pages.orphanConfirm},
	}
	for _, def := range defs {
		tmpl, err := template.New(def.name).Parse(def.src)
		if err != nil {
			return nil, fmt.Errorf("parse %s template: %w", strings.TrimSuffix(def.name, ".html"), err)
		}
		*def.dst = tmpl
	}
	return pages, nil
}

func newHandler(basePath string, deps *Dependencies, pages *pageTemplates) (http.Handler, error) {
	prefix, err := normalizeBasePath(basePath)
	if err != nil {
		return nil, fmt.Errorf("invalid web base path: %w", err)
	}
	if pages == nil || pages.welcome == nil {
		return nil, errors.New("welcome page renderer is required")
	}
	if deps == nil {
		return nil, errors.New("web dependencies are required")
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}

	overviewOnly, overviewOnlyReason, overviewOnlyDetail := resolveOverviewOnlyState(deps)
	h := &appHandler{
		prefix:             prefix,
		overview:           deps.Overview,
		overviewOnly:       overviewOnly,
		overviewOnlyReason: overviewOnlyReason,
		overviewOnlyDetail: overviewOnlyDetail,
		categoryPaths:      deps.CategoryPaths,
		externalLookup:     deps.ExternalLookup,
		downloads:          deps.Downloads,
		redownload:         deps.Redownload,
		movieAnalysis:      deps.MovieAnalysis,
		seriesAnalysis:     deps.SeriesAnalysis,
		animeAnalysis:      deps.AnimeAnalysis,
		animeProcessing:    deps.AnimeProcessing,
		applyProcessing:    deps.ApplyProcessing,
		history:            deps.History,
		postActions:        deps.PostActions,
		orphansService:     deps.OrphansService,
		analysisHandler:    deps.AnalysisHandler,
		movieApplyHandler:  deps.MovieApplyHandler,
		seriesApplyHandler: deps.SeriesApplyHandler,
		animeApplyHandler:  deps.AnimeApplyHandler,
		animeRetryHandler:  deps.AnimeRetryHandler,
		logger:             log,
		pages:              pages,
	}

	mux := http.NewServeMux()
	h.registerRoutes(mux)
	return mux, nil
}

func (h *appHandler) hasAnalysisRoutes() bool {
	return h.downloads != nil ||
		h.movieAnalysis != nil ||
		h.seriesAnalysis != nil ||
		h.animeAnalysis != nil ||
		h.applyProcessing != nil
}

type scenarioRoute struct {
	method  string
	suffix  string
	enabled bool
	useCSRF bool
	handler http.HandlerFunc
}

func (h *appHandler) scenarioRoutes() []scenarioRoute {
	downloadsEnabled := h.downloads != nil
	redownloadEnabled := h.redownload != nil
	retryEnabled := h.downloads != nil || h.hasAnimeRetryService() || h.animeRetryHandler != nil
	analysisEnabled := h.hasAnalysisRoutes()
	historyEnabled := h.history != nil
	postActionsEnabled := h.postActions != nil
	orphansEnabled := h.orphansService != nil

	return []scenarioRoute{
		{http.MethodGet, "/downloads", downloadsEnabled, false, h.handleDownloadsList},
		{http.MethodHead, "/downloads", downloadsEnabled, false, h.handleDownloadsList},
		{http.MethodGet, "/downloads/delete", downloadsEnabled, false, h.handleDownloadDeleteForm},
		{http.MethodHead, "/downloads/delete", downloadsEnabled, false, h.handleDownloadDeleteForm},
		{http.MethodPost, "/downloads/delete", downloadsEnabled, true, h.handleDownloadDeleteSubmit},

		{http.MethodGet, "/redownload", redownloadEnabled, false, h.handleRedownloadGet},
		{http.MethodHead, "/redownload", redownloadEnabled, false, h.handleRedownloadGet},
		{http.MethodPost, "/redownload/apply", redownloadEnabled, true, h.handleRedownloadApplyPost},

		{http.MethodGet, "/anime/retry", retryEnabled, false, h.handleAnimeRetryHandoff},
		{http.MethodHead, "/anime/retry", retryEnabled, false, h.handleAnimeRetryHandoff},
		{http.MethodPost, "/anime/retry", retryEnabled, true, h.handleAnimeRetryHandoff},

		{http.MethodGet, "/analysis", analysisEnabled, false, h.handleAnalysisHandoff},
		{http.MethodHead, "/analysis", analysisEnabled, false, h.handleAnalysisHandoff},
		{http.MethodPost, "/analysis", analysisEnabled, false, h.handleAnalysisPost},
		{http.MethodGet, "/analysis/snapshot", analysisEnabled, false, h.handleAnalysisSnapshotGet},
		{http.MethodHead, "/analysis/snapshot", analysisEnabled, false, h.handleAnalysisSnapshotGet},
		{http.MethodPost, analysisLookupSuffix, analysisEnabled, true, h.handleAnalysisLookupPost},
		{http.MethodPost, "/analysis/apply", analysisEnabled, true, h.handleAnalysisApplyPost},

		{http.MethodGet, "/history", historyEnabled, false, h.handleHistoryList},
		{http.MethodHead, "/history", historyEnabled, false, h.handleHistoryList},
		{http.MethodGet, "/history/{type}/{id}", historyEnabled, false, h.handleHistoryDetail},
		{http.MethodHead, "/history/{type}/{id}", historyEnabled, false, h.handleHistoryDetail},
		{http.MethodGet, "/history/{type}/{id}/report", historyEnabled, false, h.handleHistoryReport},
		{http.MethodHead, "/history/{type}/{id}/report", historyEnabled, false, h.handleHistoryReport},
		{http.MethodGet, "/history/{type}/{id}/confirm/{action}", historyEnabled, false, h.handleHistoryConfirmGet},
		{http.MethodHead, "/history/{type}/{id}/confirm/{action}", historyEnabled, false, h.handleHistoryConfirmGet},
		{http.MethodPost, "/history/{type}/{id}/confirm/{action}", historyEnabled, true, h.handleHistoryConfirmPost},

		{http.MethodGet, "/history/{type}/{id}/edit", postActionsEnabled, false, h.handlePostActionEditGet},
		{http.MethodHead, "/history/{type}/{id}/edit", postActionsEnabled, false, h.handlePostActionEditGet},
		{http.MethodPost, "/history/{type}/{id}/edit", postActionsEnabled, false, h.handlePostActionEditPreview},
		{http.MethodPost, "/history/{type}/{id}/edit/lookup", postActionsEnabled, true, h.handlePostActionLookupPost},
		{http.MethodPost, "/history/{type}/{id}/edit/apply", postActionsEnabled, true, h.handlePostActionEditApply},
		{http.MethodPost, "/history/{type}/{id}/poster", postActionsEnabled, true, h.handlePostActionPosterPost},
		{http.MethodPost, "/history/{type}/{id}/nfo", postActionsEnabled, true, h.handlePostActionNFOSavePost},
		{http.MethodPost, "/history/{type}/{id}/nfo/delete", postActionsEnabled, true, h.handlePostActionNFODeletePost},

		{http.MethodGet, "/orphans", orphansEnabled, false, h.handleOrphansList},
		{http.MethodHead, "/orphans", orphansEnabled, false, h.handleOrphansList},
		{http.MethodPost, "/orphans/scan", orphansEnabled, true, h.handleOrphansScan},
		{http.MethodGet, "/orphans/{type}/{id}/confirm", orphansEnabled, false, h.handleOrphanConfirm},
		{http.MethodHead, "/orphans/{type}/{id}/confirm", orphansEnabled, false, h.handleOrphanConfirm},
		{http.MethodPost, "/orphans/{type}/{id}/delete", orphansEnabled, true, h.handleOrphanDelete},
	}
}

func (h *appHandler) registerRoutes(mux *http.ServeMux) {
	csrf := http.NewCrossOriginProtection()
	overviewPath := h.prefix + "/{$}"
	cssPath := h.prefix + staticBulmaSuffix
	healthzPath := h.prefix + healthzSuffix
	mux.HandleFunc("GET "+overviewPath, h.handleOverview)
	mux.HandleFunc("HEAD "+overviewPath, h.handleOverview)
	mux.HandleFunc("GET "+healthzPath, h.handleHealthz)
	mux.HandleFunc("HEAD "+healthzPath, h.handleHealthz)
	mux.Handle("POST "+h.prefix+externalLookupCheckSuffix, csrf.Handler(http.HandlerFunc(h.handleExternalLookupCheck)))
	mux.HandleFunc("GET "+cssPath, h.handleCSS)
	mux.HandleFunc("HEAD "+cssPath, h.handleCSS)

	if h.prefix != "" {
		handleRedirect := func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, h.prefix+"/", http.StatusFound)
		}
		mux.HandleFunc("GET "+h.prefix, handleRedirect)
		mux.HandleFunc("HEAD "+h.prefix, handleRedirect)
	}

	routes := h.scenarioRoutes()
	if h.overviewOnly {
		h.registerOverviewOnlyRoutes(mux, routes)
		return
	}

	for _, rt := range routes {
		if !rt.enabled {
			continue
		}
		pattern := rt.method + " " + h.prefix + rt.suffix
		if rt.useCSRF {
			mux.Handle(pattern, csrf.Handler(rt.handler))
			continue
		}
		mux.HandleFunc(pattern, rt.handler)
	}
}

func (h *appHandler) registerOverviewOnlyRoutes(mux *http.ServeMux, routes []scenarioRoute) {
	for _, rt := range routes {
		mux.HandleFunc(rt.method+" "+h.prefix+rt.suffix, h.handleOverviewOnlyUnavailable)
	}
}

func resolveOverviewOnlyState(deps *Dependencies) (active bool, reason OverviewOnlyReason, detail string) {
	active = deps.OverviewOnly || deps.OverviewOnlyReason != OverviewOnlyReasonNone || deps.Overview.ConnectionStatus == environment.ConnectionFailed
	if !active {
		return false, OverviewOnlyReasonNone, ""
	}
	reason = deps.OverviewOnlyReason
	if reason == OverviewOnlyReasonNone {
		if deps.Overview.ConnectionStatus == environment.ConnectionFailed {
			reason = OverviewOnlyReasonQBittorrentFailed
		} else {
			reason = OverviewOnlyReasonRestricted
		}
	}
	detail = strings.TrimSpace(deps.OverviewOnlyDetail)
	if detail == "" && reason == OverviewOnlyReasonQBittorrentFailed {
		detail = strings.TrimSpace(deps.Overview.ConnectionFailure)
	}
	return true, reason, detail
}

func (h *appHandler) handleOverviewOnlyUnavailable(w http.ResponseWriter, r *http.Request) {
	if h.pages == nil || h.pages.handoffUnavailable == nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.prefix + "/",
		BackLabel:     "Вернуться к обзору",
		HeaderTitle:   "Только Обзор",
		Heading:       "Раздел недоступен в режиме «Только Обзор»",
	}
	switch h.overviewOnlyReason {
	case OverviewOnlyReasonQBittorrentFailed:
		data.Message = "Начальный вход в qBittorrent не удался. Остальные сценарии отключены до перезапуска приложения после восстановления подключения."
		if h.overviewOnlyDetail != "" {
			data.DetailLabel = "Причина отказа"
			data.DetailValue = h.overviewOnlyDetail
		}
	default:
		data.Message = "Приложение работает в режиме «Только Обзор». Остальные сценарии отключены для текущего запуска."
		if h.overviewOnlyDetail != "" {
			data.DetailLabel = "Причина"
			data.DetailValue = h.overviewOnlyDetail
		}
	}
	h.renderTemplate(w, r, http.StatusServiceUnavailable, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

const welcomeCategoryPathsTimeout = 5 * time.Second

func (h *appHandler) loadWelcomeCategoryPaths(r *http.Request) (map[string]string, bool) {
	if r.Method == http.MethodHead || h.overviewOnly || h.categoryPaths == nil || h.overview.ConnectionStatus != environment.ConnectionConnected {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), welcomeCategoryPathsTimeout)
	defer cancel()

	paths, err := h.categoryPaths.GetCategorySavePaths(ctx)
	if err != nil {
		h.logger.Warn("failed to load qBittorrent category save paths for overview", "err", err)
		return nil, false
	}
	if paths == nil {
		return nil, false
	}
	return paths, true
}

func (h *appHandler) handleOverview(w http.ResponseWriter, r *http.Request) {
	h.renderOverview(w, r, nil, false)
}

func (*appHandler) handleCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", bulmaETag)
	w.Header().Set("Cache-Control", cssCacheControl)
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), bulmaETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(bulmaCSS)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(bulmaCSS)
	}
}

func ifNoneMatchMatches(headers []string, etag string) bool {
	for _, header := range headers {
		for candidate := range strings.SplitSeq(header, ",") {
			tag := strings.TrimSpace(candidate)
			if tag == "" {
				continue
			}
			if tag == "*" {
				return true
			}
			if strings.TrimPrefix(tag, "W/") == etag {
				return true
			}
		}
	}
	return false
}

func (h *appHandler) renderTemplate(w http.ResponseWriter, r *http.Request, status int, tmpl *template.Template, data any, pageName string) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		h.logger.Error("failed to render page", "page", pageName, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	writeHTMLResponse(w, r, status, buf.Bytes())
}

func writeHTMLResponse(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func normalizeBasePath(raw string) (string, error) {
	return domain.NormalizeWebBasePath(raw)
}
