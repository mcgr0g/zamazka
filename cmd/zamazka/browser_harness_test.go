package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

const (
	browserTestEnv   = "ZAMAZKA_BROWSER_TEST"
	browserHeadedEnv = "ZAMAZKA_BROWSER_HEADED"
	browserBinEnv    = "ZAMAZKA_BROWSER_BIN"
	browserNoSandbox = "ZAMAZKA_BROWSER_NO_SANDBOX"

	browserTestTimeout = 20 * time.Second
	browserStopTimeout = 5 * time.Second

	webListenHost              = "127.0.0.1"
	testReadyTimeout           = 2 * time.Second
	testTorrentsFilesPath      = "/api/v2/torrents/files"
	testTorrentsCategoriesPath = "/api/v2/torrents/categories"
)

type domSnapshot struct {
	Title string `json:"title"`
	H1    string `json:"h1"`
	Bg    string `json:"bg"`
}

// TestWelcomeBrowserHarness verifies task 1.3: a clean isolated Chrome/Chromium
// instance (without user profile or extensions) opens a temporary loopback
// test page, loads its local CSS with zero external requests, and shuts down
// cleanly together with temporary resources.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 go test ./cmd/zamazka -run '^TestWelcomeBrowserHarness$' -count=1 -v
func TestWelcomeBrowserHarness(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	var (
		mu         sync.Mutex
		serverReqs []string
	)
	baseURL := startTempLoopbackServer(t, newProbeMux(&mu, &serverReqs))
	browserCtx, closeBrowser := newIsolatedBrowserContext(t)

	var (
		netMu   sync.Mutex
		netReqs []string
	)
	require.NoError(t, chromedp.Listen(browserCtx, func(ev any) {
		reqEv, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || reqEv.Request == nil || reqEv.Request.URL == "about:blank" {
			return
		}
		netMu.Lock()
		netReqs = append(netReqs, reqEv.Request.Method+" "+reqEv.Request.URL)
		netMu.Unlock()
	}))

	actionCtx, actionCancel := context.WithTimeout(browserCtx, browserTestTimeout)
	defer actionCancel()

	_, err := chromedp.Call(actionCtx, network.Enable, network.EnableParams{})
	require.NoError(t, err)
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL+"/probe/")))

	snapshot, err := chromedp.Run(actionCtx, chromedp.Evaluate[domSnapshot](`({
		title: document.title,
		h1: document.querySelector("#status")?.textContent || "",
		bg: getComputedStyle(document.body).backgroundColor
	})`))
	require.NoError(t, err)
	require.Equal(t, domSnapshot{Title: "Browser Harness Probe", H1: "Harness Ready", Bg: "rgb(18, 52, 86)"}, snapshot)

	verifyLoopbackRequests(t, baseURL, &mu, &serverReqs, &netMu, &netReqs)
	require.NoError(t, closeBrowser())
}

func newProbeMux(mu *sync.Mutex, serverReqs *[]string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /probe/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*serverReqs = append(*serverReqs, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Browser Harness Probe</title>
  <link rel="stylesheet" href="/probe/static/probe.css">
</head>
<body>
  <h1 id="status">Harness Ready</h1>
</body>
</html>`)
	})
	mux.HandleFunc("GET /probe/static/probe.css", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*serverReqs = append(*serverReqs, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = io.WriteString(w, `body { background-color: rgb(18, 52, 86); color: rgb(240, 244, 248); }`)
	})
	return mux
}

func verifyLoopbackRequests(t *testing.T, baseURL string, serverMu *sync.Mutex, serverReqs *[]string, netMu *sync.Mutex, netReqs *[]string) {
	t.Helper()
	serverMu.Lock()
	gotServerReqs := append([]string(nil), (*serverReqs)...)
	serverMu.Unlock()
	require.Contains(t, gotServerReqs, "GET /probe/")
	require.Contains(t, gotServerReqs, "GET /probe/static/probe.css")

	netMu.Lock()
	gotNetReqs := append([]string(nil), (*netReqs)...)
	netMu.Unlock()
	require.Contains(t, gotNetReqs, "GET "+baseURL+"/probe/")
	require.Contains(t, gotNetReqs, "GET "+baseURL+"/probe/static/probe.css")
	for _, req := range gotNetReqs {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		require.True(t, strings.HasPrefix(rawURL, baseURL+"/"), "unexpected external or extension request %q", req)
	}
}

func newIsolatedBrowserContext(t *testing.T) (browserCtx context.Context, closeBrowser func() error) {
	t.Helper()
	binPath, err := findBrowserBinary()
	require.NoError(t, err)

	profileDir := t.TempDir()
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(binPath),
		chromedp.UserDataDir(profileDir),
	)
	if os.Getenv(browserHeadedEnv) == "1" {
		opts = append(opts, chromedp.VisibleWindow)
	}
	if os.Getenv(browserNoSandbox) == "1" {
		opts = append(opts, chromedp.NoSandbox)
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(t.Context(), opts...)
	var browserCancel context.CancelFunc
	browserCtx, browserCancel = chromedp.NewContext(allocCtx)

	var (
		closeOnce sync.Once
		closeErr  error
	)
	closeBrowser = func() error {
		closeOnce.Do(func() {
			closeErr = chromedp.Cancel(browserCtx)
			browserCancel()
			allocCancel()
		})
		return closeErr
	}
	// Registered after t.TempDir() so LIFO cleanup stops Chrome before deleting profileDir.
	t.Cleanup(func() { _ = closeBrowser() })
	return browserCtx, closeBrowser
}

func findBrowserBinary() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv(browserBinEnv)); explicit != "" {
		cleanPath := filepath.Clean(explicit)
		info, err := os.Stat(cleanPath)
		if err != nil || info.IsDir() {
			return "", os.ErrNotExist
		}
		return cleanPath, nil
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	for _, macPath := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if info, err := os.Stat(macPath); err == nil && !info.IsDir() {
			return macPath, nil
		}
	}
	return "", errors.New("no Chrome or Chromium binary found in PATH or standard locations")
}

func startTempLoopbackServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: browserStopTimeout}
	done := make(chan error, 1)
	go func() {
		errServe := srv.Serve(listener)
		if errors.Is(errServe, http.ErrServerClosed) {
			errServe = nil
		}
		done <- errServe
	}()
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), browserStopTimeout)
		defer cancel()
		require.NoError(t, srv.Shutdown(shutdownCtx))
		require.NoError(t, <-done)
	})
	return "http://" + listener.Addr().String()
}

func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)
	port := addr.Port
	require.NoError(t, ln.Close())
	return port
}

func fetchHTTPText(t *testing.T, targetURL string) (status int, headers http.Header, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL, http.NoBody)
	require.NoError(t, err)
	resp, err := (&http.Client{Timeout: testReadyTimeout}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	rawBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Clone(), string(rawBody)
}

func assertCLINoSecrets(t *testing.T, stdout string, err error, secrets ...string) {
	t.Helper()
	message := stdout
	if err != nil {
		message += err.Error()
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(message, secret) {
			t.Fatal("command disclosed a secret or invalid environment value; output intentionally omitted")
		}
	}
}
