package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
)

const (
	orphanBrowserAppVersion = "v9.8.7-orphan-browser"
	orphanBrowserSerialID   = "orphan-serial-e2e-1"
	orphanBrowserSerialHash = "orphanserialhash1"
	orphanBrowserTitle      = "Ghost Show"
	orphanBrowserSubtitle   = "S01"
	orphanBrowserNFOFile    = "tvshow.nfo"
	orphanBrowserPosterFile = "poster.jpg"
	orphanBrowserMediaFile  = "Episode 01.mkv"
	orphanBrowserMediaData  = "media-episode-payload"
)

type orphanBrowserDOM struct {
	Pathname          string `json:"pathname"`
	BodyText          string `json:"bodyText"`
	ScriptCount       int    `json:"scriptCount"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	NavItemCount      int    `json:"navItemCount"`
	CheckboxCount     int    `json:"checkboxCount"`
	ConfirmHref       string `json:"confirmHref"`
	ConfirmLabel      string `json:"confirmLabel"`
	SubmitLabel       string `json:"submitLabel"`
}

// TestOrphanRevisionBuiltBinaryBrowserSmoke verifies task 5.2 of orphan-handling:
// the compiled zamazka binary runs under a non-empty base_path with
// data.orphan_scan_min = 0 and an empty qBittorrent torrent list, then executes
// the end-to-end flow in an isolated browser:
// Overview -> bottom nav "Потеряшки" -> "Проверить сейчас" (POST /orphans/scan) ->
// orphan card with tvshow.nfo and poster.jpg -> "Удалить остатки и историю…" ->
// confirmation screen without checkbox -> submit "Удалить остатки и историю" ->
// outcome "Запись удалена из истории", external files deleted, Episode 01.mkv
// preserved on disk, empty state "Потеряшек нет", and SQLite record removed.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestOrphanRevisionBuiltBinaryBrowserSmoke$' -count=1 -v
func TestOrphanRevisionBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	seriesSaveDir := t.TempDir()
	nfoPath := filepath.Join(seriesSaveDir, orphanBrowserNFOFile)
	posterPath := filepath.Join(seriesSaveDir, orphanBrowserPosterFile)
	mediaPath := filepath.Join(seriesSaveDir, orphanBrowserMediaFile)

	require.NoError(t, os.WriteFile(nfoPath, []byte("<tvshow><title>Ghost Show</title></tvshow>"), 0o600))
	require.NoError(t, os.WriteFile(posterPath, []byte("fake-jpeg-poster"), 0o600))
	require.NoError(t, os.WriteFile(mediaPath, []byte(orphanBrowserMediaData), 0o600))

	qb := newOrphanBrowserQBStub(t, seriesSaveDir)
	binPath := buildWelcomeTestBinary(t, orphanBrowserAppVersion)
	cfg := writeE2EConfigFixture(t, qb.URL, false, domain.StrategyFlatRename)
	disableOrphanScheduleInConfig(t, cfg.configPath)
	seedOrphanSerialHistory(t, cfg.dataDir, seriesSaveDir, nfoPath, posterPath)

	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, applyBrowserTimeout)
	defer cancelActions()

	origin := fmt.Sprintf("http://%s:%d", webListenHost, cfg.port)
	baseURL := origin + e2eBasePath
	expectedCSS := baseURL + "/static/bulma.min.css"
	orphansPath := e2eBasePath + "/orphans"
	scanPath := orphansPath + "/scan"
	confirmPath := orphansPath + "/serial/" + orphanBrowserSerialID + "/confirm"
	deletePath := orphansPath + "/serial/" + orphanBrowserSerialID + "/delete"

	readOrphanDOM := func() orphanBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[orphanBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const confirmLink = document.querySelector('a[href$="/confirm"]');
			const submitBtn = document.querySelector('form[action$="/delete"] button[type="submit"]');
			return {
				pathname: document.location.pathname,
				bodyText: document.body?.innerText || "",
				scriptCount: document.querySelectorAll("script").length,
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
				navItemCount: document.querySelectorAll(".app-bottom-nav a").length,
				checkboxCount: document.querySelectorAll('input[type="checkbox"]').length,
				confirmHref: confirmLink ? (confirmLink.getAttribute("href") || "") : "",
				confirmLabel: confirmLink ? (confirmLink.textContent || "").trim() : "",
				submitLabel: submitBtn ? (submitBtn.textContent || "").trim() : ""
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	assertStylesAndNoScripts := func(snap *orphanBrowserDOM) {
		t.Helper()
		require.Zero(t, snap.ScriptCount)
		require.Equal(t, 1, snap.StylesheetCount)
		require.Equal(t, expectedCSS, snap.StylesheetHref)
		require.Positive(t, snap.StylesheetRuleLen)
	}

	// 1. «Обзор» -> 4-й пункт нижнего меню «Потеряшки».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	overviewSnap := readOrphanDOM()
	assertStylesAndNoScripts(&overviewSnap)
	require.Equal(t, 4, overviewSnap.NavItemCount)

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+orphansPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+orphansPath+`"][aria-current="page"]`)))
	initialListSnap := readOrphanDOM()
	assertStylesAndNoScripts(&initialListSnap)
	require.Equal(t, orphansPath, initialListSnap.Pathname)
	require.Equal(t, 4, initialListSnap.NavItemCount)
	require.Contains(t, initialListSnap.BodyText, "orphan_scan_min = 0")
	require.Contains(t, initialListSnap.BodyText, "Потеряшек нет")

	// 2. Ручная проверка («Проверить сейчас») -> карточка потеряшки с tvshow.nfo и poster.jpg.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+scanPath+`"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+confirmPath+`"]`)))
	scannedSnap := readOrphanDOM()
	assertStylesAndNoScripts(&scannedSnap)
	require.Contains(t, scannedSnap.BodyText, "Проверка завершена")
	require.Contains(t, scannedSnap.BodyText, orphanBrowserTitle)
	require.Contains(t, scannedSnap.BodyText, orphanBrowserNFOFile)
	require.Contains(t, scannedSnap.BodyText, orphanBrowserPosterFile)
	require.NotContains(t, scannedSnap.BodyText, orphanBrowserMediaFile)
	require.Equal(t, confirmPath, scannedSnap.ConfirmHref)
	require.Equal(t, "Удалить остатки и историю…", scannedSnap.ConfirmLabel)

	// 3. Экран подтверждения: перечислены внешние файлы, чекбокса нет.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+confirmPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`form[action="`+deletePath+`"]`)))
	confirmSnap := readOrphanDOM()
	assertStylesAndNoScripts(&confirmSnap)
	require.Equal(t, confirmPath, confirmSnap.Pathname)
	require.Zero(t, confirmSnap.CheckboxCount)
	require.Contains(t, confirmSnap.BodyText, orphanBrowserTitle)
	require.Contains(t, confirmSnap.BodyText, orphanBrowserNFOFile)
	require.Contains(t, confirmSnap.BodyText, orphanBrowserPosterFile)
	require.NotContains(t, confirmSnap.BodyText, orphanBrowserMediaFile)
	require.Equal(t, "Удалить остатки и историю", confirmSnap.SubmitLabel)

	// 4. Подтверждение удаления -> исход «Запись удалена из истории».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+deletePath+`"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[role="status"]`)))
	outcomeSnap := readOrphanDOM()
	assertStylesAndNoScripts(&outcomeSnap)
	require.Equal(t, deletePath, outcomeSnap.Pathname)
	require.Contains(t, outcomeSnap.BodyText, "Очистка завершена")
	require.Contains(t, outcomeSnap.BodyText, "Запись удалена из истории")

	// 5. Возврат в «Потеряшки» -> пустое состояние «Потеряшек нет».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+orphansPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+orphansPath+`"][aria-current="page"]`)))
	emptySnap := readOrphanDOM()
	assertStylesAndNoScripts(&emptySnap)
	require.Equal(t, orphansPath, emptySnap.Pathname)
	require.Contains(t, emptySnap.BodyText, "Потеряшек нет")
	require.NotContains(t, emptySnap.BodyText, orphanBrowserTitle)

	require.NoError(t, closeBrowser())
	assertOrphanBrowserNetworkRequests(t, cfg.port, scanPath, deletePath, captured())
	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)

	// 6. Внешние файлы удалены, медиафайл остался на диске нетронутым.
	_, err := os.Stat(nfoPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(posterPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	//nolint:gosec // G304: test reads temporary media file inside t.TempDir()
	gotMedia, err := os.ReadFile(mediaPath)
	require.NoError(t, err)
	require.Equal(t, orphanBrowserMediaData, string(gotMedia))

	// 7. Запись удалена из SQLite.
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(cfg.dataDir, discardLogger)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, discardLogger)

	completed, err := repo.ListCompleted(t.Context(), domain.CategorySerial)
	require.NoError(t, err)
	require.Empty(t, completed)

	orphans, err := repo.ListOrphanedCompleted(t.Context())
	require.NoError(t, err)
	require.Empty(t, orphans)
}

func newOrphanBrowserQBStub(t *testing.T, saveDir string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == e2eQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"e2e-series-pending":{"name":"e2e-series-pending","savePath":%q},
				"e2e-series-enriched":{"name":"e2e-series-enriched","savePath":%q},
				"e2e-movies-pending":{"name":"e2e-movies-pending","savePath":%q},
				"e2e-movies-enriched":{"name":"e2e-movies-enriched","savePath":%q},
				"e2e-anime-pending":{"name":"e2e-anime-pending","savePath":%q},
				"e2e-anime-enriched":{"name":"e2e-anime-enriched","savePath":%q}
			}`, saveDir, saveDir, saveDir, saveDir, saveDir, saveDir)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func disableOrphanScheduleInConfig(t *testing.T, configPath string) {
	t.Helper()
	//nolint:gosec // G304: test edits temporary config.toml inside t.TempDir()
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)
	require.Contains(t, content, "orphan_scan_min = 10")
	content = strings.Replace(content, "orphan_scan_min = 10", "orphan_scan_min = 0", 1)
	//nolint:gosec // G703: test writes temporary config.toml inside t.TempDir()
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
}

func seedOrphanSerialHistory(t *testing.T, dataDir, saveDir, nfoPath, posterPath string) {
	t.Helper()
	ctx := t.Context()

	captureScope := domain.HistoryScope{
		Root: saveDir,
		Paths: []domain.HistoryPath{
			{Path: nfoPath, Kind: domain.ArtifactNFOFile},
			{Path: posterPath, Kind: domain.ArtifactPosterFile},
		},
		PrivateDirs: []string{saveDir},
	}
	evidence, err := historyfs.New().Capture(ctx, &captureScope)
	require.NoError(t, err)
	require.Len(t, evidence.Items, 2)
	require.Equal(t, domain.HistoryPathPresent, evidence.Items[0].State)
	require.Equal(t, domain.HistoryPathPresent, evidence.Items[1].State)

	nfoIdentity := evidence.Items[0].Identity
	posterIdentity := evidence.Items[1].Identity

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(dataDir, discardLogger)
	require.NoError(t, err)
	repo := db.NewRepository(store, discardLogger)

	serialRow := &domain.Serial{
		ID:          orphanBrowserSerialID,
		TorrentHash: orphanBrowserSerialHash,
		Title:       orphanBrowserTitle,
		Mode:        "auto",
		SavePath:    saveDir,
	}
	fact := &domain.EnrichmentFact{
		CompletedAt: time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC),
		Category:    "e2e-series-enriched",
		Steps:       []string{"rename files", "set category"},
		SourcePath:  saveDir,
		Summary: domain.HistorySummaryData{
			Title:           orphanBrowserTitle,
			Subtitle:        orphanBrowserSubtitle,
			BasePath:        saveDir,
			EpisodeCount:    1,
			FirstTargetName: orphanBrowserMediaFile,
			LastTargetName:  orphanBrowserMediaFile,
			HasPoster:       true,
			HasNFO:          true,
		},
		Files: []domain.HistoryFactFile{
			{Kind: domain.ArtifactNFOFile, Path: nfoPath, Identity: nfoIdentity},
			{Kind: domain.ArtifactPosterFile, Path: posterPath, Identity: posterIdentity},
		},
		Scopes: []domain.HistoryScope{{
			Root: saveDir,
			Paths: []domain.HistoryPath{
				{Path: nfoPath, Kind: domain.ArtifactNFOFile, Identity: nfoIdentity},
				{Path: posterPath, Kind: domain.ArtifactPosterFile, Identity: posterIdentity},
			},
			PrivateDirs: []string{saveDir},
		}},
	}

	_, err = repo.SaveCompletedSerial(ctx, serialRow, fact)
	require.NoError(t, err)
	require.NoError(t, store.Close())
}

func assertOrphanBrowserNetworkRequests(
	t *testing.T,
	port int,
	scanPath string,
	deletePath string,
	requests []string,
) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + e2eBasePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+origin+scanPath)
	require.Contains(t, requests, "POST "+origin+deletePath)
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}
