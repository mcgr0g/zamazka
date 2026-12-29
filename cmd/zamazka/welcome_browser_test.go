package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

const (
	e2eAppVersion       = "v9.8.7-browser"
	e2eBasePath         = "/custom-prefix"
	e2eBuildLimit       = 60 * time.Second
	e2eReadyLimit       = 10 * time.Second
	e2eExitLimit        = 8 * time.Second
	e2eDialTimeout      = 300 * time.Millisecond
	e2eQBLoginPath      = "/api/v2/auth/login"
	e2eQBCategoriesPath = "/api/v2/torrents/categories"
	aboutBlankURL       = "about:blank"
)

type welcomeBrowserDOM struct {
	Title              string `json:"title"`
	H1                 string `json:"h1"`
	BodyText           string `json:"bodyText"`
	DiagnosticsText    string `json:"diagnosticsText"`
	InteractiveCount   int    `json:"interactiveCount"`
	StylesheetCount    int    `json:"stylesheetCount"`
	StylesheetHref     string `json:"stylesheetHref"`
	StylesheetRuleLen  int    `json:"stylesheetRuleLen"`
	BoxPaddingTop      string `json:"boxPaddingTop"`
	BoxBorderRadius    string `json:"boxBorderRadius"`
	BoxShadow          string `json:"boxShadow"`
	SuccessBannerCount int    `json:"successBannerCount"`
}

type e2eBinaryConfig struct {
	configDir  string
	configPath string
	configRaw  []byte
	configStat os.FileInfo
	dataDir    string
	logPath    string
	port       int
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type e2eProcess struct {
	cmd     *exec.Cmd
	output  *syncLogBuffer
	done    chan struct{}
	waitErr error
}

// TestWelcomeBuiltBinaryBrowserSmoke verifies task 5: the compiled zamazka
// binary runs in process isolation under a non-empty base path, renders the
// read-only overview in an isolated Chrome/Chromium browser with embedded Bulma
// CSS and zero external requests for both failed and successful startup logins,
// does not re-login or modify TOML on reloads, rejects history failures and
// occupied ports, and closes the HTTP listener on SIGTERM.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestWelcomeBuiltBinaryBrowserSmoke$' -count=1 -v
func TestWelcomeBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	binPath := buildWelcomeTestBinary(t, e2eAppVersion)

	t.Run("failed qBittorrent login keeps settings visible with embedded CSS and zero external requests", func(t *testing.T) {
		var logins atomic.Int32
		var categoryFetches atomic.Int32
		qbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == e2eQBCategoriesPath {
				categoryFetches.Add(1)
			}
			if r.Method != http.MethodPost || r.URL.Path != e2eQBLoginPath {
				t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			logins.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "raw-secret-response")
		}))
		defer qbStub.Close()

		cfg := writeE2EConfigFixture(t, qbStub.URL, true, domain.StrategyRemux)
		proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

		snap, netReqs := inspectWelcomeInIsolatedBrowser(t, cfg.port, e2eBasePath, true)
		assertCommonWelcomeDOM(t, &snap, cfg.port, e2eBasePath, qbStub.URL, "Да", "переупаковка (remux)")
		require.Contains(t, snap.DiagnosticsText, "не выполнен")
		require.Contains(t, snap.DiagnosticsText, "qBittorrent authentication failed")
		require.Contains(t, snap.BodyText, "не получено")
		require.NotContains(t, snap.BodyText, "подтверждён при запуске")
		require.NotContains(t, snap.BodyText, "raw-secret-response")
		require.Zero(t, snap.SuccessBannerCount)
		assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, netReqs)

		// Reloading and second opening happened inside inspectWelcomeInIsolatedBrowser;
		// qBittorrent must only see the single startup attempt and TOML stays intact.
		require.Equal(t, int32(1), logins.Load())
		require.Zero(t, categoryFetches.Load())
		assertFileUnchanged(t, cfg.configPath, cfg.configRaw, cfg.configStat)

		stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)
	})

	t.Run("successful qBittorrent login renders connected status without repeat logins", func(t *testing.T) {
		var logins atomic.Int32
		var categoryFetches atomic.Int32
		qbStub := newConnectedWelcomeQBStub(t, &logins, &categoryFetches)
		defer qbStub.Close()

		cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyFlatRename)
		proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

		snap, netReqs := inspectWelcomeInIsolatedBrowser(t, cfg.port, e2eBasePath, true)
		assertCommonWelcomeDOM(t, &snap, cfg.port, e2eBasePath, qbStub.URL, "Нет", "flat-rename")
		require.Contains(t, snap.DiagnosticsText, "подтверждён при запуске")
		require.Equal(t, 1, snap.SuccessBannerCount)
		require.NotContains(t, snap.BodyText, "e2e-secret-cookie")
		for _, wantPath := range []string{
			"/e2e-paths/series-pending",
			"/e2e-paths/series-enriched",
			"/e2e-paths/movies-pending",
			"/e2e-paths/movies-enriched",
			"/e2e-paths/anime-pending",
			"/e2e-paths/anime-enriched",
		} {
			require.Contains(t, snap.BodyText, wantPath)
		}
		assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, netReqs)

		fetchesAfterBrowser := categoryFetches.Load()
		require.Equal(t, int32(2), fetchesAfterBrowser)

		headReq, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodHead,
			fmt.Sprintf("http://%s:%d%s/", webListenHost, cfg.port, e2eBasePath),
			http.NoBody,
		)
		require.NoError(t, err)
		headResp, err := http.DefaultClient.Do(headReq)
		require.NoError(t, err)
		require.NoError(t, headResp.Body.Close())
		require.Equal(t, http.StatusOK, headResp.StatusCode)
		require.Equal(t, fetchesAfterBrowser, categoryFetches.Load(), "HEAD overview must not fetch qBittorrent categories")

		require.Equal(t, int32(1), logins.Load())
		assertFileUnchanged(t, cfg.configPath, cfg.configRaw, cfg.configStat)

		stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)
	})

	t.Run("history failure prevents opening HTTP overview", func(t *testing.T) {
		var requests atomic.Int32
		qbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		defer qbStub.Close()

		cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyFlatRename)
		badDataPath := filepath.Join(t.TempDir(), "history-as-file")
		require.NoError(t, os.WriteFile(badDataPath, []byte("not-a-dir"), 0600))

		proc := startE2EBinary(t, binPath, cfg.configDir, badDataPath)
		err := waitProcessExit(t, proc)
		require.Error(t, err)
		require.Zero(t, requests.Load())
		assertPortClosed(t, cfg.port)
		require.Contains(t, proc.output.String(), "failed to initialize database")
	})

	t.Run("occupied web port is reported as Web UI failure", func(t *testing.T) {
		qbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == e2eQBLoginPath {
				http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "ok", Path: "/"})
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer qbStub.Close()

		cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyFlatRename)
		occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(webListenHost, strconv.Itoa(cfg.port)))
		require.NoError(t, err)
		defer func() { _ = occupied.Close() }()

		proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		err = waitProcessExit(t, proc)
		require.Error(t, err)
		out := proc.output.String()
		require.Contains(t, out, "failed to start web UI")
		require.Contains(t, out, strconv.Itoa(cfg.port))
		require.NotContains(t, strings.ToLower(out), "qbittorrent")
	})
}

func buildWelcomeTestBinary(t *testing.T, version string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "zamazka-test")
	ctx, cancel := context.WithTimeout(t.Context(), e2eBuildLimit)
	defer cancel()

	ldflags := fmt.Sprintf("-X 'main.appVersion=%s'", version)
	//nolint:gosec // G204: test builds the repository's cmd/zamazka package into t.TempDir()
	cmd := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", binPath, ".")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build cmd/zamazka failed:\n%s", string(out))
	return binPath
}

func writeE2EConfigFixture(
	t *testing.T,
	qbAddress string,
	sslIgnore bool,
	strategy domain.AnimeStrategy,
) e2eBinaryConfig {
	t.Helper()
	baseDefaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	require.NoError(t, err)

	content := string(baseDefaults)
	replacements := []struct{ oldVal, newVal string }{
		{`address = "http://127.0.0.1:8080"`, fmt.Sprintf("address = %q", qbAddress)},
		{`ssl_ignore = false`, fmt.Sprintf("ssl_ignore = %t", sslIgnore)},
		{`category_series_pending = "sonarr"`, `category_series_pending = "e2e-series-pending"`},
		{`category_series_enriched = "series"`, `category_series_enriched = "e2e-series-enriched"`},
		{`category_movie_pending = "radarr"`, `category_movie_pending = "e2e-movies-pending"`},
		{`category_movie_enriched = "movie"`, `category_movie_enriched = "e2e-movies-enriched"`},
		{`category_anime_pending = "ani-raw"`, `category_anime_pending = "e2e-anime-pending"`},
		{`category_anime_enriched = "ani-ready"`, `category_anime_enriched = "e2e-anime-enriched"`},
		{`strategy = "flat_rename"`, fmt.Sprintf("strategy = %q", string(strategy))},
		{`base_path = "/zamazka"`, fmt.Sprintf("base_path = %q", e2eBasePath)},
	}
	for _, item := range replacements {
		require.Contains(t, content, item.oldVal, "missing expected default line %s", item.oldVal)
		content = strings.Replace(content, item.oldVal, item.newVal, 1)
	}

	port := reserveLoopbackPort(t)
	content = strings.Replace(content, `port = 20260`, fmt.Sprintf("port = %d", port), 1)

	configDir := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "data")
	logPath := filepath.Join(t.TempDir(), "logs", "zamazka.log")
	content = fmt.Sprintf("LOG_FILE = %q\n", logPath) + content

	configPath := filepath.Join(configDir, "config.toml")
	raw := []byte(content)

	//nolint:gosec // G703: тестовый config.toml в t.TempDir()
	require.NoError(t, os.WriteFile(configPath, raw, 0600))
	stat, err := os.Stat(configPath)
	require.NoError(t, err)

	return e2eBinaryConfig{
		configDir:  configDir,
		configPath: configPath,
		configRaw:  raw,
		configStat: stat,
		dataDir:    dataDir,
		logPath:    logPath,
		port:       port,
	}
}

func startE2EBinary(t *testing.T, binPath, configDir, dataDir string) *e2eProcess {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binPath)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"HOME=" + t.TempDir(),
		"CONFIG_DIR=" + configDir,
		"DATA_DIR=" + dataDir,
	}
	var out syncLogBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	require.NoError(t, cmd.Start())
	proc := &e2eProcess{
		cmd:    cmd,
		output: &out,
		done:   make(chan struct{}),
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.done)
	}()

	t.Cleanup(func() {
		if proc.cmd.Process == nil {
			return
		}
		select {
		case <-proc.done:
			return
		default:
		}
		_ = proc.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-proc.done:
		case <-time.After(e2eExitLimit):
			_ = proc.cmd.Process.Kill()
			<-proc.done
		}
	})

	return proc
}

//nolint:unparam // параметр needle сохранён для переиспользования хелпера в e2e-тестах
func waitForE2ELog(t *testing.T, logPath string, proc *e2eProcess, needle string) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(e2eReadyLimit)
	defer deadline.Stop()

	for {
		select {
		case <-proc.done:
			t.Fatalf("binary exited prematurely (%v);\noutput:\n%s", proc.waitErr, proc.output.String())
		case <-deadline.C:
			t.Fatalf("timed out waiting for %q in %s;\noutput:\n%s", needle, logPath, proc.output.String())
		case <-ticker.C:
			//nolint:gosec // G304: test reads temporary log file inside t.TempDir()
			raw, err := os.ReadFile(logPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			require.NoError(t, err)
			if strings.Contains(string(raw), needle) {
				return
			}
		}
	}
}

func waitProcessExit(t *testing.T, proc *e2eProcess) error {
	t.Helper()
	select {
	case <-proc.done:
		return proc.waitErr
	case <-time.After(e2eExitLimit):
		t.Fatalf("binary did not exit within %s;\noutput:\n%s", e2eExitLimit, proc.output.String())
		return nil
	}
}

func stopE2EBinaryAndVerifyClosed(t *testing.T, proc *e2eProcess, port int) {
	t.Helper()
	require.NoError(t, proc.cmd.Process.Signal(syscall.SIGTERM))
	require.NoError(t, waitProcessExit(t, proc), "binary output:\n%s", proc.output.String())
	assertPortClosed(t, port)
}

func assertPortClosed(t *testing.T, port int) {
	t.Helper()
	addr := net.JoinHostPort(webListenHost, strconv.Itoa(port))
	conn, err := (&net.Dialer{Timeout: e2eDialTimeout}).DialContext(t.Context(), "tcp", addr)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("expected HTTP listener on %s to be closed", addr)
	}
}

func inspectWelcomeInIsolatedBrowser(t *testing.T, port int, basePath string, reloadAfterOpen bool) (dom welcomeBrowserDOM, captured []string) {
	t.Helper()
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

	actionCtx, actionCancel := context.WithTimeout(browserCtx, browserTestTimeout)
	defer actionCancel()

	_, err := chromedp.Call(actionCtx, network.Enable, network.EnableParams{})
	require.NoError(t, err)

	baseURL := fmt.Sprintf("http://%s:%d%s", webListenHost, port, basePath)
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))

	if reloadAfterOpen {
		require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL+"/")))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	}

	dom, err = chromedp.Run(actionCtx, chromedp.Evaluate[welcomeBrowserDOM](`(() => {
		const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
		const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
		const box = document.querySelector(".box");
		const boxStyle = box ? getComputedStyle(box) : null;
		const diag = document.querySelector('[aria-labelledby="diagnostics-heading"]');
		return {
			title: document.title,
			h1: document.querySelector("h1")?.textContent?.trim() || "",
			bodyText: document.body?.innerText || "",
			diagnosticsText: diag ? diag.innerText : "",
			interactiveCount: document.querySelectorAll("form, input, textarea, select, button, script").length,
			stylesheetCount: linkSheets.length,
			stylesheetHref: sheet?.href || "",
			stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
			boxPaddingTop: boxStyle ? boxStyle.paddingTop : "",
			boxBorderRadius: boxStyle ? boxStyle.borderRadius : "",
			boxShadow: boxStyle ? boxStyle.boxShadow : "",
			successBannerCount: document.querySelectorAll(".notification.is-success").length
		};
	})()`))
	require.NoError(t, err)
	require.NoError(t, closeBrowser())

	netMu.Lock()
	captured = append([]string(nil), requests...)
	netMu.Unlock()
	return dom, captured
}

func assertCommonWelcomeDOM(
	t *testing.T,
	snap *welcomeBrowserDOM,
	port int,
	basePath, qbURL, tlsLabel, strategyLabel string,
) {
	t.Helper()
	require.Equal(t, "Обзор состояния и настроек — zamazka", snap.Title)
	require.Equal(t, "zamazka — обзор состояния и настроек", snap.H1)
	require.Zero(t, snap.InteractiveCount)

	expectedCSS := fmt.Sprintf("http://%s:%d%s/static/bulma.min.css", webListenHost, port, basePath)
	require.Equal(t, 1, snap.StylesheetCount)
	require.Equal(t, expectedCSS, snap.StylesheetHref)
	require.Positive(t, snap.StylesheetRuleLen)
	require.NotEqual(t, "0px", snap.BoxPaddingTop)
	require.NotEqual(t, "0px", snap.BoxBorderRadius)
	require.NotEqual(t, "none", snap.BoxShadow)

	for _, want := range []string{
		e2eAppVersion,
		qbURL,
		tlsLabel,
		"e2e-series-pending", "e2e-series-enriched",
		"e2e-movies-pending", "e2e-movies-enriched",
		"e2e-anime-pending", "e2e-anime-enriched",
		strategyLabel,
		"zamazano",
		"ручной выбор (manual)",
		"Выключен",
	} {
		require.Contains(t, snap.BodyText, want)
	}
}

//nolint:unparam // параметр basePath сохранён для переиспользования хелпера в e2e-тестах
func assertOnlyPrefixLoopbackRequests(t *testing.T, port int, basePath string, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + basePath
	faviconURL := origin + "/favicon.ico"
	require.Contains(t, requests, "GET "+baseURL)
	require.Contains(t, requests, "GET "+baseURL+"/")
	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}

func assertFileUnchanged(t *testing.T, path string, expected []byte, before os.FileInfo) {
	t.Helper()
	//nolint:gosec // G304: test reads temporary config file inside t.TempDir()
	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	after, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, bytes.Equal(expected, actual))
	require.True(t, os.SameFile(before, after))
	require.Equal(t, before.Mode(), after.Mode())
	require.True(t, before.ModTime().Equal(after.ModTime()))
}

func newConnectedWelcomeQBStub(t *testing.T, logins, categoryFetches *atomic.Int32) *httptest.Server {
	t.Helper()
	const categoriesJSON = `{
		"e2e-series-pending":{"name":"e2e-series-pending","savePath":"/e2e-paths/series-pending"},
		"e2e-series-enriched":{"name":"e2e-series-enriched","savePath":"/e2e-paths/series-enriched"},
		"e2e-movies-pending":{"name":"e2e-movies-pending","savePath":"/e2e-paths/movies-pending"},
		"e2e-movies-enriched":{"name":"e2e-movies-enriched","savePath":"/e2e-paths/movies-enriched"},
		"e2e-anime-pending":{"name":"e2e-anime-pending","savePath":"/e2e-paths/anime-pending"},
		"e2e-anime-enriched":{"name":"e2e-anime-enriched","savePath":"/e2e-paths/anime-enriched"}
	}`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == e2eQBLoginPath:
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-secret-cookie", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == e2eQBCategoriesPath:
			cookie, err := r.Cookie("e2e-sid")
			if err != nil || cookie.Value != "e2e-secret-cookie" {
				t.Errorf("categories request missing expected session cookie: %v", err)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			categoryFetches.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, categoriesJSON)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			cookie, err := r.Cookie("e2e-sid")
			if err != nil || cookie.Value != "e2e-secret-cookie" {
				t.Errorf("torrents info request missing expected session cookie: %v", err)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}
