package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
)

// Open the existing database, not db.New: the login observer must not prepare
// history itself or accidentally make a broken startup sequence pass.
func checkStartupHistory(ctx context.Context, history string) error {
	uri := url.URL{Scheme: "file", Path: filepath.Join(history, "zamazka.db"), RawQuery: "mode=rw"}
	store, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	tx, err := store.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO kino (id, torrent_hash, title, mode, save_path) VALUES ('startup-probe', 'startup-probe', 'startup history', 'manual', '/startup')`); err != nil {
		return fmt.Errorf("write history before login: %w", err)
	}
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM kino WHERE id = 'startup-probe'`).Scan(&title); err != nil {
		return fmt.Errorf("read history before login: %w", err)
	}
	if title != "startup history" {
		return fmt.Errorf("history read returned %q", title)
	}
	return tx.Rollback()
}

// Observe a production log before checking that the command stays alive and
// stops only when canceled.
//
//nolint:staticcheck // ST1008: устоявшийся порядок (err, logs) в тестах запуска
func observeRunLog(t *testing.T, logPath, message string, operation func(context.Context) error) (runErr error, logs string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		runErr = operation(ctx)
		close(finished)
	}()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("startup did not stop after cancellation")
		}
	}()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-finished:
			t.Fatalf("startup exited before cancellation: %v", runErr)
		case <-deadline.C:
			t.Fatalf("startup did not log %q", message)
		case <-ticker.C:
			//nolint:gosec // G304: logPath создан в t.TempDir()
			logs, err := os.ReadFile(logPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(logs), `"msg":"`+message+`"`) {
				continue
			}
			select {
			case <-finished:
				t.Fatalf("ready application exited without cancellation: %v", runErr)
			case <-time.After(20 * time.Millisecond):
			}
			cancel()
			select {
			case <-finished:
			case <-deadline.C:
				t.Fatal("ready application did not stop after cancellation")
			}
			//nolint:gosec // G304: logPath создан в t.TempDir()
			rawLogs, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			return runErr, string(rawLogs)
		}
	}
}

func TestRunConnectsOnceAfterHistoryIsReadableAndWritable(t *testing.T) {
	var logins atomic.Int32
	historyCheck := make(chan error, 1)
	history := filepath.Join(t.TempDir(), "history")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath && r.URL.Query().Get("category") == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != testQBLoginPath {
			t.Errorf("startup must not fetch downloads: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if logins.Add(1) == 1 {
			historyCheck <- checkStartupHistory(r.Context(), history)
		}
		http.SetCookie(w, &http.Cookie{Name: "startup-session", Value: "private-session", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	t.Setenv("DATA_DIR", history)
	err, logs := observeRunLog(t, fixture.log, "application ready", run)
	if err != nil {
		t.Fatalf("authenticated startup must stop normally: %v", err)
	}
	if logins.Load() != 1 {
		t.Fatalf("got %d login attempts, want one", logins.Load())
	}
	if histErr := <-historyCheck; histErr != nil {
		t.Fatal(histErr)
	}
	assertCLIContains(t, logs, "qBittorrent authentication successful", "application ready", "shutting down gracefully")
	assertCLINoSecrets(t, logs, err, cliEnvPassword, "private-session")
	fixture.assertUnchanged(t)
}

func TestRunHistoryFailurePreventsEveryNetworkRequest(t *testing.T) {
	for _, kind := range []string{"file instead of directory", "unwritable history"} {
		t.Run(kind, func(t *testing.T) {
			runHistoryFailureCase(t, kind)
		})
	}
}

func runHistoryFailureCase(t *testing.T, kind string) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	history := filepath.Join(t.TempDir(), "history")
	if kind == "file instead of directory" {
		if err := os.WriteFile(history, nil, 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		store, err := db.New(history, startupTestLogger(io.Discard))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		protectStartupDirectory(t, history)
		if err := checkStartupHistory(t.Context(), history); err == nil {
			t.Fatal("fixture must really reject SQLite history writes")
		}
	}
	t.Setenv("DATA_DIR", history)
	err := run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "failed to initialize database") {
		t.Fatalf("history failure must remain fatal with a reason: %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("history failure must preserve its cause")
	}
	if kind == "file instead of directory" {
		var pathErr *os.PathError
		if !errors.As(err, &pathErr) || pathErr.Path != history {
			t.Fatalf("history failure must identify the inaccessible directory: %v", err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("history failure caused %d network requests", requests.Load())
	}
	assertHistoryFailureLog(t, fixture.log)
	fixture.assertUnchanged(t)
}

func assertHistoryFailureLog(t *testing.T, logPath string) {
	t.Helper()
	//nolint:gosec // G304: logPath создан в t.TempDir()
	logs, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(logs), "failed to initialize database") {
		t.Fatalf("fatal database error must be written to LOG_FILE: %s", logs)
	}
	if strings.Contains(string(logs), "application ready") {
		t.Fatal("application must not report readiness without history")
	}
}

func protectStartupDirectory(t *testing.T, dir string) {
	t.Helper()
	//nolint:gosec // G302: для проверки отказа записи требуется read-only каталог 0500
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//nolint:gosec // G302: восстановление прав каталога теста 0700 для очистки t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	probe := filepath.Join(dir, "write-permission-probe")
	//nolint:gosec // G304: probe в t.TempDir()
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_ = f.Close()
		_ = os.Remove(probe)
		t.Skip("directory write permissions are bypassed by this user")
	}
	if !os.IsPermission(err) {
		t.Fatalf("fixture must reject writes through permissions: %v", err)
	}
}

func TestRunReadableConfigurationDoesNotNeedWriteAccess(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	history := filepath.Join(t.TempDir(), "separate-history")
	t.Setenv("DATA_DIR", history)
	// The log destination remains writable independently of the TOML source.
	if err := os.MkdirAll(filepath.Dir(fixture.log), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fixture.path, 0400); err != nil {
		t.Fatal(err)
	}
	var err error
	fixture.before, err = os.Stat(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	protectStartupDirectory(t, filepath.Dir(fixture.path))
	f, err := os.OpenFile(fixture.path, os.O_WRONLY, 0)
	if err == nil {
		_ = f.Close()
		t.Fatal("fixture must really deny writes to the configuration file")
	}
	if !os.IsPermission(err) {
		t.Fatal(err)
	}
	err, logs := observeRunLog(t, fixture.log, "application ready", run)
	if err != nil {
		t.Fatalf("readable configuration must not require write access: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("got %d login attempts, want one", requests.Load())
	}
	assertCLIContains(t, logs, "application ready", "qBittorrent authentication failed")
	if err := checkStartupHistory(t.Context(), history); err != nil {
		t.Fatal(err)
	}
	fixture.assertUnchanged(t)
}

func TestRunCancellationDuringLoginIsNotConnectionFailure(t *testing.T) {
	started := make(chan struct{})
	requestCanceled := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if requests.Add(1) != 1 {
			t.Error("startup retried login")
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
		close(requestCanceled)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("startup exited before login: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("startup did not reach login")
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("shutdown during login must be normal: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startup did not finish after cancellation")
	}
	select {
	case <-requestCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not stop the HTTP login")
	}
	logs, err := os.ReadFile(fixture.log)
	if err != nil {
		t.Fatal(err)
	}
	assertCLIContains(t, string(logs), "shutting down gracefully")
	for _, unwanted := range []string{"connection failed", "authentication failed", "application ready"} {
		if strings.Contains(string(logs), unwanted) {
			t.Fatalf("shutdown during login must not report %q", unwanted)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("got %d login requests, want one", requests.Load())
	}
	if err := checkStartupHistory(t.Context(), fixture.history); err != nil {
		t.Fatalf("history must remain usable after interrupted startup: %v", err)
	}
}

func TestRunConnectionFailureLogsNoSecretsAndRemainsAlive(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "private-cookie", Value: "private-cookie-value", Path: "/"})
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "private-response-body "+cliEnvPassword)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	contents := append([]byte("LOG_LEVEL_APP = \"ERROR\"\n"), fixture.contents...)
	if writeErr := os.WriteFile(fixture.path, contents, 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	var standardLogs bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&standardLogs)
	defer log.SetOutput(previousOutput)
	err, logs := observeRunLog(t, fixture.log, "qBittorrent unavailable; continuing without connection", run)
	if err != nil {
		t.Fatalf("connection refusal must not prevent normal shutdown: %v", err)
	}
	assertCLIContains(t, logs, `"level":"ERROR"`, "qBittorrent authentication failed")
	assertCLINoSecrets(t, logs+standardLogs.String(), err, server.URL, "private-response-body", "private-cookie-value", cliEnvPassword, cliFilePassword, fixture.embeddedPassword)
	if requests.Load() != 1 {
		t.Fatalf("got %d login requests, want one", requests.Load())
	}

	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	address.User = url.UserPassword("private-url-user", "private-url-password")
	t.Setenv("QBIT_ADDRESS", address.String())
	err = run(t.Context())
	assertCLINoSecrets(t, "", err, address.String(), "private-url-user", "private-url-password")
	assertCLILoadError(t, err, config.StageValidate, "QBIT_ADDRESS", "qbittorrent.address")
	assertCLIContains(t, err.Error(), "; correct or unset the environment variable")
}

func TestRunStartupRecoveryFailureStopsBeforeWebUIAndLogsError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		seedDB      func(t *testing.T, historyDir string)
		wantErrPart string
	}{
		{
			name: "RecoverStaleProcessing failure",
			seedDB: func(t *testing.T, historyDir string) {
				t.Helper()
				store, err := db.New(historyDir, startupTestLogger(io.Discard))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				_, err = store.ExecContext(t.Context(), `
					INSERT INTO anime (id, torrent_hash, title, strategy, mode, processing_status, applied, save_path)
					VALUES ('stale-1', 'hash-stale-1', 'Stale Show', 'remux', 'auto', 'processing', 0, '/dl/stale');
					CREATE TRIGGER reject_stale_recovery BEFORE UPDATE ON anime
					BEGIN SELECT RAISE(ABORT, 'stale recovery denied'); END;
				`)
				if err != nil {
					t.Fatal(err)
				}
			},
			wantErrPart: "failed to recover stale anime processing",
		},
		{
			name: "RecoverRemuxFinalizations failure",
			seedDB: func(t *testing.T, historyDir string) {
				t.Helper()
				store, err := db.New(historyDir, startupTestLogger(io.Discard))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				_, err = store.ExecContext(t.Context(), `
					INSERT INTO anime (id, torrent_hash, title, strategy, mode, processing_status, applied, save_path, remux_finalization_json)
					VALUES ('stage-bad-1', 'hash-stage-bad', 'Bad Stage', 'remux', 'auto', 'processing', 0, '/dl/bad', '{invalid-json');
				`)
				if err != nil {
					t.Fatal(err)
				}
			},
			wantErrPart: "failed to recover remux finalizations",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
					http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
					_, _ = io.WriteString(w, "Ok.")
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer qbServer.Close()

			fixture := newCLIConfigFixture(t, qbServer.URL, false)
			t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))
			tc.seedDB(t, fixture.history)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := run(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("expected %q, got %v", tc.wantErrPart, err)
			}

			logs, readErr := os.ReadFile(fixture.log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			logText := string(logs)
			if !strings.Contains(logText, tc.wantErrPart) {
				t.Fatalf("expected error %q to be logged to LOG_FILE, got:\n%s", tc.wantErrPart, logText)
			}
			if strings.Contains(logText, `"msg":"application ready"`) {
				t.Fatalf("web UI must not start when recovery fails, logs:\n%s", logText)
			}
		})
	}
}

func TestRunRedownloadScannerLifecycle(t *testing.T) {
	t.Run("auto starts scanner and stops before db closes", func(t *testing.T) {
		server := newRedownloadLifecycleQBStub(t, true)
		fixture := newCLIConfigFixture(t, server.URL, false)
		enableAutoRedownloadInFixture(t, fixture.path, fixture.contents)
		t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

		err, logs := observeRunLogs(t, fixture.log, []string{"application ready", "redownload scanner started"}, 3*time.Second, run)
		if err != nil {
			t.Fatalf("auto redownload startup must stop normally: %v", err)
		}
		assertCLIContains(t, logs,
			`"msg":"redownload scanner started"`,
			`"msg":"redownload scanner stopped"`,
			`"msg":"shutting down gracefully"`,
		)
		for _, unwanted := range []string{
			"fatal error closing database",
			"timed out waiting for background redownload scanner to stop",
			"database is closed",
		} {
			if strings.Contains(logs, unwanted) {
				t.Fatalf("unexpected log entry %q in:\n%s", unwanted, logs)
			}
		}
		if histErr := checkStartupHistory(t.Context(), fixture.history); histErr != nil {
			t.Fatal(histErr)
		}
	})

	t.Run("manual does not start redownload scanner", func(t *testing.T) {
		server := newRedownloadLifecycleQBStub(t, true)
		fixture := newCLIConfigFixture(t, server.URL, false)
		t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

		err, logs := observeRunLog(t, fixture.log, "application ready", run)
		if err != nil {
			t.Fatalf("manual redownload startup must stop normally: %v", err)
		}
		if strings.Contains(logs, "redownload scanner started") {
			t.Fatalf("manual strategy must not start redownload scanner:\n%s", logs)
		}
	})

	t.Run("overview only does not start redownload scanner even in auto strategy", func(t *testing.T) {
		server := newRedownloadLifecycleQBStub(t, false)
		fixture := newCLIConfigFixture(t, server.URL, false)
		enableAutoRedownloadInFixture(t, fixture.path, fixture.contents)
		t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

		err, logs := observeRunLog(t, fixture.log, "application ready", run)
		if err != nil {
			t.Fatalf("overview-only startup must stop normally: %v", err)
		}
		assertCLIContains(t, logs, "qBittorrent unavailable; continuing without connection")
		if strings.Contains(logs, "redownload scanner started") {
			t.Fatalf("overview-only mode must not start redownload scanner:\n%s", logs)
		}
	})
}

func newRedownloadLifecycleQBStub(t *testing.T, allowLogin bool) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
			if !allowLogin {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "lifecycle-sid", Value: "ok", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		if allowLogin && r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	return server
}

func enableAutoRedownloadInFixture(t *testing.T, configPath string, baseContents []byte) {
	t.Helper()
	content := string(baseContents)
	if !strings.Contains(content, `strategy = "manual"`) {
		t.Fatal(`fixture must contain strategy = "manual"`)
	}
	updated := strings.Replace(content, `strategy = "manual"`, `strategy = "auto"`, 1)
	if err := os.WriteFile(configPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
}

//nolint:staticcheck // ST1008: устоявшийся порядок (err, logs) в тестах запуска
func observeRunLogs(t *testing.T, logPath string, messages []string, timeout time.Duration, operation func(context.Context) error) (runErr error, logs string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		runErr = operation(ctx)
		close(finished)
	}()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("startup did not stop after cancellation")
		}
	}()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case <-finished:
			t.Fatalf("startup exited before cancellation: %v", runErr)
		case <-deadline.C:
			t.Fatalf("startup did not log all messages %v", messages)
		case <-ticker.C:
			if !logContainsAllMessages(t, logPath, messages) {
				continue
			}
			cancel()
			select {
			case <-finished:
			case <-deadline.C:
				t.Fatal("ready application did not stop after cancellation")
			}
			//nolint:gosec // G304: logPath создан в t.TempDir()
			rawLogs, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			return runErr, string(rawLogs)
		}
	}
}

func logContainsAllMessages(t *testing.T, logPath string, messages []string) bool {
	t.Helper()
	//nolint:gosec // G304: logPath создан в t.TempDir()
	raw, err := os.ReadFile(logPath)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, msg := range messages {
		if !strings.Contains(text, `"msg":"`+msg+`"`) {
			return false
		}
	}
	return true
}

func TestRunRetriesTransientTimeoutAndStartsConnected(t *testing.T) {
	var logins atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
			if logins.Add(1) == 1 {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "retry-sid", Value: "ok-after-retry", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	defer close(release)

	fixture := newCLIConfigFixture(t, server.URL, false)
	updated := strings.Replace(string(fixture.contents), `timeout = "800ms"`, `timeout = "80ms"`, 1)
	if err := os.WriteFile(fixture.path, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEB_PORT", strconv.Itoa(reserveLoopbackPort(t)))

	err, logs := observeRunLogs(t, fixture.log, []string{"qBittorrent authentication successful", "application ready"}, 4*time.Second, run)
	if err != nil {
		t.Fatalf("startup with transient login timeout must succeed: %v", err)
	}
	if logins.Load() != 2 {
		t.Fatalf("got %d login attempts, want 2", logins.Load())
	}
	assertCLIContains(t, logs, "qBittorrent startup connection attempt failed; retrying", "qBittorrent authentication successful", "application ready")
	assertCLINoSecrets(t, logs, err, server.URL, "ok-after-retry", cliEnvPassword)
}
