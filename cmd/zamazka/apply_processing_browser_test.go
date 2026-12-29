package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

const (
	applyBrowserAppVersion      = "v9.8.7-apply-browser"
	applyBrowserMovieHash       = "moviehash1"
	applyBrowserSeriesHash      = "serieshash1"
	applyBrowserMovieFile       = "Dune (2021).BDRip.mkv"
	applyBrowserSeriesEp1       = "Stranger.Things.S05E01.1080p.mkv"
	applyBrowserSeriesEp2       = "Stranger.Things.S05E02.1080p.mkv"
	applyBrowserRenameFilePath  = "/api/v2/torrents/renameFile"
	applyBrowserSetCategoryPath = "/api/v2/torrents/setCategory"

	applyBrowserTimeout = 30 * time.Second
)

type applyBrowserDOM struct {
	Title             string `json:"title"`
	BodyText          string `json:"bodyText"`
	StateKind         string `json:"stateKind"`
	StateText         string `json:"stateText"`
	ScriptCount       int    `json:"scriptCount"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	BoxPaddingTop     string `json:"boxPaddingTop"`
	BackHref          string `json:"backHref"`
	DownloadsHref     string `json:"downloadsHref"`
	EditAnalysisHref  string `json:"editAnalysisHref"`
}

type applyBrowserQBStub struct {
	mu            sync.Mutex
	server        *httptest.Server
	movieSaveDir  string
	seriesSaveDir string
	movieCategory string
	seriesCat     string
	renameCalls   []string
	setCatCalls   []string
}

// TestApplyProcessingDryRunAndApplyBrowserSmoke verifies task 4.2: the compiled
// zamazka binary runs under a non-empty base_path in an isolated browser, walks
// from movie and series analysis through DryRun to final Apply confirmation with
// zero <script> tags, embedded Bulma CSS, zero external requests, and valid
// return links under base_path.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestApplyProcessingDryRunAndApplyBrowserSmoke$' -count=1 -v
func TestApplyProcessingDryRunAndApplyBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	movieSaveDir := t.TempDir()
	seriesSaveDir := t.TempDir()
	qb := newApplyBrowserQBStub(t, movieSaveDir, seriesSaveDir)

	binPath := buildWelcomeTestBinary(t, applyBrowserAppVersion)
	cfg := writeE2EConfigFixture(t, qb.server.URL, false, domain.StrategyFlatRename)
	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	browserCtx, closeBrowser := newIsolatedBrowserContext(t)
	var (
		netMu    sync.Mutex
		requests []string
	)
	require.NoError(t, chromedp.Listen(browserCtx, func(ev any) {
		reqEv, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || reqEv.Request == nil || reqEv.Request.URL == aboutBlankURL {
			return
		}
		netMu.Lock()
		requests = append(requests, reqEv.Request.Method+" "+reqEv.Request.URL)
		netMu.Unlock()
	}))

	actionCtx, actionCancel := context.WithTimeout(browserCtx, applyBrowserTimeout)
	defer actionCancel()

	_, err := chromedp.Call(actionCtx, network.Enable, network.EnableParams{})
	require.NoError(t, err)

	baseURL := fmt.Sprintf("http://%s:%d%s", webListenHost, cfg.port, e2eBasePath)
	expectedCSS := baseURL + "/static/bulma.min.css"

	runMovieApplyBrowserFlow(t, actionCtx, baseURL, expectedCSS, cfg.dataDir, qb)
	runSeriesApplyBrowserFlow(t, actionCtx, baseURL, expectedCSS, cfg.dataDir, qb)

	require.NoError(t, closeBrowser())

	netMu.Lock()
	captured := append([]string(nil), requests...)
	netMu.Unlock()
	assertApplyBrowserNetworkRequests(t, cfg.port, e2eBasePath, captured)

	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)

	renames, setCats := qb.snapshotCalls()
	require.Equal(t, []string{
		applyBrowserMovieHash + ":" + applyBrowserMovieFile + "->Dune (2021).mkv",
		applyBrowserSeriesHash + ":" + applyBrowserSeriesEp1 + "->Stranger Things - S05E01.mkv",
		applyBrowserSeriesHash + ":" + applyBrowserSeriesEp2 + "->Stranger Things - S05E02.mkv",
	}, renames)
	require.Equal(t, []string{
		applyBrowserMovieHash + ":e2e-movies-enriched",
		applyBrowserSeriesHash + ":e2e-series-enriched",
	}, setCats)

	assertApplySQLiteRecords(t, cfg.dataDir, movieSaveDir, seriesSaveDir)
}

func runMovieApplyBrowserFlow(
	t *testing.T,
	ctx context.Context,
	baseURL, expectedCSS, dataDir string,
	qb *applyBrowserQBStub,
) {
	t.Helper()
	downloadsPath := e2eBasePath + "/downloads?type=kino"
	downloadsAnalyzePath := e2eBasePath + "/analysis?hash=" + applyBrowserMovieHash + "&type=kino"
	analysisPath := e2eBasePath + "/analysis?type=kino&hash=" + applyBrowserMovieHash

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(baseURL+"/downloads?type=kino")))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`a[href="`+downloadsAnalyzePath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`a[href="`+downloadsAnalyzePath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="success"]`)))

	analysisDOM := readApplyBrowserDOM(t, ctx, "kino", applyBrowserMovieHash)
	assertApplyPageBaseDOM(t, &analysisDOM, expectedCSS, downloadsPath)
	require.Contains(t, analysisDOM.StateText, "Распознано")
	require.Contains(t, analysisDOM.BodyText, "Dune (2021).mkv")

	// Submit DryRun from the analysis page.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`button[name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="dry_run"]`)))

	dryDOM := readApplyBrowserDOM(t, ctx, "kino", applyBrowserMovieHash)
	assertApplyPageBaseDOM(t, &dryDOM, expectedCSS, analysisPath)
	require.Equal(t, "dry_run", dryDOM.StateKind)
	require.Contains(t, dryDOM.StateText, "Пробный запуск (DryRun)")
	require.Contains(t, dryDOM.BodyText, applyBrowserMovieFile)
	require.Contains(t, dryDOM.BodyText, "Dune (2021).mkv")
	require.Contains(t, dryDOM.BodyText, "e2e-movies-pending")
	require.Contains(t, dryDOM.BodyText, "e2e-movies-enriched")
	require.Equal(t, downloadsPath, dryDOM.DownloadsHref)
	require.Equal(t, analysisPath, dryDOM.EditAnalysisHref)

	// Requirement 5.2: DryRun must not mutate qBittorrent or SQLite.
	renames, setCats := qb.snapshotCalls()
	require.Empty(t, renames)
	require.Empty(t, setCats)
	require.Equal(t, 0, countSQLiteRows(t, dataDir, "kino", applyBrowserMovieHash))

	// Confirm Apply from the DryRun screen.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`button[name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="completed"]`)))

	doneDOM := readApplyBrowserDOM(t, ctx, "kino", applyBrowserMovieHash)
	assertApplyPageBaseDOM(t, &doneDOM, expectedCSS, analysisPath)
	require.Equal(t, "completed", doneDOM.StateKind)
	require.Contains(t, doneDOM.StateText, "Готово")
	require.Contains(t, doneDOM.BodyText, "Dune (2021).mkv")
	require.Contains(t, doneDOM.BodyText, "e2e-movies-enriched")
	require.Equal(t, downloadsPath, doneDOM.DownloadsHref)
	require.Empty(t, doneDOM.EditAnalysisHref)

	// Verify the return link navigates back to downloads under base_path.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`a[href="`+downloadsPath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))
}

func runSeriesApplyBrowserFlow(
	t *testing.T,
	ctx context.Context,
	baseURL, expectedCSS, dataDir string,
	qb *applyBrowserQBStub,
) {
	t.Helper()
	downloadsPath := e2eBasePath + "/downloads?type=serial"
	downloadsAnalyzePath := e2eBasePath + "/analysis?hash=" + applyBrowserSeriesHash + "&type=serial"
	analysisPath := e2eBasePath + "/analysis?type=serial&hash=" + applyBrowserSeriesHash

	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(baseURL+"/downloads?type=serial")))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`a[href="`+downloadsAnalyzePath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`a[href="`+downloadsAnalyzePath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="success"]`)))

	analysisDOM := readApplyBrowserDOM(t, ctx, "serial", applyBrowserSeriesHash)
	assertApplyPageBaseDOM(t, &analysisDOM, expectedCSS, downloadsPath)
	require.Contains(t, analysisDOM.StateText, "Распознано")
	require.Contains(t, analysisDOM.BodyText, "Stranger Things - S05E01.mkv")

	// Submit DryRun from the series analysis page.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`button[name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="dry_run"]`)))

	dryDOM := readApplyBrowserDOM(t, ctx, "serial", applyBrowserSeriesHash)
	assertApplyPageBaseDOM(t, &dryDOM, expectedCSS, analysisPath)
	require.Equal(t, "dry_run", dryDOM.StateKind)
	require.Contains(t, dryDOM.StateText, "Пробный запуск (DryRun)")
	require.Contains(t, dryDOM.BodyText, "Stranger Things - S05E01.mkv")
	require.Contains(t, dryDOM.BodyText, "Stranger Things - S05E02.mkv")
	require.Contains(t, dryDOM.BodyText, "e2e-series-pending")
	require.Contains(t, dryDOM.BodyText, "e2e-series-enriched")
	require.Equal(t, downloadsPath, dryDOM.DownloadsHref)
	require.Equal(t, analysisPath, dryDOM.EditAnalysisHref)

	// Requirement 5.2: series DryRun must not add series renames or DB records.
	renames, setCats := qb.snapshotCalls()
	require.Len(t, renames, 1)
	require.Len(t, setCats, 1)
	require.Equal(t, 0, countSQLiteRows(t, dataDir, "serial", applyBrowserSeriesHash))

	// Confirm Apply from the DryRun screen.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`button[name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`[data-state="completed"]`)))

	doneDOM := readApplyBrowserDOM(t, ctx, "serial", applyBrowserSeriesHash)
	assertApplyPageBaseDOM(t, &doneDOM, expectedCSS, analysisPath)
	require.Equal(t, "completed", doneDOM.StateKind)
	require.Contains(t, doneDOM.StateText, "Готово")
	require.Contains(t, doneDOM.BodyText, "Stranger Things - S05E01.mkv")
	require.Contains(t, doneDOM.BodyText, "e2e-series-enriched")
	require.Equal(t, downloadsPath, doneDOM.DownloadsHref)
	require.Empty(t, doneDOM.EditAnalysisHref)

	// Verify the return link navigates back to series downloads under base_path.
	require.NoError(t, chromedp.Do(ctx, chromedp.Click(`a[href="`+downloadsPath+`"]`)))
	require.NoError(t, chromedp.Do(ctx, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))
}

func readApplyBrowserDOM(t *testing.T, ctx context.Context, contentType, hash string) applyBrowserDOM {
	t.Helper()
	downloadsHref := fmt.Sprintf("%s/downloads?type=%s", e2eBasePath, contentType)
	analysisHref := fmt.Sprintf("%s/analysis?type=%s&hash=%s", e2eBasePath, contentType, hash)

	script := fmt.Sprintf(`(() => {
		const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
		const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
		const box = document.querySelector(".box");
		const boxStyle = box ? getComputedStyle(box) : null;
		const stateEl = document.querySelector("[data-state]");
		const headerBack = document.querySelector("header.nested-header a");
		const downloadsLink = document.querySelector('a[href="%s"]');
		const editLinks = Array.from(document.querySelectorAll('a[href="%s"]')).filter((el) => !el.closest("header.nested-header"));
		return {
			title: document.title,
			bodyText: document.body?.innerText || "",
			stateKind: stateEl?.getAttribute("data-state") || "",
			stateText: stateEl?.innerText || "",
			scriptCount: document.querySelectorAll("script").length,
			stylesheetCount: linkSheets.length,
			stylesheetHref: sheet?.href || "",
			stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
			boxPaddingTop: boxStyle ? boxStyle.paddingTop : "",
			backHref: headerBack?.getAttribute("href") || "",
			downloadsHref: downloadsLink?.getAttribute("href") || "",
			editAnalysisHref: editLinks[0]?.getAttribute("href") || ""
		};
	})()`, downloadsHref, analysisHref)

	snap, err := chromedp.Run(ctx, chromedp.Evaluate[applyBrowserDOM](script))
	require.NoError(t, err)
	return snap
}

func assertApplyPageBaseDOM(t *testing.T, dom *applyBrowserDOM, expectedCSS, expectedBackHref string) {
	t.Helper()
	require.Zero(t, dom.ScriptCount, "server-rendered UI must contain zero <script> elements")
	require.Equal(t, 1, dom.StylesheetCount)
	require.Equal(t, expectedCSS, dom.StylesheetHref)
	require.Positive(t, dom.StylesheetRuleLen)
	require.NotEqual(t, "0px", dom.BoxPaddingTop)
	require.Equal(t, expectedBackHref, dom.BackHref)
}

func countSQLiteRows(t *testing.T, historyDir, table, hash string) int {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: filepath.Join(historyDir, "zamazka.db"), RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	conn, err := sql.Open("sqlite", uri.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	var query string
	switch table {
	case "kino":
		query = `SELECT COUNT(*) FROM kino WHERE torrent_hash = ?`
	case "serial":
		query = `SELECT COUNT(*) FROM serial WHERE torrent_hash = ?`
	default:
		t.Fatalf("unsupported table %q", table)
	}
	var count int
	require.NoError(t, conn.QueryRowContext(t.Context(), query, hash).Scan(&count))
	return count
}

func assertApplyBrowserNetworkRequests(t *testing.T, port int, basePath string, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + basePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+baseURL+"/analysis/apply")
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}

func assertApplySQLiteRecords(t *testing.T, dataDir, movieSaveDir, seriesSaveDir string) {
	t.Helper()
	store, err := db.New(dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, slog.New(slog.NewTextHandler(io.Discard, nil)))

	kino, err := repo.GetKinoByHash(t.Context(), applyBrowserMovieHash)
	require.NoError(t, err)
	require.True(t, kino.Applied)
	require.Equal(t, "Dune", kino.Title)
	require.Equal(t, "2021", kino.Year)
	require.Equal(t, filepath.Clean(movieSaveDir), kino.SavePath)
	require.NotEmpty(t, kino.PlanJSON)
	require.Equal(t, domain.ComputePlanDigest([]byte(kino.PlanJSON)), kino.PlanDigest)

	serial, err := repo.GetSerialByHash(t.Context(), applyBrowserSeriesHash)
	require.NoError(t, err)
	require.True(t, serial.Applied)
	require.Equal(t, "Stranger Things", serial.Title)
	require.Equal(t, filepath.Clean(seriesSaveDir), serial.SavePath)
	require.NotEmpty(t, serial.PlanJSON)
	require.Equal(t, domain.ComputePlanDigest([]byte(serial.PlanJSON)), serial.PlanDigest)
}

func newApplyBrowserQBStub(t *testing.T, movieSaveDir, seriesSaveDir string) *applyBrowserQBStub {
	t.Helper()
	stub := &applyBrowserQBStub{
		movieSaveDir:  movieSaveDir,
		seriesSaveDir: seriesSaveDir,
		movieCategory: "e2e-movies-pending",
		seriesCat:     "e2e-series-pending",
	}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			stub.handleGet(t, w, r)
		case http.MethodPost:
			stub.handlePost(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *applyBrowserQBStub) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case testTorrentsInfoPath:
		s.writeTorrentsInfo(t, w, r.URL.Query().Get("category"))
	case testTorrentsFilesPath:
		writeApplyBrowserTorrentFiles(t, w, r.URL.Query().Get("hash"))
	case testTorrentsCategoriesPath:
		s.mu.Lock()
		movieDir := s.movieSaveDir
		seriesDir := s.seriesSaveDir
		s.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{
			"e2e-movies-pending":{"name":"e2e-movies-pending","savePath":%q},
			"e2e-movies-enriched":{"name":"e2e-movies-enriched","savePath":%q},
			"e2e-series-pending":{"name":"e2e-series-pending","savePath":%q},
			"e2e-series-enriched":{"name":"e2e-series-enriched","savePath":%q}
		}`, movieDir, movieDir, seriesDir, seriesDir)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *applyBrowserQBStub) writeTorrentsInfo(t *testing.T, w http.ResponseWriter, cat string) {
	t.Helper()
	s.mu.Lock()
	movieCat := s.movieCategory
	seriesCat := s.seriesCat
	movieDir := s.movieSaveDir
	seriesDir := s.seriesSaveDir
	s.mu.Unlock()

	movieItem := qbtypes.Download{
		Hash:     applyBrowserMovieHash,
		Name:     "Dune (2021)",
		Category: movieCat,
		SavePath: movieDir,
		Size:     2112,
		NumFiles: 2,
		Progress: 1,
		State:    "uploading",
	}
	seriesItem := qbtypes.Download{
		Hash:     applyBrowserSeriesHash,
		Name:     "Stranger Things S05",
		Category: seriesCat,
		SavePath: seriesDir,
		Size:     2048,
		NumFiles: 2,
		Progress: 1,
		State:    "uploading",
	}

	var out []qbtypes.Download
	switch cat {
	case movieCat:
		out = append(out, movieItem)
	case seriesCat:
		out = append(out, seriesItem)
	case "":
		out = append(out, movieItem, seriesItem)
	}
	require.NoError(t, json.NewEncoder(w).Encode(out))
}

func writeApplyBrowserTorrentFiles(t *testing.T, w http.ResponseWriter, hash string) {
	t.Helper()
	var files []qbtypes.File
	switch hash {
	case applyBrowserMovieHash:
		files = []qbtypes.File{
			{Name: applyBrowserMovieFile, Size: 2048},
			{Name: "readme.txt", Size: 64},
		}
	case applyBrowserSeriesHash:
		files = []qbtypes.File{
			{Name: applyBrowserSeriesEp1, Size: 1024},
			{Name: applyBrowserSeriesEp2, Size: 1024},
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	require.NoError(t, json.NewEncoder(w).Encode(files))
}

func (s *applyBrowserQBStub) handlePost(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if r.URL.Path == e2eQBLoginPath {
		http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	require.NoError(t, r.ParseForm())

	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case applyBrowserRenameFilePath:
		s.renameCalls = append(s.renameCalls, r.PostForm.Get("hash")+":"+r.PostForm.Get("oldPath")+"->"+r.PostForm.Get("newPath"))
	case applyBrowserSetCategoryPath:
		hashes := r.PostForm.Get("hashes")
		cat := r.PostForm.Get("category")
		s.setCatCalls = append(s.setCatCalls, hashes+":"+cat)
		switch hashes {
		case applyBrowserMovieHash:
			s.movieCategory = cat
		case applyBrowserSeriesHash:
			s.seriesCat = cat
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, "Ok.")
}

func (s *applyBrowserQBStub) snapshotCalls() (renames, setCats []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.renameCalls...), append([]string(nil), s.setCatCalls...)
}
