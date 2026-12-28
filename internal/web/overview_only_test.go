package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/environment"
	"zamazka/internal/usecase/redownload"
)

type panicOnCallServices struct {
	t *testing.T
}

func (p *panicOnCallServices) List(context.Context, domain.DownloadCategory) ([]downloads.Item, error) {
	p.t.Helper()
	p.t.Fatal("downloads.List must not be called in overview-only mode")
	return nil, nil
}

func (p *panicOnCallServices) GetDeleteCandidate(context.Context, domain.DownloadCategory, string) (downloads.Item, error) {
	p.t.Helper()
	p.t.Fatal("downloads.GetDeleteCandidate must not be called in overview-only mode")
	return downloads.Item{}, nil
}

func (p *panicOnCallServices) Delete(context.Context, domain.DownloadCategory, string) error {
	p.t.Helper()
	p.t.Fatal("downloads.Delete must not be called in overview-only mode")
	return nil
}

func (p *panicOnCallServices) AnalyzeMovie(context.Context, domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
	p.t.Helper()
	p.t.Fatal("movieAnalysis.AnalyzeMovie must not be called in overview-only mode")
	return domain.MovieAnalysisResult{}, nil
}

func (p *panicOnCallServices) BuildMovieSnapshot(context.Context, domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
	p.t.Helper()
	p.t.Fatal("movieAnalysis.BuildMovieSnapshot must not be called in overview-only mode")
	return domain.MovieDiagnosticSnapshot{}, nil
}

func (p *panicOnCallServices) AnalyzeSeries(context.Context, domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
	p.t.Helper()
	p.t.Fatal("seriesAnalysis.AnalyzeSeries must not be called in overview-only mode")
	return domain.SeriesAnalysisResult{}, nil
}

func (p *panicOnCallServices) BuildSeriesSnapshot(context.Context, domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error) {
	p.t.Helper()
	p.t.Fatal("seriesAnalysis.BuildSeriesSnapshot must not be called in overview-only mode")
	return domain.SeriesDiagnosticSnapshot{}, nil
}

func (p *panicOnCallServices) AnalyzeAnime(context.Context, domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
	p.t.Helper()
	p.t.Fatal("animeAnalysis.AnalyzeAnime must not be called in overview-only mode")
	return domain.AnimeAnalysisResult{}, nil
}

func (p *panicOnCallServices) BuildAnimeSnapshot(context.Context, domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
	p.t.Helper()
	p.t.Fatal("animeAnalysis.BuildAnimeSnapshot must not be called in overview-only mode")
	return domain.AnimeDiagnosticSnapshot{}, nil
}

func (p *panicOnCallServices) ProcessAnime(context.Context, domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	p.t.Helper()
	p.t.Fatal("animeProcessing.ProcessAnime must not be called in overview-only mode")
	return domain.AnimeProcessResult{}, nil
}

func (p *panicOnCallServices) ApplyMovie(context.Context, *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	p.t.Helper()
	p.t.Fatal("applyProcessing.ApplyMovie must not be called in overview-only mode")
	return domain.ApplyResult{}, nil
}

func (p *panicOnCallServices) ApplySeries(context.Context, *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	p.t.Helper()
	p.t.Fatal("applyProcessing.ApplySeries must not be called in overview-only mode")
	return domain.ApplyResult{}, nil
}

func (p *panicOnCallServices) ApplyAnime(context.Context, *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	p.t.Helper()
	p.t.Fatal("applyProcessing.ApplyAnime must not be called in overview-only mode")
	return domain.AnimeProcessResult{}, nil
}

func (p *panicOnCallServices) RetryAnimeRemux(context.Context, string) (domain.AnimeProcessResult, error) {
	p.t.Helper()
	p.t.Fatal("RetryAnimeRemux must not be called in overview-only mode")
	return domain.AnimeProcessResult{}, nil
}

type panicHistoryService struct {
	t *testing.T
}

func (p *panicHistoryService) List(context.Context, domain.DownloadCategory) ([]domain.HistorySummary, error) {
	p.t.Helper()
	p.t.Fatal("history.List must not be called in overview-only mode")
	return nil, nil
}

func (p *panicHistoryService) Detail(context.Context, domain.HistoryKey) (domain.HistorySummary, error) {
	p.t.Helper()
	p.t.Fatal("history.Detail must not be called in overview-only mode")
	return domain.HistorySummary{}, nil
}

func (p *panicHistoryService) Report(context.Context, domain.HistoryKey) (*domain.HistoryReport, error) {
	p.t.Helper()
	p.t.Fatal("history.Report must not be called in overview-only mode")
	return nil, nil
}

func (p *panicHistoryService) Confirmation(context.Context, domain.HistoryKey, domain.HistoryAction) (domain.HistoryConfirmation, error) {
	p.t.Helper()
	p.t.Fatal("history.Confirmation must not be called in overview-only mode")
	return domain.HistoryConfirmation{}, nil
}

func (p *panicHistoryService) Execute(context.Context, domain.HistoryCommand) (domain.HistoryOutcome, error) {
	p.t.Helper()
	p.t.Fatal("history.Execute must not be called in overview-only mode")
	return domain.HistoryOutcome{}, nil
}

type panicPostActionsService struct {
	t *testing.T
}

func (p *panicPostActionsService) InspectCardState(context.Context, domain.HistoryKey) (*domain.PostActionCardState, error) {
	p.t.Helper()
	p.t.Fatal("postActions.InspectCardState must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) LoadEditForm(context.Context, domain.HistoryKey) (*domain.PostActionEditView, error) {
	p.t.Helper()
	p.t.Fatal("postActions.LoadEditForm must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) PreviewRename(context.Context, *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
	p.t.Helper()
	p.t.Fatal("postActions.PreviewRename must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) ApplyRename(context.Context, *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
	p.t.Helper()
	p.t.Fatal("postActions.ApplyRename must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) SavePoster(context.Context, *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error) {
	p.t.Helper()
	p.t.Fatal("postActions.SavePoster must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) SaveNFO(context.Context, *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	p.t.Helper()
	p.t.Fatal("postActions.SaveNFO must not be called in overview-only mode")
	return nil, nil
}

func (p *panicPostActionsService) DeleteNFO(context.Context, *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	p.t.Helper()
	p.t.Fatal("postActions.DeleteNFO must not be called in overview-only mode")
	return nil, nil
}

type panicOrphansService struct {
	t *testing.T
}

func (p *panicOrphansService) Scan(context.Context) (domain.OrphanScanSummary, error) {
	p.t.Helper()
	p.t.Fatal("orphans.Scan must not be called in overview-only mode")
	return domain.OrphanScanSummary{}, nil
}

func (p *panicOrphansService) ScanStatus() domain.OrphanScanStatus {
	p.t.Helper()
	p.t.Fatal("orphans.ScanStatus must not be called in overview-only mode")
	return domain.OrphanScanStatus{}
}

func (p *panicOrphansService) ListOrphans(context.Context) ([]domain.OrphanItem, error) {
	p.t.Helper()
	p.t.Fatal("orphans.ListOrphans must not be called in overview-only mode")
	return nil, nil
}

func (p *panicOrphansService) Confirmation(context.Context, domain.HistoryKey) (domain.OrphanItem, error) {
	p.t.Helper()
	p.t.Fatal("orphans.Confirmation must not be called in overview-only mode")
	return domain.OrphanItem{}, nil
}

func (p *panicOrphansService) Execute(context.Context, domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error) {
	p.t.Helper()
	p.t.Fatal("orphans.Execute must not be called in overview-only mode")
	return domain.OrphanCleanupOutcome{}, nil
}

type panicRedownloadService struct {
	t *testing.T
}

func (p *panicRedownloadService) EvaluateSection(
	context.Context,
	domain.DownloadCategory,
	[]redownload.TorrentDownload,
) (domain.RedownloadSectionResult, error) {
	p.t.Helper()
	p.t.Fatal("redownload.EvaluateSection must not be called in overview-only mode")
	return domain.RedownloadSectionResult{}, nil
}

func (p *panicRedownloadService) Inspect(context.Context, domain.DownloadCategory, string) (*domain.RedownloadEvaluation, error) {
	p.t.Helper()
	p.t.Fatal("redownload.Inspect must not be called in overview-only mode")
	return nil, nil
}

func (p *panicRedownloadService) Apply(context.Context, *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error) {
	p.t.Helper()
	p.t.Fatal("redownload.Apply must not be called in overview-only mode")
	return nil, nil
}

func TestOverviewOnlyMode_HidesNavigationAndRejectsAllOtherRoutesWith503WithoutCallingServices(t *testing.T) {
	guard := &panicOnCallServices{t: t}
	histGuard := &panicHistoryService{t: t}
	postGuard := &panicPostActionsService{t: t}
	orphansGuard := &panicOrphansService{t: t}
	redownloadGuard := &panicRedownloadService{t: t}
	lookupGuard := &overviewOnlyExternalLookupService{t: t}

	cases := []struct {
		name         string
		basePath     string
		overviewOnly bool
		connStatus   environment.ConnectionStatus
	}{
		{
			name:         "explicit OverviewOnly with prefixed basePath",
			basePath:     "/zamazka",
			overviewOnly: true,
			connStatus:   environment.ConnectionConnected,
		},
		{
			name:         "ConnectionFailed triggers OverviewOnly on root basePath",
			basePath:     "/",
			overviewOnly: false,
			connStatus:   environment.ConnectionFailed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := sampleWelcomeInfo()
			info.ConnectionStatus = tc.connStatus
			info.ConnectionFailure = "qBittorrent network connection failed"

			h, err := NewHandler(tc.basePath, Dependencies{
				Overview:        info,
				OverviewOnly:    tc.overviewOnly,
				ExternalLookup:  lookupGuard,
				Downloads:       guard,
				Redownload:      redownloadGuard,
				MovieAnalysis:   guard,
				SeriesAnalysis:  guard,
				AnimeAnalysis:   guard,
				AnimeProcessing: guard,
				ApplyProcessing: guard,
				History:         histGuard,
				PostActions:     postGuard,
				OrphansService:  orphansGuard,
				AnalysisHandler: func(http.ResponseWriter, *http.Request, domain.DownloadSelection) {
					t.Fatal("AnalysisHandler must not be called in overview-only mode")
				},
				AnimeRetryHandler: func(http.ResponseWriter, *http.Request, string) {
					t.Fatal("AnimeRetryHandler must not be called in overview-only mode")
				},
			})
			require.NoError(t, err)

			prefix := strings.TrimRight(tc.basePath, "/")
			if prefix == "/" {
				prefix = ""
			}

			// Обзор и статика доступны и скрывают переходы.
			ovRec := doWelcomeRequest(t, h, http.MethodGet, prefix+"/")
			require.Equal(t, http.StatusOK, ovRec.Code)
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(ovRec.Body.String()))
			require.NoError(t, err)
			require.Zero(t, doc.Find(`nav[aria-label="Основная навигация"]`).Length())
			require.Zero(t, doc.Find(`a[href$="/downloads"]`).Length())
			require.Zero(t, doc.Find(`a[href$="/history"]`).Length())

			if tc.connStatus == environment.ConnectionFailed {
				require.Contains(t, ovRec.Body.String(), "перезапуск")
				require.Contains(t, ovRec.Body.String(), "qBittorrent network connection failed")
				require.NotContains(t, ovRec.Body.String(), "Режим «Только Обзор»:")
			} else {
				require.Contains(t, ovRec.Body.String(), "Режим «Только Обзор»:")
			}

			cssRec := doWelcomeRequest(t, h, http.MethodGet, prefix+"/static/bulma.min.css")
			require.Equal(t, http.StatusOK, cssRec.Code)

			if prefix != "" {
				redirRec := doWelcomeRequest(t, h, http.MethodGet, prefix)
				require.Equal(t, http.StatusFound, redirRec.Code)
			}

			// Неизвестные маршруты по-прежнему 404, POST на / — 405.
			require.Equal(t, http.StatusNotFound, doWelcomeRequest(t, h, http.MethodGet, prefix+"/unknown").Code)
			require.Equal(t, http.StatusMethodNotAllowed, doWelcomeRequest(t, h, http.MethodPost, prefix+"/").Code)

			// Все прямые GET/HEAD/POST запросы остальных сценариев получают 503 без вызова сервисов.
			for _, route := range []struct {
				method string
				path   string
			}{
				{http.MethodGet, prefix + "/downloads"},
				{http.MethodHead, prefix + "/downloads?type=anime"},
				{http.MethodGet, prefix + "/downloads/delete?type=kino&hash=h1"},
				{http.MethodPost, prefix + "/downloads/delete"},
				{http.MethodGet, prefix + "/redownload?type=serial&hash=h1"},
				{http.MethodHead, prefix + "/redownload?type=serial&hash=h1"},
				{http.MethodPost, prefix + "/redownload/apply"},
				{http.MethodGet, prefix + "/anime/retry?hash=h1"},
				{http.MethodPost, prefix + "/anime/retry"},
				{http.MethodGet, prefix + "/analysis?type=serial&hash=h1"},
				{http.MethodPost, prefix + "/analysis"},
				{http.MethodGet, prefix + "/analysis/snapshot?type=kino&hash=h1"},
				{http.MethodPost, prefix + "/analysis/lookup"},
				{http.MethodPost, prefix + "/analysis/apply"},
				{http.MethodGet, prefix + "/history"},
				{http.MethodHead, prefix + "/history?type=anime"},
				{http.MethodGet, prefix + "/history/serial/uuid-1"},
				{http.MethodGet, prefix + "/history/serial/uuid-1/report"},
				{http.MethodGet, prefix + "/history/serial/uuid-1/confirm/forget"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/confirm/forget"},
				{http.MethodGet, prefix + "/history/serial/uuid-1/edit"},
				{http.MethodHead, prefix + "/history/serial/uuid-1/edit"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/edit"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/edit/lookup"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/edit/apply"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/poster"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/nfo"},
				{http.MethodPost, prefix + "/history/serial/uuid-1/nfo/delete"},
				{http.MethodGet, prefix + "/orphans"},
				{http.MethodHead, prefix + "/orphans"},
				{http.MethodPost, prefix + "/orphans/scan"},
				{http.MethodGet, prefix + "/orphans/serial/uuid-1/confirm"},
				{http.MethodHead, prefix + "/orphans/serial/uuid-1/confirm"},
				{http.MethodPost, prefix + "/orphans/serial/uuid-1/delete"},
			} {
				var rec *httptest.ResponseRecorder
				if route.method == http.MethodPost {
					rec = doPostForm(t, h, route.path, url.Values{"confirm": {"1"}, "revision": {"rev-1"}})
				} else {
					rec = doWelcomeRequest(t, h, route.method, route.path)
				}
				require.Equal(t, http.StatusServiceUnavailable, rec.Code, "%s %s", route.method, route.path)
				if route.method == http.MethodHead {
					require.Empty(t, rec.Body.Bytes(), "%s %s", route.method, route.path)
				} else {
					body := rec.Body.String()
					require.Contains(t, body, "Только Обзор", "%s %s", route.method, route.path)
					require.Contains(t, body, `href="`+prefix+`/"`, "%s %s", route.method, route.path)
					require.Contains(t, body, "Вернуться к обзору", "%s %s", route.method, route.path)
					require.NotContains(t, body, "Вернуться к загрузкам", "%s %s", route.method, route.path)
					if tc.connStatus == environment.ConnectionFailed {
						require.Contains(t, body, "Начальный вход в qBittorrent не удался", "%s %s", route.method, route.path)
						require.Contains(t, body, "qBittorrent network connection failed", "%s %s", route.method, route.path)
					} else {
						require.Contains(t, body, "Приложение работает в режиме «Только Обзор»", "%s %s", route.method, route.path)
						require.NotContains(t, body, "Начальный вход в qBittorrent не удался", "%s %s", route.method, route.path)
						require.NotContains(t, body, "qBittorrent network connection failed", "%s %s", route.method, route.path)
					}
				}
			}
		})
	}
}

func TestDownloadsPageIncludesHistoryNavOnlyWhenHistoryAttached(t *testing.T) {
	info := sampleWelcomeInfo()
	svc := &stubDownloadsService{}

	withoutHistory, err := NewHandler("/zamazka", Dependencies{
		Overview:  info,
		Downloads: svc,
	})
	require.NoError(t, err)
	recNoHist := doWelcomeRequest(t, withoutHistory, http.MethodGet, "/zamazka/downloads")
	require.Equal(t, http.StatusOK, recNoHist.Code)
	docNoHist, err := goquery.NewDocumentFromReader(strings.NewReader(recNoHist.Body.String()))
	require.NoError(t, err)
	require.Equal(t, 2, docNoHist.Find(`nav[aria-label="Основная навигация"] a`).Length())
	require.Zero(t, docNoHist.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())

	withHistory, err := NewHandler("/zamazka", Dependencies{
		Overview:  info,
		Downloads: svc,
		History:   &stubHistoryService{},
	})
	require.NoError(t, err)
	recWithHist := doWelcomeRequest(t, withHistory, http.MethodGet, "/zamazka/downloads")
	require.Equal(t, http.StatusOK, recWithHist.Code)
	docWithHist, err := goquery.NewDocumentFromReader(strings.NewReader(recWithHist.Body.String()))
	require.NoError(t, err)
	require.Equal(t, 3, docWithHist.Find(`nav[aria-label="Основная навигация"] a`).Length())
	require.Equal(t, 1, docWithHist.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())
}

func TestOverviewOnlyRouteParity(t *testing.T) {
	guard := &panicOnCallServices{t: t}
	histGuard := &panicHistoryService{t: t}
	postGuard := &panicPostActionsService{t: t}
	orphansGuard := &panicOrphansService{t: t}
	redownloadGuard := &panicRedownloadService{t: t}
	lookupGuard := &overviewOnlyExternalLookupService{t: t}
	info := sampleWelcomeInfo()

	fullHandler, err := NewHandler("/zamazka", Dependencies{
		Overview:          info,
		ExternalLookup:    lookupGuard,
		Downloads:         guard,
		Redownload:        redownloadGuard,
		MovieAnalysis:     guard,
		SeriesAnalysis:    guard,
		AnimeAnalysis:     guard,
		AnimeProcessing:   guard,
		ApplyProcessing:   guard,
		History:           histGuard,
		PostActions:       postGuard,
		OrphansService:    orphansGuard,
		AnalysisHandler:   func(http.ResponseWriter, *http.Request, domain.DownloadSelection) {},
		AnimeRetryHandler: func(http.ResponseWriter, *http.Request, string) {},
	})
	require.NoError(t, err)

	overviewOnlyHandler, err := NewHandler("/zamazka", Dependencies{
		Overview:     info,
		OverviewOnly: true,
	})
	require.NoError(t, err)

	fullMux, ok := fullHandler.(*http.ServeMux)
	require.True(t, ok)
	ovMux, ok := overviewOnlyHandler.(*http.ServeMux)
	require.True(t, ok)

	h := &appHandler{prefix: "/zamazka"}
	replacer := strings.NewReplacer("{type}", "serial", "{id}", "uuid-1", "{action}", "forget")
	for _, rt := range h.scenarioRoutes() {
		samplePath := h.prefix + replacer.Replace(rt.suffix)
		req := httptest.NewRequestWithContext(t.Context(), rt.method, samplePath, http.NoBody)

		_, fullPattern := fullMux.Handler(req)
		_, ovPattern := ovMux.Handler(req)
		wantPattern := rt.method + " " + h.prefix + rt.suffix
		require.Equal(t, wantPattern, fullPattern, "full mode missing route %s", wantPattern)
		require.Equal(t, wantPattern, ovPattern, "overview-only mode missing route %s", wantPattern)

		rec := httptest.NewRecorder()
		ovMux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, "%s %s", rt.method, samplePath)
	}
}

type overviewOnlyExternalLookupService struct {
	t           *testing.T
	healthCalls int
}

func (*overviewOnlyExternalLookupService) ConfigState() domain.ExternalLookupConfigState {
	return domain.ExternalLookupConfigState{
		Status:          domain.ExternalLookupReady,
		Provider:        testLookupProvider,
		DisplayEndpoint: testLookupEndpoint,
		Language:        testLookupLang,
	}
}

func (s *overviewOnlyExternalLookupService) CheckHealth(context.Context) domain.ExternalLookupHealthResult {
	s.healthCalls++
	return domain.ExternalLookupHealthResult{
		Available:    true,
		ReadyEngines: []string{"duck"},
	}
}

func (s *overviewOnlyExternalLookupService) LookupForAnalysis(context.Context, *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
	s.t.Helper()
	s.t.Fatal("externalLookup.LookupForAnalysis must not be called in overview-only mode")
	return nil, nil
}

func (s *overviewOnlyExternalLookupService) LookupForPostAction(context.Context, *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error) {
	s.t.Helper()
	s.t.Fatal("externalLookup.LookupForPostAction must not be called in overview-only mode")
	return nil, nil
}

func TestOverviewOnlyMode_AllowsExternalLookupHealthCheck(t *testing.T) {
	lookupSvc := &overviewOnlyExternalLookupService{t: t}
	info := sampleWelcomeInfo()
	info.ConnectionStatus = environment.ConnectionFailed
	info.ConnectionFailure = "qBittorrent unavailable"
	info.ExternalLookupStatus = domain.ExternalLookupReady
	info.ExternalLookupEnabled = true
	info.ExternalLookupProvider = testLookupProvider
	info.ExternalLookupEndpoint = testLookupEndpoint
	info.ExternalLookupLanguage = testLookupLang

	h, err := NewHandler("/zamazka", Dependencies{
		Overview:       info,
		OverviewOnly:   true,
		ExternalLookup: lookupSvc,
	})
	require.NoError(t, err)

	getRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
	require.Equal(t, http.StatusOK, getRec.Code)
	require.Zero(t, lookupSvc.healthCalls)
	require.Contains(t, getRec.Body.String(), "Проверить")

	postRec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
	require.Equal(t, http.StatusOK, postRec.Code)
	require.Equal(t, 1, lookupSvc.healthCalls)
	require.Contains(t, postRec.Body.String(), "Доступен")
	require.Contains(t, postRec.Body.String(), "Готовые движки: duck")

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/external-lookup/check", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, req)
	require.Equal(t, http.StatusForbidden, csrfRec.Code)
	require.Equal(t, 1, lookupSvc.healthCalls)
}

func TestOverviewOnlyMode_SeparatesDiagnosticsByReason(t *testing.T) {
	t.Run("qbittorrent failed shows login failure reason without duplicate info notice", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionFailed
		info.ConnectionFailure = "qBittorrent authentication failed"

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:           info,
			OverviewOnlyReason: OverviewOnlyReasonQBittorrentFailed,
		})
		require.NoError(t, err)

		ovRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, ovRec.Code)
		require.Contains(t, ovRec.Body.String(), "qBittorrent authentication failed")
		require.NotContains(t, ovRec.Body.String(), "Режим «Только Обзор»:")

		unavailRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/downloads")
		require.Equal(t, http.StatusServiceUnavailable, unavailRec.Code)
		require.Contains(t, unavailRec.Body.String(), "Начальный вход в qBittorrent не удался")
		require.Contains(t, unavailRec.Body.String(), "Причина отказа: qBittorrent authentication failed")
	})

	t.Run("explicit OverviewOnly with connected qBittorrent shows neutral message without detail", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionConnected
		info.ConnectionFailure = "stale failure should not leak"

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:     info,
			OverviewOnly: true,
		})
		require.NoError(t, err)

		ovRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, ovRec.Code)
		require.Contains(t, ovRec.Body.String(), "Режим «Только Обзор»:")
		require.NotContains(t, ovRec.Body.String(), "stale failure should not leak")

		unavailRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/downloads")
		require.Equal(t, http.StatusServiceUnavailable, unavailRec.Code)
		body := unavailRec.Body.String()
		require.Contains(t, body, "Приложение работает в режиме «Только Обзор»")
		require.NotContains(t, body, "Причина:")
		require.NotContains(t, body, "Начальный вход в qBittorrent не удался")
		require.NotContains(t, body, "stale failure should not leak")
	})

	t.Run("restricted reason activates mode and escapes custom detail", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionConnected

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:           info,
			OverviewOnlyReason: OverviewOnlyReasonRestricted,
			OverviewOnlyDetail: "Локальный запуск <test>",
		})
		require.NoError(t, err)

		ovRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, ovRec.Code)
		require.Contains(t, ovRec.Body.String(), "Режим «Только Обзор»:")
		require.Contains(t, ovRec.Body.String(), "Локальный запуск &lt;test&gt;")
		require.NotContains(t, ovRec.Body.String(), "Локальный запуск <test>")

		unavailRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/downloads")
		require.Equal(t, http.StatusServiceUnavailable, unavailRec.Code)
		body := unavailRec.Body.String()
		require.Contains(t, body, "Приложение работает в режиме «Только Обзор»")
		require.Contains(t, body, "Причина: Локальный запуск &lt;test&gt;")
		require.NotContains(t, body, "Локальный запуск <test>")
		require.NotContains(t, body, "Начальный вход в qBittorrent не удался")
	})
}
