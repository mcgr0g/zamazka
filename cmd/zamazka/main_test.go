package main

import (
	"bytes"
	"context"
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
	testReadyTimeout       = 2 * time.Second
	testGracefulTimeout    = 500 * time.Millisecond
	testShortShutdownLimit = 50 * time.Millisecond
	testQBLoginPath        = "/api/v2/auth/login"
	testTorrentsFilesPath  = "/api/v2/torrents/files"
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
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsFilesPath:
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
						HasRootFolder: true,
						FolderPattern: "%t TV-%s",
						FilePattern:   "%* S%s ep.%e%*",
					},
				},
				HasExtras: false,
			},
		}

		parser := newAnimeParserFromConfig(cfg)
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

		parser := newAnimeParserFromConfig(cfg)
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

		parser := newAnimeParserFromConfig(cfg)
		require.Equal(t, mediaparse.AnimeExtrasRules{
			Directories: []string{"specials"},
			Markers:     []string{"pv"},
		}, parser.ExtrasRules())
	})
}

func TestRunServesAnimeAnalysisFromConfigAndQBittorrent(t *testing.T) {
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			cat := r.URL.Query().Get("category")
			w.Header().Set("Content-Type", "application/json")
			switch cat {
			case "ani-raw":
				_, _ = io.WriteString(w, `[{"hash":"animehash1","name":"One Punch Man TV-2","category":"ani-raw","size":4096,"progress":1,"state":"uploading"}]`)
			case "radarr":
				_, _ = io.WriteString(w, `[{"hash":"moviehash1","name":"Dune (2021).mkv","category":"radarr","size":2048,"progress":1,"state":"uploading"}]`)
			case "sonarr":
				_, _ = io.WriteString(w, `[{"hash":"serieshash1","name":"Stranger Things S05","category":"sonarr","size":2048,"progress":1,"state":"uploading"}]`)
			default:
				_, _ = io.WriteString(w, `[]`)
			}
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
		"[anime_parser.extras]\ndirectories = [\"extra\", \"extras\", \"bonus\", \"bonuses\", \"special\", \"specials\", \"ncop\", \"nced\", \"creditless\"]\nmarkers = [\"ncop\", \"nced\", \"nc avant\", \"nc b-part\", \"creditless\", \"textless\", \"clean op\", \"clean ed\", \"clean opening\", \"clean ending\"]",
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
	require.Equal(t, "animehash1", snap.TorrentHash)
	require.Equal(t, domain.AnimeAnalysisStateSuccess, snap.State)
	require.Contains(t, snap.Rules.Extras.Markers, "ncop")
	require.Contains(t, snap.ExtraFiles, "One Punch Man TV-2/Bonus/NCOP.mkv")

	// POST /analysis/apply returns 501 Not Implemented until anime-processing is wired.
	applyForm := url.Values{
		"type":                  {"anime"},
		"hash":                  {"animehash1"},
		"dry_run":               {"1"},
		"manual":                {"0"},
		"pattern":               {"%* S%s ep.%e%*"},
		"title":                 {"One Punch Man"},
		"season":                {"2"},
		"voice_group_name_0":    {"SHIZA Project"},
		"voice_group_enabled_0": {"1"},
		"voice_group_order_0":   {"1"},
		"sub_group_name_0":      {"AniDub"},
		"sub_group_enabled_0":   {"1"},
		"sub_group_order_0":     {"1"},
	}
	applyStatus, _ := postHTTPForm(t, baseURL+"/analysis/apply", applyForm)
	require.Equal(t, http.StatusNotImplemented, applyStatus)

	cancel()
	require.NoError(t, waitFinished())
}
