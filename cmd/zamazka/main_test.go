package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/infra/config"
	"zamazka/internal/usecase/environment"
	"zamazka/internal/web"
)

func TestRunReturnsLogDirectoryError(t *testing.T) {
	dir := t.TempDir()
	history := filepath.Join(dir, "history")
	if err := os.WriteFile(history, nil, 0600); err != nil {
		t.Fatal(err)
	}
	defaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	contents := append([]byte(fmt.Sprintf("LOG_FILE = %q\n", filepath.Join(history, "app.log"))), defaults...)
	//nolint:gosec // G703: тестовый config.toml в t.TempDir()
	if writeErr := os.WriteFile(filepath.Join(dir, "config.toml"), contents, 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	err = run(t.Context())
	var cause *os.PathError
	if !errors.As(err, &cause) || cause.Path != history {
		t.Fatalf("expected filesystem error for %q, got %v", history, err)
	}
}

func TestRunStopsOnInvalidConfigBeforeOpeningHistoryOrConnecting(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	dir := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	path := filepath.Join(dir, "config.toml")
	defaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	valid := string(defaults)
	invalid := strings.Replace(valid, `remux_tag = "zamazano"`, `remux_tag = ""`, 1)
	if invalid == valid {
		t.Fatal("could not invalidate the anime remux tag in the fixture")
	}
	fixture := fmt.Sprintf("LOG_FILE = %q\n", filepath.Join(history, "app.log")) + invalid
	//nolint:gosec // G703: тестовый config.toml в t.TempDir()
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	t.Setenv("QBIT_ADDRESS", server.URL)
	for _, name := range []string{"WEB_PORT", "QBIT_USERNAME", "QBIT_PASSWORD"} {
		t.Setenv(name, "")
	}

	var loadErr *config.LoadError
	if err := run(t.Context()); !errors.As(err, &loadErr) || loadErr.Stage != config.StageValidate || loadErr.Key != "anime_processing.remux_tag" || loadErr.Source != path {
		t.Fatal("startup must report the invalid anime remux tag in the selected config")
	}
	if _, err := os.Lstat(history); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup must not prepare history on a configuration error: lstat returned %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("startup made %d requests to qBittorrent with invalid settings", got)
	}
}

const (
	testReadyTimeout       = 2 * time.Second
	testGracefulTimeout    = 500 * time.Millisecond
	testShortShutdownLimit = 50 * time.Millisecond
	testQBLoginPath        = "/api/v2/auth/login"
)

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

func startRunUntilReady(t *testing.T, logPath string) (cancel context.CancelFunc, waitFinished func() error) {
	t.Helper()
	ctx, cancelFn := context.WithCancel(t.Context())
	finished := make(chan struct{})
	var runErr error
	go func() {
		runErr = run(ctx)
		close(finished)
	}()

	waitFn := func() error {
		select {
		case <-finished:
			return runErr
		case <-time.After(testReadyTimeout):
			t.Fatal("run did not stop after cancellation")
			return nil
		}
	}

	t.Cleanup(func() {
		cancelFn()
		select {
		case <-finished:
		case <-time.After(testReadyTimeout):
			t.Error("run did not stop after cancellation")
		}
	})

	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(testReadyTimeout)
	defer deadline.Stop()

	for {
		select {
		case <-finished:
			t.Fatalf("run exited before becoming ready: %v", runErr)
		case <-deadline.C:
			t.Fatalf("run did not log readiness to %s", logPath)
		case <-ticker.C:
			//nolint:gosec // G304: test reads temporary log file created inside t.TempDir()
			logs, err := os.ReadFile(logPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			require.NoError(t, err)
			if strings.Contains(string(logs), `"msg":"application ready"`) {
				return cancelFn, waitFn
			}
		}
	}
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

func TestRunServesWelcomeOverviewAcrossLoginOutcomesWithoutReconnecting(t *testing.T) {
	for _, tc := range []struct {
		name          string
		authenticated bool
	}{
		{name: "connected startup", authenticated: true},
		{name: "failed login startup", authenticated: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logins atomic.Int32
			qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != testQBLoginPath {
					t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				logins.Add(1)
				if tc.authenticated {
					http.SetCookie(w, &http.Cookie{Name: "welcome-sid", Value: "secret-sid", Path: "/"})
					_, _ = io.WriteString(w, "Ok.")
					return
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			defer qbServer.Close()

			fixture := newCLIConfigFixture(t, qbServer.URL, false)
			port := reserveLoopbackPort(t)
			t.Setenv("WEB_PORT", strconv.Itoa(port))

			cancel, waitFinished := startRunUntilReady(t, fixture.log)
			baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

			status, headers, body := fetchHTTPText(t, baseURL+"/")
			require.Equal(t, http.StatusOK, status)
			require.True(t, strings.HasPrefix(headers.Get("Content-Type"), "text/html"))

			doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
			require.NoError(t, err)
			require.Zero(t, doc.Find("form, input, textarea, select, button, script").Length())
			href, ok := doc.Find(`link[rel="stylesheet"]`).Attr("href")
			require.True(t, ok)
			require.Equal(t, "/zamazka/static/bulma.min.css", href)

			require.Contains(t, body, appVersion)
			require.Contains(t, body, qbServer.URL)
			require.Contains(t, body, "sonarr")
			require.Contains(t, body, "flat-rename")

			if tc.authenticated {
				require.Contains(t, body, "подтверждён при запуске")
			} else {
				require.Contains(t, body, "не выполнен")
				require.Contains(t, body, "qBittorrent authentication failed")
				require.NotContains(t, body, "подтверждён при запуске")
			}

			cssStatus, cssHeaders, cssBody := fetchHTTPText(t, baseURL+"/static/bulma.min.css")
			require.Equal(t, http.StatusOK, cssStatus)
			require.True(t, strings.HasPrefix(cssHeaders.Get("Content-Type"), "text/css"))
			require.NotEmpty(t, cssBody)

			// Re-opening the overview must reuse the startup snapshot without another qBittorrent login.
			secondStatus, _, _ := fetchHTTPText(t, baseURL+"/")
			require.Equal(t, http.StatusOK, secondStatus)
			require.Equal(t, int32(1), logins.Load())

			cancel()
			require.NoError(t, waitFinished())

			logs, err := os.ReadFile(fixture.log)
			require.NoError(t, err)
			assertCLIContains(t, string(logs), fmt.Sprintf(`"listen_addr":"127.0.0.1:%d"`, port), "application ready", "shutting down gracefully")
			fixture.assertUnchanged(t)
		})
	}
}

func TestRunRejectsInvalidWebConfigAndOccupiedPortWithoutQBittorrentMasking(t *testing.T) {
	newHealthyQB := func(t *testing.T) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == testQBLoginPath {
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
				_, _ = io.WriteString(w, "Ok.")
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	for _, invalidPort := range []string{"0", "65536"} {
		t.Run("invalid port "+invalidPort, func(t *testing.T) {
			qb := newHealthyQB(t)
			newCLIConfigFixture(t, qb.URL, false)
			t.Setenv("WEB_PORT", invalidPort)

			err := run(t.Context())
			require.Error(t, err)
			require.Contains(t, err.Error(), "web UI")
			require.NotContains(t, strings.ToLower(err.Error()), "qbittorrent")
		})
	}

	t.Run("invalid base path", func(t *testing.T) {
		qb := newHealthyQB(t)
		fixture := newCLIConfigFixture(t, qb.URL, false)
		updated := strings.Replace(string(fixture.contents), `base_path = "/zamazka"`, `base_path = "relative"`, 1)
		require.NotEqual(t, string(fixture.contents), updated)
		require.NoError(t, os.WriteFile(fixture.path, []byte(updated), 0600))
		t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

		err := run(t.Context())
		require.Error(t, err)
		require.Contains(t, err.Error(), "web UI")
		require.NotContains(t, strings.ToLower(err.Error()), "qbittorrent")
	})

	t.Run("occupied loopback port", func(t *testing.T) {
		qb := newHealthyQB(t)
		occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = occupied.Close() }()

		addr, ok := occupied.Addr().(*net.TCPAddr)
		require.True(t, ok)

		newCLIConfigFixture(t, qb.URL, false)
		t.Setenv("WEB_PORT", strconv.Itoa(addr.Port))

		err = run(t.Context())
		require.Error(t, err)
		require.Contains(t, err.Error(), "web UI")
		require.Contains(t, err.Error(), strconv.Itoa(addr.Port))
		require.NotContains(t, strings.ToLower(err.Error()), "qbittorrent")
	})
}

func TestRunWelcomeWebServerCanceledBeforeListenDoesNotBind(t *testing.T) {
	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = occupied.Close() }()

	addr, ok := occupied.Addr().(*net.TCPAddr)
	require.True(t, ok)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var appLogs, webLogs syncLogBuffer
	appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
	webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

	err = runWebServer(ctx, config.WebConfig{Port: addr.Port, BasePath: "/zamazka"}, web.Dependencies{
		Overview: environment.Info{},
		Logger:   webLogger,
	}, appLogger)
	require.NoError(t, err)
	require.Contains(t, appLogs.String(), "shutting down gracefully")
	require.NotContains(t, appLogs.String(), "application ready")
}

type failingAcceptListener struct {
	addr net.Addr
	err  error
}

func (f failingAcceptListener) Accept() (net.Conn, error) { return nil, f.err }
func (failingAcceptListener) Close() error                { return nil }
func (f failingAcceptListener) Addr() net.Addr            { return f.addr }

func TestServeWebServerGracefulShutdownAndTimeoutForceClose(t *testing.T) {
	t.Run("finishes active request within shutdown timeout", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		entered := make(chan struct{})
		release := make(chan struct{})
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-release
			_, _ = io.WriteString(w, "graceful-ok")
		})

		var appLogs, webLogs syncLogBuffer
		appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
		webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		serverDone := make(chan error, 1)
		go func() {
			serverDone <- serveWebServer(ctx, ln, "/", handler, appLogger, webLogger, testGracefulTimeout)
		}()

		type clientResult struct {
			status int
			body   string
			err    error
		}
		clientDone := make(chan clientResult, 1)
		go func() {
			req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/", http.NoBody)
			if reqErr != nil {
				clientDone <- clientResult{err: reqErr}
				return
			}
			resp, doErr := (&http.Client{Timeout: testReadyTimeout}).Do(req)
			if doErr != nil {
				clientDone <- clientResult{err: doErr}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			raw, readErr := io.ReadAll(resp.Body)
			clientDone <- clientResult{status: resp.StatusCode, body: string(raw), err: readErr}
		}()

		<-entered
		cancel()

		require.Eventually(t, func() bool {
			return strings.Contains(appLogs.String(), "shutting down gracefully")
		}, testReadyTimeout, time.Millisecond)

		close(release)

		res := <-clientDone
		require.NoError(t, res.err)
		require.Equal(t, http.StatusOK, res.status)
		require.Equal(t, "graceful-ok", res.body)
		require.NoError(t, <-serverDone)
		require.Empty(t, webLogs.String())
	})

	t.Run("closes active connections after shutdown timeout expires", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		entered := make(chan struct{})
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })

		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-release
			_, _ = io.WriteString(w, "late")
		})

		var appLogs, webLogs syncLogBuffer
		appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
		webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		serverDone := make(chan error, 1)
		go func() {
			serverDone <- serveWebServer(ctx, ln, "/", handler, appLogger, webLogger, testShortShutdownLimit)
		}()

		clientErrCh := make(chan error, 1)
		go func() {
			req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/", http.NoBody)
			if reqErr != nil {
				clientErrCh <- reqErr
				return
			}
			resp, doErr := (&http.Client{Timeout: testReadyTimeout}).Do(req)
			if doErr != nil {
				clientErrCh <- doErr
				return
			}
			_ = resp.Body.Close()
			clientErrCh <- nil
		}()

		<-entered
		cancel()

		select {
		case srvErr := <-serverDone:
			require.NoError(t, srvErr)
		case <-time.After(testReadyTimeout):
			t.Fatal("serveWebServer did not finish after shutdown timeout")
		}

		select {
		case clientErr := <-clientErrCh:
			require.Error(t, clientErr)
		case <-time.After(testReadyTimeout):
			t.Fatal("stuck client connection was not closed after shutdown timeout")
		}

		require.Contains(t, webLogs.String(), "web UI graceful shutdown timed out; closing active connections")
	})

	t.Run("returns unexpected server failure", func(t *testing.T) {
		var appLogs, webLogs syncLogBuffer
		appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
		webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

		ln := failingAcceptListener{
			addr: &net.TCPAddr{IP: net.ParseIP(webListenHost), Port: 20260},
			err:  errors.New("accept boom"),
		}
		err := serveWebServer(t.Context(), ln, "/", http.NotFoundHandler(), appLogger, webLogger, testShortShutdownLimit)
		require.Error(t, err)
		require.Contains(t, err.Error(), "web UI server failed")
		require.Contains(t, err.Error(), "accept boom")
	})
}

func TestRunServesSeriesAnalysisFromConfigAndQBittorrent(t *testing.T) {
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			require.Equal(t, "sonarr", r.URL.Query().Get("category"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/torrents/files":
			require.Equal(t, "serieshash1", r.URL.Query().Get("hash"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"Stranger.Things.S05E01.1080p.mkv","size":1024},{"name":"Stranger.Things.S05E02.1080p.mkv","size":1024}]`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	overviewStatus, _, _ := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, overviewStatus)

	status, headers, body := fetchHTTPText(t, baseURL+"/analysis?type=serial&hash=serieshash1")
	require.Equal(t, http.StatusOK, status)
	require.True(t, strings.HasPrefix(headers.Get("Content-Type"), "text/html"))
	require.Contains(t, body, "Stranger Things - S05E01.mkv")
	require.Contains(t, body, "Stranger Things - S05E02.mkv")

	cancel()
	require.NoError(t, waitFinished())
}
