package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
	"zamazka/internal/mediaparse"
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
	testReadyTimeout           = 2 * time.Second
	testGracefulTimeout        = 500 * time.Millisecond
	testShortShutdownLimit     = 50 * time.Millisecond
	testQBLoginPath            = "/api/v2/auth/login"
	testTorrentsInfoPath       = "/api/v2/torrents/info"
	testTorrentsFilesPath      = "/api/v2/torrents/files"
	testTorrentsCategoriesPath = "/api/v2/torrents/categories"
	testAnimePendingCategory   = "ani-raw"
	applyBrowserMovieHash      = "moviehash1"
	applyBrowserSeriesHash     = "serieshash1"
	applyBrowserRenameFilePath = "/api/v2/torrents/renameFile"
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

func assertHealthzProbe(t *testing.T, targetURL string, connected bool) {
	t.Helper()
	status, headers, body := fetchHTTPText(t, targetURL)
	require.Equal(t, "application/json; charset=utf-8", headers.Get("Content-Type"))
	require.Equal(t, "no-store", headers.Get("Cache-Control"))
	require.Equal(t, "nosniff", headers.Get("X-Content-Type-Options"))

	var payload map[string]string
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	require.Equal(t, defaultAppVersion, payload["version"])
	if connected {
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, "ok", payload["status"])
		require.Equal(t, "connected", payload["mode"])
		_, hasReason := payload["reason"]
		require.False(t, hasReason)
	} else {
		require.Equal(t, http.StatusServiceUnavailable, status)
		require.Equal(t, "degraded", payload["status"])
		require.Equal(t, "overview_only", payload["mode"])
		require.Equal(t, "qbittorrent_failed", payload["reason"])
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, targetURL, http.NoBody)
	require.NoError(t, err)
	resp, err := (&http.Client{Timeout: testReadyTimeout}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	headBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, status, resp.StatusCode)
	require.Empty(t, headBody)
}

func TestRunServesWelcomeOverviewAcrossLoginOutcomesWithoutReconnecting(t *testing.T) {
	for _, tc := range []struct {
		name          string
		authenticated bool
	}{
		{name: "connected startup and post-start disconnect", authenticated: true},
		{name: "failed login startup enters overview-only mode", authenticated: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logins, categoryRequests, unexpectedRequests atomic.Int32
			qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handleWelcomeQBRequest(t, w, r, tc.authenticated, &logins, &categoryRequests, &unexpectedRequests)
			}))
			qbClosed := false
			defer func() {
				if !qbClosed {
					qbServer.Close()
				}
			}()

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

			require.Contains(t, body, defaultAppVersion)
			require.Contains(t, body, qbServer.URL)
			require.Contains(t, body, "sonarr")
			require.Contains(t, body, "flat-rename")

			if tc.authenticated {
				require.Contains(t, body, "подтверждён при запуске")
				require.Equal(t, 2, doc.Find(`a[href="/zamazka/downloads"]`).Length()) // CTA «К загрузкам» и нижняя навигация
				require.Equal(t, 1, doc.Find(`a[href="/zamazka/history"]`).Length())
			} else {
				require.Contains(t, body, "не выполнен")
				require.Contains(t, body, "qBittorrent authentication failed")
				require.Contains(t, body, "перезапуск")
				require.NotContains(t, body, "подтверждён при запуске")
				require.Zero(t, doc.Find(`a[href$="/downloads"], a[href$="/history"]`).Length())
			}

			cssStatus, cssHeaders, cssBody := fetchHTTPText(t, baseURL+"/static/bulma.min.css")
			require.Equal(t, http.StatusOK, cssStatus)
			require.True(t, strings.HasPrefix(cssHeaders.Get("Content-Type"), "text/css"))
			require.NotEmpty(t, cssBody)

			assertHealthzProbe(t, baseURL+"/healthz", tc.authenticated)

			// Re-opening the overview must reuse the startup snapshot without another qBittorrent login.
			secondStatus, _, _ := fetchHTTPText(t, baseURL+"/")
			require.Equal(t, http.StatusOK, secondStatus)
			require.Equal(t, int32(1), logins.Load())

			if tc.authenticated {
				// Потеря связи после успешного старта не включает режим «Только Обзор»:
				// «Загрузки» сообщают сетевую ошибку, а локальная «История» остаётся доступной.
				qbServer.Close()
				qbClosed = true

				dlStatus, _, dlBody := fetchHTTPText(t, baseURL+"/downloads?type=kino")
				require.Equal(t, http.StatusOK, dlStatus)
				require.Contains(t, dlBody, "Не удалось подключиться к qBittorrent")
				require.NotContains(t, dlBody, "Только Обзор")

				histStatus, _, histBody := fetchHTTPText(t, baseURL+"/history")
				require.Equal(t, http.StatusOK, histStatus)
				require.Contains(t, histBody, "История")
			} else {
				assertOverviewOnlyRoutesBlocked(t, baseURL)
			}
			if tc.authenticated {
				require.Equal(t, int32(2), categoryRequests.Load())
			} else {
				require.Zero(t, categoryRequests.Load())
			}
			require.Zero(t, unexpectedRequests.Load())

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
			var requests atomic.Int32
			qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusForbidden)
			}))
			t.Cleanup(qb.Close)
			newCLIConfigFixture(t, qb.URL, false)
			t.Setenv("WEB_PORT", invalidPort)

			err := run(t.Context())
			require.Error(t, err)
			assertCLILoadError(t, err, config.StageValidate, "WEB_PORT", "web.port")
			require.Contains(t, err.Error(), "correct or unset")
			require.NotContains(t, strings.ToLower(err.Error()), "qbittorrent")
			require.Zero(t, requests.Load())
		})
	}

	t.Run("invalid base path", func(t *testing.T) {
		var requests atomic.Int32
		qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(qb.Close)
		fixture := newCLIConfigFixture(t, qb.URL, false)
		updated := strings.Replace(string(fixture.contents), `base_path = "/zamazka"`, `base_path = "relative"`, 1)
		require.NotEqual(t, string(fixture.contents), updated)
		require.NoError(t, os.WriteFile(fixture.path, []byte(updated), 0600))
		t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

		err := run(t.Context())
		require.Error(t, err)
		assertCLILoadError(t, err, config.StageValidate, fixture.path, "web.base_path")
		msgWithoutPath := strings.ReplaceAll(err.Error(), fixture.path, "")
		require.NotContains(t, strings.ToLower(msgWithoutPath), "qbittorrent")
		require.Zero(t, requests.Load())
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

func TestRunWebServerListenHost(t *testing.T) {
	t.Run("binds_requested_host_and_defaults_empty_to_loopback", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			host     string
			wantIP   string
			wantLoop bool
		}{
			{"empty_defaults_to_loopback", "", "127.0.0.1", true},
			{"explicit_loopback", "127.0.0.1", "127.0.0.1", true},
			{"wildcard_all_interfaces", "*", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				port := reserveLoopbackPort(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				var appLogs, webLogs syncLogBuffer
				appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
				webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

				done := make(chan error, 1)
				go func() {
					done <- runWebServer(ctx, config.WebConfig{Host: tc.host, Port: port, BasePath: "/"}, web.Dependencies{
						Overview: environment.Info{},
						Logger:   webLogger,
					}, appLogger)
				}()

				deadline := time.Now().Add(testReadyTimeout)
				for time.Now().Before(deadline) {
					if strings.Contains(appLogs.String(), "application ready") {
						break
					}
					select {
					case srvErr := <-done:
						t.Fatalf("runWebServer exited early: %v\nlogs:\n%s", srvErr, appLogs.String())
					case <-time.After(10 * time.Millisecond):
					}
				}
				logs := appLogs.String()
				require.Contains(t, logs, "application ready")
				if tc.wantLoop {
					require.Contains(t, logs, fmt.Sprintf(`"listen_addr":"%s:%d"`, tc.wantIP, port))
				} else {
					require.Contains(t, logs, fmt.Sprintf(`:%d"`, port))
					require.NotContains(t, logs, fmt.Sprintf(`"listen_addr":"127.0.0.1:%d"`, port))
				}

				cancel()
				select {
				case srvErr := <-done:
					require.NoError(t, srvErr)
				case <-time.After(testReadyTimeout):
					t.Fatal("runWebServer did not stop after cancel")
				}
			})
		}
	})

	t.Run("rejects_invalid_host", func(t *testing.T) {
		var appLogs, webLogs syncLogBuffer
		appLogger := slog.New(slog.NewJSONHandler(&appLogs, nil))
		webLogger := slog.New(slog.NewJSONHandler(&webLogs, nil))

		err := runWebServer(t.Context(), config.WebConfig{Host: "http://0.0.0.0", Port: 20260, BasePath: "/"}, web.Dependencies{
			Overview: environment.Info{},
			Logger:   webLogger,
		}, appLogger)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid host")
	})
}

type failingAcceptListener struct {
	addr net.Addr
	err  error
}

func (f failingAcceptListener) Accept() (net.Conn, error) { return nil, f.err }
func (failingAcceptListener) Close() error                { return nil }
func (f failingAcceptListener) Addr() net.Addr            { return f.addr }

func waitForEntered(t *testing.T, entered <-chan struct{}, earlyErr <-chan error) {
	t.Helper()
	select {
	case <-entered:
	case err := <-earlyErr:
		t.Fatalf("client finished before handler entered: err=%v", err)
	case <-time.After(testReadyTimeout):
		t.Fatal("handler was not entered before timeout")
	}
}

func TestServeWebServerGracefulShutdownAndTimeoutForceClose(t *testing.T) {
	t.Run("finishes active request within shutdown timeout", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		entered := make(chan struct{})
		release := make(chan struct{})
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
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
		clientEarlyErr := make(chan error, 1)
		go func() {
			req, reqErr := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/", http.NoBody)
			if reqErr != nil {
				clientEarlyErr <- reqErr
				clientDone <- clientResult{err: reqErr}
				return
			}
			resp, doErr := (&http.Client{Timeout: testReadyTimeout}).Do(req)
			if doErr != nil {
				clientEarlyErr <- doErr
				clientDone <- clientResult{err: doErr}
				return
			}
			defer func() { _ = resp.Body.Close() }()
			raw, readErr := io.ReadAll(resp.Body)
			clientDone <- clientResult{status: resp.StatusCode, body: string(raw), err: readErr}
		}()

		waitForEntered(t, entered, clientEarlyErr)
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

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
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

		waitForEntered(t, entered, clientErrCh)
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
			cat := r.URL.Query().Get("category")
			hashes := r.URL.Query().Get("hashes")
			w.Header().Set("Content-Type", "application/json")
			if hashes == applyBrowserSeriesHash {
				_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
				return
			}
			if cat == "" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			require.Equal(t, "sonarr", cat)
			_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsFilesPath:
			require.Equal(t, "serieshash1", r.URL.Query().Get("hash"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"Stranger.Things.S05E01.1080p.mkv","size":1024},{"name":"Stranger.Things.S05E02.1080p.mkv","size":1024}]`)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ani-raw":{"name":"ani-raw","savePath":"/downloads/ani-raw"},"ani-ready":{"name":"ani-ready","savePath":"/library/anime"}}`)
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

func postHTTPForm(t *testing.T, targetURL string, form url.Values) (status int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, targetURL, strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: testReadyTimeout}).Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	rawBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(rawBody)
}

func TestNewAnimeParserFromConfigExtrasFallbackAndExplicitEmpty(t *testing.T) {
	t.Run("falls back to default extras rules when extras section is absent", func(t *testing.T) {
		cfg := &config.Config{
			Extensions: config.ExtensionConfig{
				Extensions: config.ExtensionsList{
					Video:     []string{"mkv"},
					Audio:     []string{"mka"},
					Subtitles: []string{"ass"},
				},
			},
			Anime: config.AnimeParserConfig{
				Strategies: []config.Strategy{
					{
						Name:          "test-strategy",
						FolderPattern: "%t TV-%s",
						FilePattern:   "%* S%s ep.%e%*",
					},
				},
				HasExtras: false,
			},
		}

		parser := NewAnimeParser(cfg)
		require.Equal(t, mediaparse.DefaultAnimeExtrasRules(), parser.ExtrasRules())
		require.Len(t, parser.Strategies(), 1)
		require.Equal(t, []string{".mkv"}, parser.Extensions().Video)
	})

	t.Run("preserves explicit empty extras lists when extras section is present", func(t *testing.T) {
		cfg := &config.Config{
			Anime: config.AnimeParserConfig{
				HasExtras: true,
				Extras: config.AnimeExtrasConfig{
					Directories: []string{},
					Markers:     []string{},
				},
			},
		}

		parser := NewAnimeParser(cfg)
		require.Empty(t, parser.ExtrasRules().Directories)
		require.Empty(t, parser.ExtrasRules().Markers)
	})

	t.Run("uses configured custom extras rules when present", func(t *testing.T) {
		cfg := &config.Config{
			Anime: config.AnimeParserConfig{
				HasExtras: true,
				Extras: config.AnimeExtrasConfig{
					Directories: []string{"Specials"},
					Markers:     []string{"PV"},
				},
			},
		}

		parser := NewAnimeParser(cfg)
		require.Equal(t, mediaparse.AnimeExtrasRules{
			Directories: []string{"specials"},
			Markers:     []string{"pv"},
		}, parser.ExtrasRules())
	})
}

func TestEmbeddedConfigAnimeParserRecognizesRealWorldReleases(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("CONFIG_DIR", "")

	cfg, err := config.Load()
	require.NoError(t, err)
	parser := NewAnimeParser(cfg)

	t.Run("season_ep_with_leading_tag", func(t *testing.T) {
		classified := parser.ClassifyAnimeFiles([]string{
			"Alpha Show S2/[rip-group]Alpha Show S2 ep.01[BDRemux].mkv",
			"Alpha Show S2/[rip-group]Alpha Show S2 ep.02[BDRemux].mkv",
			"Alpha Show S2/RUS Sound/[VoiceOne]/[rip-group]Alpha Show S2 ep.01[BDRemux].VoiceOne.mka",
			"Alpha Show S2/RUS Subs/[SubOne]/[rip-group]Alpha Show S2 ep.01[BDRemux].SubOne.ass",
			"Alpha Show S2/Bonus/Preview/[rip-group]Alpha Show S2 ep.01 Preview[BDRemux].mkv",
		})
		outcome := parser.ParseAnimeWithStrategies(classified, "Alpha Show S2")
		require.Empty(t, outcome.UnrecognizedMedia)
		require.Len(t, outcome.MatchedVideos, 2)
		require.Equal(t, "Alpha Show", outcome.MatchedVideos[0].Title)
		require.Equal(t, "2", outcome.MatchedVideos[0].Season)
		require.Len(t, outcome.MatchedAudio, 1)
		require.Equal(t, "VoiceOne", outcome.MatchedAudio[0].GroupName)
		require.Len(t, outcome.MatchedSubtitles, 1)
		require.Equal(t, "SubOne", outcome.MatchedSubtitles[0].GroupName)
	})

	t.Run("dash_pattern_with_v2_and_ogg", func(t *testing.T) {
		classified := parser.ClassifyAnimeFiles([]string{
			"Beta Show [720p]/[rip-team] Beta Show - 01 [720p][Multiple Subtitle].mkv",
			"Beta Show [720p]/[rip-team] Beta Show - 08v2 [720p][Multiple Subtitle].mkv",
			"Beta Show [720p]/[rip-team] Beta Show - 26 END [720p][Multiple Subtitle].mkv",
			"Beta Show [720p]/Sound TeamC/[rip-team] Beta Show - 08v2 [720p][Multiple Subtitle].ogg",
			"Beta Show [720p]/Sub TeamA/[rip-team] Beta Show - 08v2 [720p][Multiple Subtitle].ass",
			"Beta Show [720p]/Sub TeamB/[rip-team] Beta Show - 08v2 [720p][Multiple Subtitle].ass",
		})
		outcome := parser.ParseAnimeWithStrategies(classified, "Beta Show [720p]")
		require.Empty(t, outcome.UnrecognizedMedia)
		require.Len(t, outcome.MatchedVideos, 3)
		require.Equal(t, "Beta Show", outcome.MatchedVideos[0].Title)
		require.Equal(t, 8, outcome.MatchedVideos[1].EpisodeNum)
		require.Equal(t, 26, outcome.MatchedVideos[2].EpisodeNum)
		require.Len(t, outcome.MatchedAudio, 1)
		require.Equal(t, "Sound TeamC", outcome.MatchedAudio[0].GroupName)
		require.Len(t, outcome.MatchedSubtitles, 2)
		require.Equal(t, []string{"Sub TeamA", "Sub TeamB"}, []string{
			outcome.MatchedSubtitles[0].GroupName,
			outcome.MatchedSubtitles[1].GroupName,
		})
	})
}

func writeAnimeAnalysisTestInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if hashes := r.URL.Query().Get("hashes"); hashes != "" {
		switch hashes {
		case "animehash1":
			_, _ = io.WriteString(w, `[{"hash":"animehash1","name":"One Punch Man TV-2","category":"ani-raw","save_path":"/downloads/ani-raw","size":4096,"progress":1,"state":"uploading"}]`)
		case applyBrowserMovieHash:
			_, _ = io.WriteString(w, `[{"hash":"moviehash1","name":"Dune (2021).mkv","category":"radarr","size":2048,"progress":1,"state":"uploading"}]`)
		case applyBrowserSeriesHash:
			_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
		return
	}
	switch r.URL.Query().Get("category") {
	case "", testAnimePendingCategory:
		_, _ = io.WriteString(w, `[{"hash":"animehash1","name":"One Punch Man TV-2","category":"ani-raw","save_path":"/downloads/ani-raw","size":4096,"progress":1,"state":"uploading"}]`)
	case "radarr":
		_, _ = io.WriteString(w, `[{"hash":"moviehash1","name":"Dune (2021).mkv","category":"radarr","size":2048,"progress":1,"state":"uploading"}]`)
	case "sonarr":
		_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
	default:
		_, _ = io.WriteString(w, `[]`)
	}
}

func TestRunServesAnimeAnalysisFromConfigAndQBittorrent(t *testing.T) {
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			writeAnimeAnalysisTestInfo(w, r)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsFilesPath:
			hash := r.URL.Query().Get("hash")
			w.Header().Set("Content-Type", "application/json")
			switch hash {
			case "animehash1":
				_, _ = io.WriteString(w, `[
					{"name":"One Punch Man TV-2/One Punch Man S2 ep.01.mkv","size":1024},
					{"name":"One Punch Man TV-2/One Punch Man S2 ep.02.mkv","size":1024},
					{"name":"One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01.mka","size":256},
					{"name":"One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.02.mka","size":256},
					{"name":"One Punch Man TV-2/RUS Subs/[AniDub]/One Punch Man S2 ep.01.ass","size":64},
					{"name":"One Punch Man TV-2/RUS Subs/[AniDub]/One Punch Man S2 ep.02.ass","size":64},
					{"name":"One Punch Man TV-2/Bonus/NCOP.mkv","size":512},
					{"name":"One Punch Man TV-2/poster.jpg","size":128}
				]`)
			case "moviehash1":
				_, _ = io.WriteString(w, `[{"name":"Dune (2021).mkv","size":2048}]`)
			case "serieshash1":
				_, _ = io.WriteString(w, `[{"name":"Stranger.Things.S05E01.1080p.mkv","size":2048}]`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ani-raw":{"name":"ani-raw","savePath":"/downloads/ani-raw"},"ani-ready":{"name":"ani-ready","savePath":"/library/anime"}}`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	// Strip [anime_parser.extras] to verify runtime fallback to mediaparse.DefaultAnimeExtrasRules.
	withoutExtras := strings.Replace(
		string(fixture.contents),
		"[anime_parser.extras]\ndirectories = [\"extra\", \"extras\", \"bonus\", \"bonuses\", \"special\", \"specials\", \"sp\", \"ncop\", \"nced\", \"creditless\"]\nmarkers = [\"ncop\", \"nced\", \"nc avant\", \"nc b-part\", \"creditless\", \"textless\", \"clean op\", \"clean ed\", \"clean opening\", \"clean ending\"]",
		"",
		1,
	)
	require.NotEqual(t, string(fixture.contents), withoutExtras)
	require.NoError(t, os.WriteFile(fixture.path, []byte(withoutExtras), 0600))

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// Overview, downloads list, movie and series routes keep working alongside wired anime analysis.
	overviewStatus, _, _ := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, overviewStatus)

	movieStatus, _, movieBody := fetchHTTPText(t, baseURL+"/analysis?type=kino&hash=moviehash1")
	require.Equal(t, http.StatusOK, movieStatus)
	require.Contains(t, movieBody, "Dune (2021).mkv")

	seriesStatus, _, seriesBody := fetchHTTPText(t, baseURL+"/analysis?type=serial&hash=serieshash1")
	require.Equal(t, http.StatusOK, seriesStatus)
	require.Contains(t, seriesBody, "Stranger Things - S05E01.mkv")

	dlStatus, _, dlBody := fetchHTTPText(t, baseURL+"/downloads?type=anime")
	require.Equal(t, http.StatusOK, dlStatus)
	dlDoc, err := goquery.NewDocumentFromReader(strings.NewReader(dlBody))
	require.NoError(t, err)
	analyzeHref, ok := dlDoc.Find(`a[href*="type=anime"][href*="hash=animehash1"]`).Attr("href")
	require.True(t, ok)
	require.Equal(t, "/zamazka/analysis?hash=animehash1&type=anime", analyzeHref)

	// GET /analysis?type=anime&hash=animehash1 renders success state using default extras fallback.
	getStatus, getHeaders, getBody := fetchHTTPText(t, baseURL+"/analysis?type=anime&hash=animehash1")
	require.Equal(t, http.StatusOK, getStatus)
	require.True(t, strings.HasPrefix(getHeaders.Get("Content-Type"), "text/html"))
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(getBody))
	require.NoError(t, err)
	require.Equal(t, 1, doc.Find(`[data-state="success"]`).Length())
	require.Contains(t, getBody, "One Punch Man - S02E01.mkv")
	require.Contains(t, getBody, "One Punch Man - S02E02.mkv")
	require.Contains(t, getBody, "SHIZA Project")
	require.Contains(t, getBody, "AniDub")
	require.Contains(t, getBody, "NCOP.mkv")
	require.Contains(t, getBody, "poster.jpg")

	animePlanJSON, ok := doc.Find(`form[action$="/analysis/apply"] input[name="plan_json"]`).Attr("value")
	require.True(t, ok)
	require.NotEmpty(t, animePlanJSON)

	// POST /analysis recalculates with manual overrides.
	postForm := url.Values{
		"type":                  {"anime"},
		"hash":                  {"animehash1"},
		"pattern":               {"%* S%s ep.%e%*"},
		"title":                 {"Custom Punch"},
		"season":                {"3"},
		"voice_group_name_0":    {"SHIZA Project"},
		"voice_group_enabled_0": {"1"},
		"voice_group_order_0":   {"1"},
		"sub_group_name_0":      {"AniDub"},
		"sub_group_enabled_0":   {"1"},
		"sub_group_order_0":     {"1"},
	}
	postStatus, postBody := postHTTPForm(t, baseURL+"/analysis", postForm)
	require.Equal(t, http.StatusOK, postStatus)
	require.Contains(t, postBody, "Custom Punch - S03E01.mkv")
	require.Contains(t, postBody, "Custom Punch - S03E02.mkv")

	// GET /analysis/snapshot returns sanitized JSON including fallback extras rules and no secrets.
	snapStatus, snapHeaders, snapBody := fetchHTTPText(t, baseURL+"/analysis/snapshot?type=anime&hash=animehash1")
	require.Equal(t, http.StatusOK, snapStatus)
	require.True(t, strings.HasPrefix(snapHeaders.Get("Content-Type"), "application/json"))
	assertCLINoSecrets(t, snapBody, nil, cliEnvPassword, cliFilePassword, "cli-test-user")
	var snap domain.AnimeDiagnosticSnapshot
	require.NoError(t, json.Unmarshal([]byte(snapBody), &snap))
	require.Equal(t, domain.DiagnosticSnapshotSchemaVersion, snap.SchemaVersion)
	require.Equal(t, "animehash1", snap.TorrentHash)
	require.Equal(t, "One Punch Man TV-2", snap.CommonRoot)
	require.Equal(t, domain.AnimeAnalysisStateSuccess, snap.State)
	require.Contains(t, snap.Rules.Extras.Markers, "ncop")
	require.Contains(t, snap.Files, domain.AnimeSnapshotFile{
		Path: "Bonus/NCOP.mkv",
		Size: 512,
		Role: domain.AnimeFileRoleExtra,
	})

	// POST /analysis/apply (type=anime, dry_run=1) executes wired applyprocessing -> animeprocessing.Service using plan_json.
	applyForm := url.Values{
		"type":      {"anime"},
		"hash":      {"animehash1"},
		"strategy":  {"flat_rename"},
		"dry_run":   {"1"},
		"plan_json": {animePlanJSON},
	}
	applyStatus, applyBody := postHTTPForm(t, baseURL+"/analysis/apply", applyForm)
	require.Equal(t, http.StatusOK, applyStatus)
	require.Contains(t, applyBody, "Пробный запуск (DryRun)")
	require.Contains(t, applyBody, "One Punch Man - S02E01.mkv")

	// POST /anime/retry reaches wired applyprocessing -> animeprocessing.Service and returns 422 when no retry plan exists.
	retryStatus, retryBody := postHTTPForm(t, baseURL+"/anime/retry", url.Values{"hash": {"animehash1"}})
	require.Equal(t, http.StatusUnprocessableEntity, retryStatus)
	require.Contains(t, retryBody, "План переупаковки не найден")

	// POST /analysis/apply for serials is wired to applyprocessing and rejects missing snapshot_json with 422 instead of 501.
	serialApplyStatus, serialApplyBody := postHTTPForm(t, baseURL+"/analysis/apply", url.Values{
		"type":              {"serial"},
		"hash":              {"serieshash1"},
		"title":             {"Stranger Things"},
		"change_ep_0":       {"1"},
		"change_src_0":      {"Stranger.Things.S05E01.1080p.mkv"},
		"change_dst_path_0": {"Stranger Things - S05E01.mkv"},
		"change_dst_name_0": {"Stranger Things - S05E01.mkv"},
	})
	require.Equal(t, http.StatusUnprocessableEntity, serialApplyStatus)
	require.Contains(t, serialApplyBody, "Снимок анализа недействителен")

	cancel()
	require.NoError(t, waitFinished())
}

type animeProcessingQBRecorder struct {
	server          *httptest.Server
	mu              sync.Mutex
	renameCalls     []string
	setCatCalls     []string
	createTagsCalls []string
	addTagsCalls    []string
}

func newAnimeProcessingQBRecorder(t *testing.T, sourceRoot, targetCategoryDir string) *animeProcessingQBRecorder {
	t.Helper()
	rec := &animeProcessingQBRecorder{}
	rec.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			rec.handlePost(t, w, r)
			return
		}
		if r.Method == http.MethodGet {
			rec.handleGet(t, w, r, sourceRoot, targetCategoryDir)
			return
		}
		t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(rec.server.Close)
	return rec
}

func (*animeProcessingQBRecorder) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request, sourceRoot, targetCategoryDir string) {
	switch r.URL.Path {
	case testTorrentsInfoPath:
		writeAnimeProcessingTestInfo(w, r, sourceRoot)
	case testTorrentsFilesPath:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
			{"name":"One Punch Man TV-2/One Punch Man S2 ep.01.mkv","size":1024},
			{"name":"One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01.mka","size":256},
			{"name":"One Punch Man TV-2/RUS Subs/[AniDub]/One Punch Man S2 ep.01.ass","size":64},
			{"name":"One Punch Man TV-2/RUS Subs/[IgnoredGroup]/ep01.ass","size":64},
			{"name":"One Punch Man TV-2/Bonus/NCOP.mkv","size":512},
			{"name":"One Punch Man TV-2/poster.jpg","size":128}
		]`)
	case testTorrentsCategoriesPath:
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ani-raw":{"name":"ani-raw","savePath":%q},"ani-ready":{"name":"ani-ready","savePath":%q}}`, sourceRoot, targetCategoryDir)
	default:
		t.Errorf("unexpected qBittorrent GET request: %s", r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}
}

func (rec *animeProcessingQBRecorder) handlePost(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == testQBLoginPath {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	require.NoError(t, r.ParseForm())

	rec.mu.Lock()
	defer rec.mu.Unlock()
	switch r.URL.Path {
	case "/api/v2/torrents/renameFile":
		rec.renameCalls = append(rec.renameCalls, r.PostForm.Get("hash")+":"+r.PostForm.Get("oldPath")+"->"+r.PostForm.Get("newPath"))
	case "/api/v2/torrents/setCategory":
		rec.setCatCalls = append(rec.setCatCalls, r.PostForm.Get("hashes")+":"+r.PostForm.Get("category"))
	case "/api/v2/torrents/createTags":
		rec.createTagsCalls = append(rec.createTagsCalls, r.PostForm.Get("tags"))
	case "/api/v2/torrents/addTags":
		rec.addTagsCalls = append(rec.addTagsCalls, r.PostForm.Get("hashes")+":"+r.PostForm.Get("tags"))
	default:
		t.Errorf("unexpected qBittorrent POST request: %s", r.URL.String())
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, "Ok.")
}

func writeAnimeProcessingTestInfo(w http.ResponseWriter, r *http.Request, sourceRoot string) {
	w.Header().Set("Content-Type", "application/json")
	if hashes := r.URL.Query().Get("hashes"); hashes != "" {
		wanted := make(map[string]struct{})
		for _, h := range strings.Split(hashes, "|") {
			wanted[strings.TrimSpace(h)] = struct{}{}
		}
		var parts []string
		if _, ok := wanted["animehash1"]; ok {
			parts = append(parts, fmt.Sprintf(`{"hash":"animehash1","name":"One Punch Man TV-2","category":"ani-raw","save_path":%q,"size":4096,"progress":1,"state":"uploading","auto_tmm":false}`, sourceRoot))
		}
		if _, ok := wanted["stalehash"]; ok {
			parts = append(parts, fmt.Sprintf(`{"hash":"stalehash","name":"Stale Anime TV-1","category":"ani-raw","save_path":%q,"size":2048,"progress":1,"state":"uploading","auto_tmm":false}`, sourceRoot))
		}
		_, _ = io.WriteString(w, "["+strings.Join(parts, ",")+"]")
		return
	}
	cat := r.URL.Query().Get("category")
	if cat != "" && cat != testAnimePendingCategory {
		_, _ = io.WriteString(w, `[]`)
		return
	}
	_, _ = fmt.Fprintf(w, `[
		{"hash":"animehash1","name":"One Punch Man TV-2","category":"ani-raw","save_path":%q,"size":4096,"progress":1,"state":"uploading","auto_tmm":false},
		{"hash":"stalehash","name":"Stale Anime TV-1","category":"ani-raw","save_path":%q,"size":2048,"progress":1,"state":"uploading","auto_tmm":false}
	]`, sourceRoot, sourceRoot)
}

func TestRunAnimeProcessingStartupRecoveryApplyAndRetryEndToEnd(t *testing.T) {
	sourceRoot := t.TempDir()
	targetCategoryDir := t.TempDir()
	fakeBinDir := t.TempDir()

	// Create source files for both flat_rename (animehash1) and remux retry (stalehash).
	animeRelFiles := []string{
		"One Punch Man TV-2/One Punch Man S2 ep.01.mkv",
		"One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01.mka",
		"One Punch Man TV-2/RUS Subs/[AniDub]/One Punch Man S2 ep.01.ass",
		"One Punch Man TV-2/RUS Subs/[IgnoredGroup]/ep01.ass",
		"One Punch Man TV-2/Bonus/NCOP.mkv",
		"One Punch Man TV-2/poster.jpg",
	}
	for _, rel := range animeRelFiles {
		full := filepath.Join(sourceRoot, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte("test-media-"+rel), 0o600))
	}

	// Fake mkvmerge script that parses "-o <tmpPath>" and writes a valid EBML MKV header.
	fakeMKVMerge := filepath.Join(fakeBinDir, "mkvmerge")
	fakeScript := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    out="$1"
    break
  fi
  shift
done
if [ -z "$out" ]; then
  echo "missing -o" >&2
  exit 2
fi
printf '\x1a\x45\xdf\xa3fake-mkv-payload' > "$out"
exit 0
`
	//nolint:gosec // G306: тестовый исполняемый скрипт fake mkvmerge в t.TempDir()
	require.NoError(t, os.WriteFile(fakeMKVMerge, []byte(fakeScript), 0o755))
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	qb := newAnimeProcessingQBRecorder(t, sourceRoot, targetCategoryDir)
	fixture := newCLIConfigFixture(t, qb.server.URL, false)

	// Seed a stale "processing" remux record in SQLite before application startup.
	staleSnapFiles := []domain.InputSnapshotFile{
		{Path: "One Punch Man TV-2/One Punch Man S2 ep.01.mkv", Size: 1024},
		{Path: "One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01.mka", Size: 256},
		{Path: "One Punch Man TV-2/RUS Subs/[AniDub]/One Punch Man S2 ep.01.ass", Size: 64},
		{Path: "One Punch Man TV-2/RUS Subs/[IgnoredGroup]/ep01.ass", Size: 64},
		{Path: "One Punch Man TV-2/Bonus/NCOP.mkv", Size: 512},
		{Path: "One Punch Man TV-2/poster.jpg", Size: 128},
	}
	stalePlan := domain.AnimeEnrichmentPlan{
		TorrentHash:            "stalehash",
		Title:                  "Stale Show",
		SeasonCode:             "01",
		Mode:                   domain.ModeAuto,
		DefaultStrategy:        domain.StrategyRemux,
		SelectedStrategy:       domain.StrategyRemux,
		SelectedVoiceGroups:    []string{"SHIZA Project"},
		SelectedSubtitleGroups: []string{"AniDub"},
		Snapshot:               domain.BuildInputSnapshot("stalehash", staleSnapFiles, "test", "test"),
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "01",
				BaseTargetName:  "Stale Show - S01E01",
				RemuxTargetName: "Stale Show - S01E01.mkv",
				VideoSourcePath: "One Punch Man TV-2/One Punch Man S2 ep.01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{
						Kind:       domain.AnimeTrackKindAudio,
						Group:      "SHIZA Project",
						Language:   "rus",
						SourcePath: "One Punch Man TV-2/RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01.mka",
					},
				},
			},
		},
	}
	seedAnimeRecordInSQLite(t, fixture.history, &domain.Anime{
		ID:               "stale-id-1",
		TorrentHash:      "stalehash",
		Title:            "Stale Show",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         sourceRoot,
		TargetPath:       filepath.Join(targetCategoryDir, "Stale Show", "Season 01"),
		VoiceGroups:      []string{"SHIZA Project"},
		SubtitleGroups:   []string{"AniDub"},
	}, &stalePlan)

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// 1. Verify stale processing task was recovered to failed BEFORE HTTP readiness.
	readStatus, readErrText := readAnimeStatusFromSQLite(t, fixture.history, "stalehash")
	require.Equal(t, string(domain.StatusFailed), readStatus)
	require.NotEmpty(t, readErrText)

	// 2. Analyze animehash1 and execute real flat_rename via POST /analysis/apply using plan_json.
	anStatus, _, anBody := fetchHTTPText(t, baseURL+"/analysis?type=anime&hash=animehash1")
	require.Equal(t, http.StatusOK, anStatus)
	applyForm := extractApplyFormValues(t, anBody)
	applyForm.Set("strategy", "flat_rename")
	applyForm.Set("dry_run", "0")
	applyStatus, applyBody := postHTTPForm(t, baseURL+"/analysis/apply", applyForm)
	require.Equal(t, http.StatusOK, applyStatus)
	require.Contains(t, applyBody, "Готово")
	require.Contains(t, applyBody, "ani-ready")

	qb.mu.Lock()
	require.NotEmpty(t, qb.renameCalls)
	require.Equal(t, []string{"animehash1:ani-ready"}, qb.setCatCalls)
	qb.mu.Unlock()

	_, ignoreStatErr := os.Stat(filepath.Join(sourceRoot, "One Punch Man TV-2", "RUS Subs", ".ignore"))
	require.NoError(t, ignoreStatErr)

	// 3. Execute background remux via POST /anime/retry on recovered stalehash.
	retryStatus, retryBody := postHTTPForm(t, baseURL+"/anime/retry", url.Values{"hash": {"stalehash"}})
	require.Equal(t, http.StatusAccepted, retryStatus)
	require.Contains(t, retryBody, "Переупаковка запущена в фоне")

	expectedMKV := filepath.Join(targetCategoryDir, "Stale Show", "Season 01", "Stale Show - S01E01.mkv")
	require.Eventually(t, func() bool {
		logs, logErr := os.ReadFile(fixture.log)
		return logErr == nil && strings.Contains(string(logs), `"msg":"background remux completed"`)
	}, testReadyTimeout, 10*time.Millisecond)

	_, mkvErr := os.Stat(expectedMKV)
	require.NoError(t, mkvErr)

	qb.mu.Lock()
	require.Equal(t, []string{"zamazano"}, qb.createTagsCalls)
	require.Equal(t, []string{"stalehash:zamazano"}, qb.addTagsCalls)
	qb.mu.Unlock()

	cancel()
	require.NoError(t, waitFinished())

	finalStatus, finalErrText := readAnimeStatusFromSQLite(t, fixture.history, "stalehash")
	require.Equal(t, string(domain.StatusCompleted), finalStatus)
	require.Empty(t, finalErrText)
}

func seedAnimeRecordInSQLite(t *testing.T, historyDir string, anime *domain.Anime, plan *domain.AnimeEnrichmentPlan) {
	t.Helper()
	planJSON, err := json.Marshal(plan)
	require.NoError(t, err)
	anime.PlanJSON = string(planJSON)
	anime.PlanDigest = domain.ComputePlanDigest(planJSON)

	seedStore, err := db.New(historyDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	seedRepo := db.NewRepository(seedStore, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, seedRepo.SaveAnime(t.Context(), anime))
	require.NoError(t, seedStore.Close())
}

func TestRunWaitsForActiveAnimeRemuxOnShutdownBeforeClosingDB(t *testing.T) {
	sourceRoot := t.TempDir()
	targetCategoryDir := t.TempDir()
	fakeBinDir := t.TempDir()
	markerFile := filepath.Join(t.TempDir(), "mkvmerge-started")

	videoPath := filepath.Join(sourceRoot, "Show", "Show ep.01.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(videoPath), 0o750))
	require.NoError(t, os.WriteFile(videoPath, []byte("video-content"), 0o600))

	fakeMKVMerge := filepath.Join(fakeBinDir, "mkvmerge")
	fakeScript := fmt.Sprintf("#!/bin/sh\ntouch %q\nexec sleep 30\n", markerFile)
	//nolint:gosec // G306: тестовый исполняемый скрипт fake mkvmerge в t.TempDir()
	require.NoError(t, os.WriteFile(fakeMKVMerge, []byte(fakeScript), 0o755))
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"hash":"shutdownhash","name":"Show","category":"ani-raw","save_path":%q,"size":1024,"progress":1,"state":"uploading"}]`, sourceRoot)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsFilesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"name":"Show/Show ep.01.mkv","size":%d}]`, len("video-content"))
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"ani-raw":{"name":"ani-raw","savePath":%q},"ani-ready":{"name":"ani-ready","savePath":%q}}`, sourceRoot, targetCategoryDir)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)

	plan := domain.AnimeEnrichmentPlan{
		TorrentHash:      "shutdownhash",
		Title:            "Show",
		SeasonCode:       "01",
		Mode:             domain.ModeAuto,
		DefaultStrategy:  domain.StrategyRemux,
		SelectedStrategy: domain.StrategyRemux,
		Snapshot: domain.BuildInputSnapshot("shutdownhash", []domain.InputSnapshotFile{
			{Path: "Show/Show ep.01.mkv", Size: int64(len("video-content"))},
		}, "test", "test"),
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "01",
				BaseTargetName:  "Show - S01E01",
				RemuxTargetName: "Show - S01E01.mkv",
				VideoSourcePath: "Show/Show ep.01.mkv",
			},
		},
	}
	seedAnimeRecordInSQLite(t, fixture.history, &domain.Anime{
		ID:               "shutdown-id-1",
		TorrentHash:      "shutdownhash",
		Title:            "Show",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusFailed),
		SavePath:         sourceRoot,
		TargetPath:       filepath.Join(targetCategoryDir, "Show", "Season 01"),
	}, &plan)

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	retryStatus, _ := postHTTPForm(t, baseURL+"/anime/retry", url.Values{"hash": {"shutdownhash"}})
	require.Equal(t, http.StatusAccepted, retryStatus)

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(markerFile)
		return statErr == nil
	}, testReadyTimeout, 10*time.Millisecond)

	cancel()
	require.NoError(t, waitFinished())

	// Background remux must have written StatusFailed to SQLite before store.Close() ran.
	status, errText := readAnimeStatusFromSQLite(t, fixture.history, "shutdownhash")
	require.Equal(t, string(domain.StatusFailed), status)
	require.NotEmpty(t, errText)
}

type stubWaiter struct {
	release chan struct{}
}

func (s *stubWaiter) Wait() {
	<-s.release
}

func TestWaitAnimeProcessingRespectsBoundedTimeout(t *testing.T) {
	t.Parallel()

	t.Run("returns immediately when waiter finishes before timeout", func(t *testing.T) {
		t.Parallel()
		var logs syncLogBuffer
		w := &stubWaiter{release: make(chan struct{})}
		close(w.release)
		waitAnimeProcessing(w, testGracefulTimeout, slog.New(slog.NewJSONHandler(&logs, nil)))
		require.Empty(t, logs.String())
	})

	t.Run("logs warning and unblocks when waiter exceeds timeout", func(t *testing.T) {
		t.Parallel()
		var logs syncLogBuffer
		w := &stubWaiter{release: make(chan struct{})}
		defer close(w.release)
		waitAnimeProcessing(w, testShortShutdownLimit, slog.New(slog.NewJSONHandler(&logs, nil)))
		require.Contains(t, logs.String(), "timed out waiting for background anime processing tasks to stop")
	})
}

func readAnimeStatusFromSQLite(t *testing.T, historyDir, hash string) (status, errText string) {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: filepath.Join(historyDir, "zamazka.db"), RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	conn, err := sql.Open("sqlite", uri.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = conn.QueryRowContext(t.Context(), `SELECT processing_status, processing_error FROM anime WHERE torrent_hash = ?`, hash).Scan(&status, &errText)
	require.NoError(t, err)
	return status, errText
}

func extractApplyFormValues(t *testing.T, htmlBody string) url.Values {
	t.Helper()
	const formSelector = `form[action$="/analysis/apply"]`
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlBody))
	require.NoError(t, err)
	form := doc.Find(formSelector).First()
	require.Equal(t, 1, form.Length(), "expected form matching %s", formSelector)

	values := url.Values{}
	form.Find("input").Each(func(_ int, sel *goquery.Selection) {
		name, ok := sel.Attr("name")
		if !ok || name == "" {
			return
		}
		typ, _ := sel.Attr("type")
		if typ == "submit" || typ == "button" {
			return
		}
		val, _ := sel.Attr("value")
		values.Add(name, val)
	})
	form.Find("select").Each(func(_ int, sel *goquery.Selection) {
		name, ok := sel.Attr("name")
		if !ok || name == "" {
			return
		}
		selected := sel.Find("option[selected]").First()
		if selected.Length() == 0 {
			selected = sel.Find("option").First()
		}
		val, _ := selected.Attr("value")
		values.Add(name, val)
	})
	return values
}

type applyIntegrationQBServer struct {
	server        *httptest.Server
	mu            sync.Mutex
	movieFiles    []string
	movieSizes    []int64
	retryFiles    []string
	retrySizes    []int64
	renameCalls   []string
	setCatCalls   []string
	createTags    []string
	addTags       []string
	movieSaveDir  string
	seriesSaveDir string
	animeSaveDir  string
	animeReadyDir string
}

func newApplyIntegrationQBServer(t *testing.T, movieSaveDir, seriesSaveDir, animeSaveDir, animeReadyDir string) *applyIntegrationQBServer {
	t.Helper()
	stub := &applyIntegrationQBServer{
		movieFiles:    []string{"Dune (2021).BDRip.mkv", "readme.txt"},
		movieSizes:    []int64{2048, 64},
		retryFiles:    []string{"Show/Show ep.01.mkv"},
		retrySizes:    []int64{1024},
		movieSaveDir:  movieSaveDir,
		seriesSaveDir: seriesSaveDir,
		animeSaveDir:  animeSaveDir,
		animeReadyDir: animeReadyDir,
	}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			stub.handlePost(t, w, r)
		case http.MethodGet:
			stub.handleGet(t, w, r)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *applyIntegrationQBServer) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case testTorrentsInfoPath:
		s.mu.Lock()
		movieDir := s.movieSaveDir
		seriesDir := s.seriesSaveDir
		animeDir := s.animeSaveDir
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		cat := r.URL.Query().Get("category")
		switch cat {
		case "radarr":
			_, _ = fmt.Fprintf(w, `[{"hash":"moviehash1","name":"Dune (2021)","category":"radarr","save_path":%q,"size":2112,"progress":1,"state":"uploading","auto_tmm":false}]`, movieDir)
		case "sonarr":
			_, _ = fmt.Fprintf(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","save_path":%q,"size":2048,"progress":1,"state":"uploading","auto_tmm":false}]`, seriesDir)
		case testAnimePendingCategory:
			_, _ = fmt.Fprintf(w, `[{"hash":"retryhash1","name":"Show","category":"ani-raw","save_path":%q,"size":1024,"progress":1,"state":"uploading","auto_tmm":false}]`, animeDir)
		case "":
			_, _ = fmt.Fprintf(w, `[
				{"hash":"moviehash1","name":"Dune (2021)","category":"radarr","save_path":%q,"size":2112,"progress":1,"state":"uploading","auto_tmm":false},
				{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","save_path":%q,"size":2048,"progress":1,"state":"uploading","auto_tmm":false},
				{"hash":"retryhash1","name":"Show","category":"ani-raw","save_path":%q,"size":1024,"progress":1,"state":"uploading","auto_tmm":false}
			]`, movieDir, seriesDir, animeDir)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	case testTorrentsFilesPath:
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("hash") {
		case "moviehash1":
			s.mu.Lock()
			files := make([]map[string]any, 0, len(s.movieFiles))
			for i := range s.movieFiles {
				files = append(files, map[string]any{"name": s.movieFiles[i], "size": s.movieSizes[i]})
			}
			s.mu.Unlock()
			require.NoError(t, json.NewEncoder(w).Encode(files))
		case "serieshash1":
			_, _ = io.WriteString(w, `[{"name":"Stranger.Things.S05E01.1080p.mkv","size":1024},{"name":"Stranger.Things.S05E02.1080p.mkv","size":1024}]`)
		case "retryhash1":
			s.mu.Lock()
			files := make([]map[string]any, 0, len(s.retryFiles))
			for i := range s.retryFiles {
				files = append(files, map[string]any{"name": s.retryFiles[i], "size": s.retrySizes[i]})
			}
			s.mu.Unlock()
			require.NoError(t, json.NewEncoder(w).Encode(files))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	case testTorrentsCategoriesPath:
		s.mu.Lock()
		movieDir := s.movieSaveDir
		seriesDir := s.seriesSaveDir
		animeDir := s.animeSaveDir
		animeReadyDir := s.animeReadyDir
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"radarr":{"name":"radarr","savePath":%q},
			"movie":{"name":"movie","savePath":%q},
			"sonarr":{"name":"sonarr","savePath":%q},
			"series":{"name":"series","savePath":%q},
			"ani-raw":{"name":"ani-raw","savePath":%q},
			"ani-ready":{"name":"ani-ready","savePath":%q}
		}`, movieDir, movieDir, seriesDir, seriesDir, animeDir, animeReadyDir)
	default:
		t.Errorf("unexpected qBittorrent GET request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *applyIntegrationQBServer) handlePost(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == testQBLoginPath {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	require.NoError(t, r.ParseForm())

	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/api/v2/torrents/renameFile":
		s.renameCalls = append(s.renameCalls, r.PostForm.Get("hash")+":"+r.PostForm.Get("oldPath")+"->"+r.PostForm.Get("newPath"))
	case "/api/v2/torrents/setCategory":
		s.setCatCalls = append(s.setCatCalls, r.PostForm.Get("hashes")+":"+r.PostForm.Get("category"))
	case "/api/v2/torrents/createTags":
		s.createTags = append(s.createTags, r.PostForm.Get("tags"))
	case "/api/v2/torrents/addTags":
		s.addTags = append(s.addTags, r.PostForm.Get("hashes")+":"+r.PostForm.Get("tags"))
	default:
		t.Errorf("unexpected qBittorrent POST request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, "Ok.")
}

func (s *applyIntegrationQBServer) setMovieFiles(files []string, sizes []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.movieFiles = append([]string(nil), files...)
	s.movieSizes = append([]int64(nil), sizes...)
}

func (s *applyIntegrationQBServer) setRetryFiles(files []string, sizes []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retryFiles = append([]string(nil), files...)
	s.retrySizes = append([]int64(nil), sizes...)
}

func (s *applyIntegrationQBServer) snapshotCalls() (renames, setCats, addTags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.renameCalls...), append([]string(nil), s.setCatCalls...), append([]string(nil), s.addTags...)
}

func TestRunApplyMovieAndSeriesEndToEnd(t *testing.T) {
	movieSaveDir := t.TempDir()
	seriesSaveDir := t.TempDir()
	animeSaveDir := t.TempDir()
	animeReadyDir := t.TempDir()

	qb := newApplyIntegrationQBServer(t, movieSaveDir, seriesSaveDir, animeSaveDir, animeReadyDir)
	fixture := newCLIConfigFixture(t, qb.server.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// 1. Movie: Analyze -> DryRun -> Apply.
	movieAnalyzeStatus, _, movieAnalyzeBody := fetchHTTPText(t, baseURL+"/analysis?type=kino&hash=moviehash1")
	require.Equal(t, http.StatusOK, movieAnalyzeStatus)
	movieDryRunForm := extractApplyFormValues(t, movieAnalyzeBody)
	movieDryRunForm.Set("dry_run", "1")

	movieDryStatus, movieDryBody := postHTTPForm(t, baseURL+"/analysis/apply", movieDryRunForm)
	require.Equal(t, http.StatusOK, movieDryStatus)
	require.Contains(t, movieDryBody, `data-state="dry_run"`)
	require.Contains(t, movieDryBody, "Dune (2021).mkv")

	renames, setCats, _ := qb.snapshotCalls()
	require.Empty(t, renames)
	require.Empty(t, setCats)
	require.Equal(t, 0, countSQLiteRows(t, fixture.history, "kino", "moviehash1"))

	movieConfirmForm := extractApplyFormValues(t, movieDryBody)
	movieConfirmForm.Set("dry_run", "0")
	movieApplyStatus, movieApplyBody := postHTTPForm(t, baseURL+"/analysis/apply", movieConfirmForm)
	require.Equal(t, http.StatusOK, movieApplyStatus)
	require.Contains(t, movieApplyBody, `data-state="completed"`)
	require.Contains(t, movieApplyBody, "Готово")

	// 2. Series: Analyze -> DryRun -> Apply.
	seriesAnalyzeStatus, _, seriesAnalyzeBody := fetchHTTPText(t, baseURL+"/analysis?type=serial&hash=serieshash1")
	require.Equal(t, http.StatusOK, seriesAnalyzeStatus)
	seriesDryRunForm := extractApplyFormValues(t, seriesAnalyzeBody)
	seriesDryRunForm.Set("dry_run", "1")

	seriesDryStatus, seriesDryBody := postHTTPForm(t, baseURL+"/analysis/apply", seriesDryRunForm)
	require.Equal(t, http.StatusOK, seriesDryStatus)
	require.Contains(t, seriesDryBody, `data-state="dry_run"`)
	require.Contains(t, seriesDryBody, "Stranger Things - S05E01.mkv")

	require.Equal(t, 0, countSQLiteRows(t, fixture.history, "serial", "serieshash1"))

	seriesConfirmForm := extractApplyFormValues(t, seriesDryBody)
	seriesConfirmForm.Set("dry_run", "0")
	seriesApplyStatus, seriesApplyBody := postHTTPForm(t, baseURL+"/analysis/apply", seriesConfirmForm)
	require.Equal(t, http.StatusOK, seriesApplyStatus)
	require.Contains(t, seriesApplyBody, `data-state="completed"`)
	require.Contains(t, seriesApplyBody, "Готово")

	// Verify PostActions service is wired in main.go and serves the edit screen for the completed record.
	seriesApplyDoc, err := goquery.NewDocumentFromReader(strings.NewReader(seriesApplyBody))
	require.NoError(t, err)
	historyHref, hasHistoryLink := seriesApplyDoc.Find(`a[href*="/history/serial/"]`).First().Attr("href")
	require.True(t, hasHistoryLink, "expected history detail link in series apply result")
	editStatus, _, editBody := fetchHTTPText(t, fmt.Sprintf("http://127.0.0.1:%d%s/edit", port, strings.TrimSuffix(historyHref, "/")))
	require.Equal(t, http.StatusOK, editStatus)
	require.Contains(t, editBody, "Stranger Things")

	renames, setCats, _ = qb.snapshotCalls()
	require.Equal(t, []string{
		"moviehash1:Dune (2021).BDRip.mkv->Dune (2021).mkv",
		"serieshash1:Stranger.Things.S05E01.1080p.mkv->Stranger Things - S05E01.mkv",
		"serieshash1:Stranger.Things.S05E02.1080p.mkv->Stranger Things - S05E02.mkv",
	}, renames)
	require.Equal(t, []string{
		"moviehash1:movie",
		"serieshash1:series",
	}, setCats)

	cancel()
	require.NoError(t, waitFinished())

	// Verify persisted SQLite records with PlanJSON, PlanDigest, SavePath, CustomPattern, DetectedParts.
	repoStore, err := db.New(fixture.history, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	defer func() { _ = repoStore.Close() }()
	repo := db.NewRepository(repoStore, slog.New(slog.NewTextHandler(io.Discard, nil)))

	kino, err := repo.GetKinoByHash(t.Context(), "moviehash1")
	require.NoError(t, err)
	require.True(t, kino.Applied)
	require.Equal(t, "Dune", kino.Title)
	require.Equal(t, "2021", kino.Year)
	require.Equal(t, filepath.Clean(movieSaveDir), kino.SavePath)
	require.NotEmpty(t, kino.CustomPattern)
	require.NotEmpty(t, kino.DetectedParts)
	require.NotEmpty(t, kino.PlanJSON)
	require.Equal(t, domain.ComputePlanDigest([]byte(kino.PlanJSON)), kino.PlanDigest)

	serial, err := repo.GetSerialByHash(t.Context(), "serieshash1")
	require.NoError(t, err)
	require.True(t, serial.Applied)
	require.Equal(t, "Stranger Things", serial.Title)
	require.Equal(t, filepath.Clean(seriesSaveDir), serial.SavePath)
	require.NotEmpty(t, serial.CustomPattern)
	require.NotEmpty(t, serial.DetectedParts)
	require.NotEmpty(t, serial.PlanJSON)
	require.Equal(t, domain.ComputePlanDigest([]byte(serial.PlanJSON)), serial.PlanDigest)
}

func TestRunApplyBlocksOnFileChangeAndVerifiesRetrySnapshot(t *testing.T) {
	movieSaveDir := t.TempDir()
	seriesSaveDir := t.TempDir()
	animeSaveDir := t.TempDir()
	animeReadyDir := t.TempDir()
	fakeBinDir := t.TempDir()

	videoPath := filepath.Join(animeSaveDir, "Show", "Show ep.01.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(videoPath), 0o750))
	require.NoError(t, os.WriteFile(videoPath, []byte("video-content"), 0o600))

	fakeMKVMerge := filepath.Join(fakeBinDir, "mkvmerge")
	fakeScript := `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    out="$1"
    break
  fi
  shift
done
if [ -z "$out" ]; then
  exit 2
fi
printf '\x1a\x45\xdf\xa3fake-mkv-payload' > "$out"
exit 0
`
	//nolint:gosec // G306: тестовый исполняемый скрипт fake mkvmerge в t.TempDir()
	require.NoError(t, os.WriteFile(fakeMKVMerge, []byte(fakeScript), 0o755))
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	qb := newApplyIntegrationQBServer(t, movieSaveDir, seriesSaveDir, animeSaveDir, animeReadyDir)
	qb.setRetryFiles([]string{"Show/Show ep.01.mkv"}, []int64{int64(len("video-content"))})
	fixture := newCLIConfigFixture(t, qb.server.URL, false)

	// Seed failed anime remux record with valid PlanDigest and InputSnapshot.
	retryPlan := domain.AnimeEnrichmentPlan{
		TorrentHash:      "retryhash1",
		Title:            "Show",
		SeasonCode:       "01",
		Mode:             domain.ModeAuto,
		DefaultStrategy:  domain.StrategyRemux,
		SelectedStrategy: domain.StrategyRemux,
		Snapshot: domain.BuildInputSnapshot("retryhash1", []domain.InputSnapshotFile{
			{Path: "Show/Show ep.01.mkv", Size: int64(len("video-content"))},
		}, "test", "test"),
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "01",
				BaseTargetName:  "Show - S01E01",
				RemuxTargetName: "Show - S01E01.mkv",
				VideoSourcePath: "Show/Show ep.01.mkv",
			},
		},
	}
	seedAnimeRecordInSQLite(t, fixture.history, &domain.Anime{
		ID:               "retry-id-1",
		TorrentHash:      "retryhash1",
		Title:            "Show",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusFailed),
		ProcessingError:  "previous failure",
		SavePath:         animeSaveDir,
		TargetPath:       filepath.Join(animeReadyDir, "Show", "Season 01"),
	}, &retryPlan)

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// 1. Movie snapshot mismatch blocks before any mutation (409 Conflict).
	anStatus, _, anBody := fetchHTTPText(t, baseURL+"/analysis?type=kino&hash=moviehash1")
	require.Equal(t, http.StatusOK, anStatus)
	movieApplyForm := extractApplyFormValues(t, anBody)
	movieApplyForm.Set("dry_run", "0")

	// Simulate file size change by 1 byte in qBittorrent between analysis and apply.
	qb.setMovieFiles([]string{"Dune (2021).BDRip.mkv", "readme.txt"}, []int64{2049, 64})

	mismatchStatus, mismatchBody := postHTTPForm(t, baseURL+"/analysis/apply", movieApplyForm)
	require.Equal(t, http.StatusConflict, mismatchStatus)
	require.Contains(t, mismatchBody, "Файлы изменились")
	require.Contains(t, mismatchBody, "Повторить анализ")

	renames, setCats, addTags := qb.snapshotCalls()
	require.Empty(t, renames)
	require.Empty(t, setCats)
	require.Empty(t, addTags)
	require.Equal(t, 0, countSQLiteRows(t, fixture.history, "kino", "moviehash1"))

	// 2. Direct retry mismatch blocks before starting background remux (409 Conflict).
	qb.setRetryFiles([]string{"Show/Show ep.01.mkv", "Show/extra.txt"}, []int64{int64(len("video-content")), 10})
	retryMismatchStatus, retryMismatchBody := postHTTPForm(t, baseURL+"/anime/retry", url.Values{"hash": {"retryhash1"}})
	require.Equal(t, http.StatusConflict, retryMismatchStatus)
	require.Contains(t, retryMismatchBody, "Файлы изменились")
	require.Contains(t, retryMismatchBody, "Повторить анализ")

	statusAfterMismatch, _ := readAnimeStatusFromSQLite(t, fixture.history, "retryhash1")
	require.Equal(t, string(domain.StatusFailed), statusAfterMismatch)

	// 3. Restore matching files and verify direct retry runs and completes.
	qb.setRetryFiles([]string{"Show/Show ep.01.mkv"}, []int64{int64(len("video-content"))})
	retryOKStatus, retryOKBody := postHTTPForm(t, baseURL+"/anime/retry", url.Values{"hash": {"retryhash1"}})
	require.Equal(t, http.StatusAccepted, retryOKStatus)
	require.Contains(t, retryOKBody, "Переупаковка запущена в фоне")

	require.Eventually(t, func() bool {
		logs, logErr := os.ReadFile(fixture.log)
		return logErr == nil && strings.Contains(string(logs), `"msg":"background remux completed"`)
	}, testReadyTimeout, 10*time.Millisecond)

	_, mkvErr := os.Stat(filepath.Join(animeReadyDir, "Show", "Season 01", "Show - S01E01.mkv"))
	require.NoError(t, mkvErr)

	_, _, addTags = qb.snapshotCalls()
	require.Equal(t, []string{"retryhash1:zamazano"}, addTags)

	cancel()
	require.NoError(t, waitFinished())

	finalStatus, finalErrText := readAnimeStatusFromSQLite(t, fixture.history, "retryhash1")
	require.Equal(t, string(domain.StatusCompleted), finalStatus)
	require.Empty(t, finalErrText)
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

func TestRunReturnsErrorOnConfigAndDBErrors(t *testing.T) {
	t.Run("config error returns error", func(t *testing.T) {
		newCLIConfigFixture(t, "http://127.0.0.1:1", true)
		require.Error(t, Run(t.Context(), nil, io.Discard, defaultAppVersion))
	})

	t.Run("database error returns error and writes fatal reason to LOG_FILE", func(t *testing.T) {
		fixture := newCLIConfigFixture(t, "http://127.0.0.1:1", false)
		dbPath := filepath.Join(fixture.history, "zamazka.db")
		require.NoError(t, os.MkdirAll(fixture.history, 0o750))
		require.NoError(t, os.WriteFile(dbPath, []byte("corrupt non-sqlite"), 0o600))

		require.Error(t, Run(t.Context(), nil, io.Discard, defaultAppVersion))

		logs, err := os.ReadFile(fixture.log)
		require.NoError(t, err)
		require.Contains(t, string(logs), "failed to initialize database")
	})
}

func handleWelcomeQBRequest(
	t *testing.T,
	w http.ResponseWriter,
	r *http.Request,
	authenticated bool,
	logins, categoryRequests, unexpectedRequests *atomic.Int32,
) {
	t.Helper()
	if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
		logins.Add(1)
		if authenticated {
			http.SetCookie(w, &http.Cookie{Name: "welcome-sid", Value: "secret-sid", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if authenticated && r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath {
		categoryRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
		return
	}
	if authenticated && r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath && r.URL.Query().Get("category") == "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
		return
	}
	unexpectedRequests.Add(1)
	t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}

func assertOverviewOnlyRoutesBlocked(t *testing.T, baseURL string) {
	t.Helper()
	// Отказ стартового входа фиксирует режим «Только Обзор»: прямые маршруты возвращают 503 без вызовов qBittorrent.
	for _, path := range []string{"/downloads", "/history", "/history/serial/1/edit", "/orphans"} {
		unavailStatus, _, unavailBody := fetchHTTPText(t, baseURL+path)
		require.Equal(t, http.StatusServiceUnavailable, unavailStatus, "GET %s", path)
		require.Contains(t, unavailBody, "Только Обзор", "GET %s", path)
		require.Contains(t, unavailBody, "Вернуться к обзору", "GET %s", path)
	}
	for _, action := range []struct {
		path string
		form url.Values
	}{
		{path: "/analysis/apply", form: url.Values{"dry_run": {"1"}}},
		{path: "/orphans/scan", form: url.Values{}},
	} {
		postStatus, postBody := postHTTPForm(t, baseURL+action.path, action.form)
		require.Equal(t, http.StatusServiceUnavailable, postStatus, "POST %s", action.path)
		require.Contains(t, postBody, "Только Обзор", "POST %s", action.path)
	}
}

func TestRunOrphanScannerWiringAndShutdown(t *testing.T) {
	t.Run("overview-only mode does not start background scanner and returns 503 for orphans", runOrphanOverviewOnlyTest)
	t.Run("connected mode with positive interval runs background scan, wires web UI, and stops on cancel", runOrphanConnectedScanTest)
	t.Run("connected mode with zero interval disables background scan while keeping web UI wired", runOrphanDisabledIntervalTest)
	t.Run("waits for in-flight background scan to finish before returning", runOrphanShutdownWaitTest)
}

func newOrphanScanQBServer(t *testing.T, scanRequests *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath && r.URL.Query().Get("category") == "":
			scanRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runOrphanOverviewOnlyTest(t *testing.T) {
	var scanRequests atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == testTorrentsInfoPath {
			scanRequests.Add(1)
		}
		t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	status, _, body := fetchHTTPText(t, baseURL+"/orphans")
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Contains(t, body, "Только Обзор")

	cancel()
	require.NoError(t, waitFinished())
	require.Zero(t, scanRequests.Load())

	logs, err := os.ReadFile(fixture.log)
	require.NoError(t, err)
	require.NotContains(t, string(logs), "orphan scanner started")
}

func runOrphanConnectedScanTest(t *testing.T) {
	var scanRequests atomic.Int32
	qbServer := newOrphanScanQBServer(t, &scanRequests)

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	seedCompletedSerialForOrphanTest(t, fixture.history, "orphan-serial-1", "deadhash1", "Missing Show")

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	require.Eventually(t, func() bool {
		return scanRequests.Load() >= 1 && readSerialOrphanedFromSQLite(t, fixture.history, "deadhash1")
	}, testReadyTimeout, 10*time.Millisecond)

	status, _, body := fetchHTTPText(t, baseURL+"/orphans")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "Missing Show")

	cancel()
	require.NoError(t, waitFinished())

	logs, err := os.ReadFile(fixture.log)
	require.NoError(t, err)
	assertCLIContains(t, string(logs), "orphan scanner started", "orphan scan completed", "orphan scanner stopped")
}

func runOrphanDisabledIntervalTest(t *testing.T) {
	var scanRequests atomic.Int32
	qbServer := newOrphanScanQBServer(t, &scanRequests)

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	disabled := strings.Replace(string(fixture.contents), "orphan_scan_min = 10", "orphan_scan_min = 0", 1)
	require.NotEqual(t, string(fixture.contents), disabled)
	require.NoError(t, os.WriteFile(fixture.path, []byte(disabled), 0o600))

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	status, _, body := fetchHTTPText(t, baseURL+"/orphans")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "Потеряшки")
	require.Zero(t, scanRequests.Load())

	cancel()
	require.NoError(t, waitFinished())

	logs, err := os.ReadFile(fixture.log)
	require.NoError(t, err)
	require.NotContains(t, string(logs), "orphan scanner started")
	require.NotContains(t, string(logs), "orphan scanner stopped")
}

func runOrphanShutdownWaitTest(t *testing.T) {
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	t.Cleanup(func() { close(releaseScan) })
	var startOnce sync.Once

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath && r.URL.Query().Get("category") == "":
			startOnce.Do(func() { close(scanStarted) })
			select {
			case <-releaseScan:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	select {
	case <-scanStarted:
	case <-time.After(testReadyTimeout):
		t.Fatal("background orphan scan did not start")
	}

	cancel()
	require.NoError(t, waitFinished())

	// Wait must complete before run() returns and closes the logger and database.
	logs, err := os.ReadFile(fixture.log)
	require.NoError(t, err)
	assertCLIContains(t, string(logs), "orphan scanner started", "orphan scan aborted", "orphan scanner stopped")
}

func seedCompletedSerialForOrphanTest(t *testing.T, historyDir, id, hash, title string) {
	t.Helper()
	seedStore, err := db.New(historyDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	defer func() { _ = seedStore.Close() }()
	repo := db.NewRepository(seedStore, slog.New(slog.NewTextHandler(io.Discard, nil)))

	now := time.Now().UTC().Truncate(time.Second)
	saveDir := t.TempDir()
	row := &domain.Serial{
		ID:          id,
		TorrentHash: hash,
		Title:       title,
		Mode:        "auto",
		SavePath:    saveDir,
	}
	fact := &domain.EnrichmentFact{
		CompletedAt: now,
		Category:    "series",
		SourcePath:  saveDir,
		TargetPath:  saveDir,
		Summary: domain.HistorySummaryData{
			Title:    title,
			Subtitle: "S01",
			BasePath: saveDir,
		},
	}
	_, err = repo.SaveCompletedSerial(t.Context(), row, fact)
	require.NoError(t, err)
}

func readSerialOrphanedFromSQLite(t *testing.T, historyDir, hash string) bool {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: filepath.Join(historyDir, "zamazka.db"), RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	conn, err := sql.Open("sqlite", uri.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	var orphaned bool
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT orphaned FROM serial WHERE torrent_hash = ?`, hash).Scan(&orphaned))
	return orphaned
}

func TestRunMisconfiguredExternalLookupStartsAndReportsStatus(t *testing.T) {
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))
	t.Setenv("EXT_LOOKUP_ENABLED", "true")
	t.Setenv("EXT_LOOKUP_PROVIDER", "openserp")
	t.Setenv("EXT_LOOKUP_ENDPOINT", "")
	t.Setenv("EXT_LOOKUP_TIMEOUT", "5s")
	t.Setenv("EXT_LOOKUP_LANGUAGE", "ru")

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	status, _, overviewBody := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, overviewBody, "Недонастроен")

	dlStatus, _, _ := fetchHTTPText(t, baseURL+"/downloads")
	require.Equal(t, http.StatusOK, dlStatus)

	cancel()
	require.NoError(t, waitFinished())
}

func TestRunOverviewOnlyAllowsExternalLookupCheckAndBlocksAnalysisLookup(t *testing.T) {
	var healthCalls atomic.Int32
	openSERP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" {
			healthCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"healthy","uptime":"1m","engines":[{"name":"google","initialized":true,"status":"ready"},{"name":"duck","initialized":true,"status":"ready"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer openSERP.Close()

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))
	t.Setenv("EXT_LOOKUP_ENABLED", "true")
	t.Setenv("EXT_LOOKUP_PROVIDER", "openserp:mega")
	t.Setenv("EXT_LOOKUP_ENDPOINT", openSERP.URL)
	t.Setenv("EXT_LOOKUP_TIMEOUT", "3s")
	t.Setenv("EXT_LOOKUP_LANGUAGE", "ru")

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	status, _, overviewBody := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, overviewBody, "Настроен")
	require.Zero(t, healthCalls.Load(), "overview GET must not trigger OpenSERP /health")

	client := &http.Client{Timeout: 5 * time.Second}
	checkReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/external-lookup/check", http.NoBody)
	require.NoError(t, err)
	checkResp, err := client.Do(checkReq)
	require.NoError(t, err)
	checkBytes, err := io.ReadAll(checkResp.Body)
	require.NoError(t, checkResp.Body.Close())
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, checkResp.StatusCode)
	require.Contains(t, string(checkBytes), "Доступен")
	require.Contains(t, string(checkBytes), "google, duck")
	require.Equal(t, int32(1), healthCalls.Load())

	form := url.Values{"type": {"anime"}, "hash": {"h1"}, "lookup_source": {"title"}}
	lookupReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/analysis/lookup", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	lookupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lookupResp, err := client.Do(lookupReq)
	require.NoError(t, err)
	require.NoError(t, lookupResp.Body.Close())
	require.Equal(t, http.StatusServiceUnavailable, lookupResp.StatusCode)

	cancel()
	require.NoError(t, waitFinished())
}
