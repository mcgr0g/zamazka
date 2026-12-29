package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func startupTestConfig(address string) config.QBittorrentConfig {
	return config.QBittorrentConfig{
		Address: address, Username: "startup-user", Password: "startup-password-secret",
		ApiVersion: "v3", Timeout: time.Second, MaxRetries: 7, RetryDelay: time.Millisecond,
	}
}

func startupTestLogger(output io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestConnectQBittorrentKeepsSessionAndSettings(t *testing.T) {
	var logins, downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case testQBLoginPath:
			logins.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("login method = %s, want POST", r.Method)
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Form.Get("username") != "startup-user" || r.Form.Get("password") != "startup-password-secret" {
				t.Error("login did not use the supplied credentials")
			}
			http.SetCookie(w, &http.Cookie{Name: "server-chosen-session", Value: "session-cookie-secret", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/torrents/info":
			downloads.Add(1)
			cookie, err := r.Cookie("server-chosen-session")
			if err != nil || cookie.Value != "session-cookie-secret" {
				t.Error("the next request did not reuse the authenticated session")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "[]")
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := startupTestConfig(server.URL + "/")
	before := cfg
	result := connectQBittorrent(t.Context(), &cfg, startupTestLogger(io.Discard))
	if result.Client == nil || result.Failure != "" {
		t.Fatalf("expected an authenticated client without failure, got %+v", result)
	}
	if !reflect.DeepEqual(cfg, before) {
		t.Fatal("connecting mutated the caller's settings")
	}
	if _, err := result.Client.GetDownloads(t.Context(), "pending"); err != nil {
		t.Fatalf("request with the established session failed: %v", err)
	}
	if logins.Load() != 1 || downloads.Load() != 1 {
		t.Fatalf("got %d login and %d download requests, want one of each", logins.Load(), downloads.Load())
	}
}

func TestConnectQBittorrentRejectsLoginOnceWithoutSecrets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		cookie *http.Cookie
	}{
		{name: "no session", status: http.StatusOK},
		{name: "empty session", status: http.StatusOK, cookie: &http.Cookie{Name: "session", Path: "/"}},
		{name: "deleted session", status: http.StatusOK, cookie: &http.Cookie{Name: "session", Value: "cookie-secret", Path: "/", MaxAge: -1}},
		{name: "expired session", status: http.StatusOK, cookie: &http.Cookie{Name: "session", Value: "cookie-secret", Path: "/", Expires: time.Unix(1, 0)}},
		{name: "forbidden", status: http.StatusForbidden},
		{name: "server error", status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/api/v2/auth/login" {
					t.Errorf("unexpected request to %s", r.URL.Path)
				}
				if tc.cookie != nil {
					http.SetCookie(w, tc.cookie)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "raw-response-secret cookie-secret startup-password-secret")
			}))
			defer server.Close()
			address, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			address.User = url.UserPassword("url-user-secret", "url-password-secret")
			cfg := startupTestConfig(address.String())
			before := cfg
			var logs bytes.Buffer
			result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), singleAttemptStartupPolicy())
			if result.Client != nil || result.Failure == "" {
				t.Fatalf("expected only a safe failure, got %+v", result)
			}
			if !reflect.DeepEqual(cfg, before) {
				t.Fatal("a failed login mutated the caller's settings")
			}
			if requests.Load() != 1 {
				t.Fatalf("got %d requests, want exactly one", requests.Load())
			}
			for _, secret := range []string{server.URL, "url-user-secret", "url-password-secret", "raw-response-secret", "cookie-secret", cfg.Password} {
				if strings.Contains(result.Failure+logs.String(), secret) {
					t.Errorf("startup diagnostics expose %q", secret)
				}
			}
			if strings.Contains(strings.ToLower(result.Failure), "password") {
				t.Error("a server rejection must not be diagnosed as an incorrect password")
			}
		})
	}
}

func TestConnectQBittorrentFailureCategories(t *testing.T) {
	tlsServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an untrusted TLS connection must not reach the handler")
		w.WriteHeader(http.StatusForbidden)
	}))
	tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0)
	tlsServer.StartTLS()
	defer tlsServer.Close()
	closedServer := httptest.NewServer(http.NotFoundHandler())
	closedServer.Close()

	failures := make(map[string]bool)
	for _, tc := range []struct {
		name    string
		address string
		version string
		want    string
	}{
		{name: "adapter", address: closedServer.URL, version: "unknown", want: "client creation"},
		{name: "network", address: closedServer.URL, version: "v3", want: "network"},
		{name: "TLS", address: tlsServer.URL, version: "v3", want: "TLS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := startupTestConfig(tc.address)
			cfg.ApiVersion = tc.version
			var logs bytes.Buffer
			result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), singleAttemptStartupPolicy())
			if result.Client != nil || !strings.Contains(result.Failure, tc.want) {
				t.Fatalf("expected a %s failure without a client, got %+v", tc.name, result)
			}
			if strings.Contains(result.Failure+logs.String(), tc.address) {
				t.Error("startup diagnostics expose the connection URL")
			}
			if failures[result.Failure] {
				t.Error("different failure categories must remain distinguishable")
			}
			failures[result.Failure] = true
		})
	}
}

func TestConnectQBittorrentCancellationAndAttemptTimeout(t *testing.T) {
	for _, mode := range []string{"parent cancellation", "parent deadline", "attempt deadline"} {
		t.Run(mode, func(t *testing.T) {
			runCancellationOrTimeoutCase(t, mode)
		})
	}
}

func runCancellationOrTimeoutCase(t *testing.T, mode string) {
	t.Helper()
	started := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	parent, cancel := context.WithCancel(t.Context())
	if mode == "parent deadline" {
		cancel()
		parent, cancel = context.WithTimeout(t.Context(), 250*time.Millisecond)
	}
	defer cancel()
	cfg := startupTestConfig(server.URL)
	if mode == "attempt deadline" {
		cfg.Timeout = 100 * time.Millisecond
	}
	var logs bytes.Buffer
	finished := make(chan startupConnection, 1)
	go func() {
		finished <- connectQBittorrentWithPolicy(parent, &cfg, startupTestLogger(&logs), singleAttemptStartupPolicy())
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("login did not reach the local server")
	}
	if mode == "parent cancellation" {
		cancel()
	}
	assertCancellationResult(t, mode, parent, finished, cancel, &logs)
	if requests.Load() != 1 {
		t.Fatalf("got %d login requests, want exactly one", requests.Load())
	}
}

func assertCancellationResult(t *testing.T, mode string, parent context.Context, finished <-chan startupConnection, cancel context.CancelFunc, logs *bytes.Buffer) {
	t.Helper()
	select {
	case result := <-finished:
		if result.Client != nil {
			t.Fatal("an interrupted login returned a client")
		}
		if mode == "attempt deadline" {
			if parent.Err() != nil || !strings.Contains(result.Failure, "timed out") {
				t.Fatalf("expected an attempt timeout with a live parent, got %+v", result)
			}
		} else if result.Failure != "" || logs.Len() != 0 {
			t.Fatalf("process shutdown must not be reported as a connection failure: %+v; logs: %s", result, logs)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("login did not stop after cancellation or timeout")
	}
}

func TestConnectQBittorrentAlreadyCanceledDoesNotConnect(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	parent, cancel := context.WithCancel(t.Context())
	cancel()
	cfg := startupTestConfig(server.URL)
	result := connectQBittorrent(parent, &cfg, startupTestLogger(io.Discard))
	if result.Client != nil || result.Failure != "" || requests.Load() != 0 {
		t.Fatalf("canceled startup must return the zero result without requests: %+v, requests=%d", result, requests.Load())
	}
}

func TestStartupLoginContextDeadline(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second, 100 * time.Millisecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			before := time.Now()
			ctx, cancel := startupLoginContext(context.Background(), timeout)
			defer cancel()
			after := time.Now()
			want := timeout
			if want <= 0 {
				want = 5 * time.Second
			}
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Before(before.Add(want)) || deadline.After(after.Add(want)) {
				t.Fatalf("deadline = %v, want a %v bound", deadline, want)
			}
		})
	}
	parent, cancelParent := context.WithTimeout(context.Background(), time.Second)
	defer cancelParent()
	ctx, cancel := startupLoginContext(parent, 0)
	defer cancel()
	parentDeadline, _ := parent.Deadline()
	deadline, _ := ctx.Deadline()
	if !deadline.Equal(parentDeadline) {
		t.Fatal("the fallback timeout must not extend the parent's deadline")
	}
}

func TestStartupConnectionFailureNeverRetainsRawErrors(t *testing.T) {
	//nolint:gosec // G101: тестовый шаблон сырого секрета для проверки редактирования
	secret := "https://raw-user:raw-password@private-host/ cookie=raw-cookie raw-response"
	for _, err := range []error{
		errors.New(secret),
		&qbtypes.AdapterError{Message: secret},
		&qbtypes.AuthError{Message: secret},
		&qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork, Cause: errors.New(secret)},
		&qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS, Cause: errors.New(secret)},
		&qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout, Cause: errors.New(secret)},
		&qbtypes.ConnectionError{Kind: qbtypes.ConnectionKind(secret), Cause: errors.New(secret)},
	} {
		failure := startupConnectionFailure(fmt.Errorf("%s: %w", secret, err))
		if failure == "" {
			t.Fatal("an unknown failure must have a safe fallback")
		}
		for _, fragment := range []string{"https://", "raw-user", "raw-password", "private-host", "raw-cookie", "raw-response"} {
			if strings.Contains(failure, fragment) {
				t.Errorf("failure exposes %q", fragment)
			}
		}
	}
	if typ := reflect.TypeOf(startupConnection{}); typ.NumField() != 2 || typ.Field(0).Name != "Client" || typ.Field(1).Name != "Failure" {
		t.Fatal("startupConnection must retain only the client and the safe failure string")
	}
}

func TestConnectQBittorrentDoesNotFollowLoginRedirects(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var sourceRequests, destinationRequests atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				destinationRequests.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "redirect-session", Value: "redirect-cookie-secret", Path: "/"})
				_, _ = io.WriteString(w, "Ok.")
			}))
			defer destination.Close()
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceRequests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != testQBLoginPath {
					t.Errorf("unexpected initial login request: %s %s", r.Method, r.URL.Path)
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Form.Get("username") != "startup-user" || r.Form.Get("password") != "startup-password-secret" {
					t.Error("initial login did not send the configured credentials")
				}
				http.SetCookie(w, &http.Cookie{Name: "intermediate-session", Value: "intermediate-cookie-secret", Path: "/"})
				w.Header().Set("Location", destination.URL+"/api/v2/auth/login?redirect-url-secret")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "redirect-response-secret")
			}))
			defer source.Close()

			cfg := startupTestConfig(source.URL)
			var logs bytes.Buffer
			result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), singleAttemptStartupPolicy())
			if result.Client != nil || !strings.Contains(result.Failure, "authentication failed") {
				t.Fatalf("a redirected login must fail without a client, got %+v", result)
			}
			if got := sourceRequests.Load(); got != 1 {
				t.Errorf("initial server received %d requests, want exactly one", got)
			}
			if got := destinationRequests.Load(); got != 0 {
				t.Errorf("redirect destination received %d requests; credentials must not be forwarded", got)
			}
			for _, secret := range []string{source.URL, destination.URL, cfg.Username, cfg.Password, "redirect-cookie-secret", "intermediate-cookie-secret", "redirect-url-secret", "redirect-response-secret"} {
				if strings.Contains(result.Failure+logs.String(), secret) {
					t.Errorf("redirect diagnostics expose %q", secret)
				}
			}
		})
	}
}

func TestDefaultStartupRetryPolicyBounds(t *testing.T) {
	policy := defaultStartupRetryPolicy()
	if policy.maxBudget < 15*time.Second || policy.maxBudget > 20*time.Second {
		t.Fatalf("maxBudget = %v, want within [15s, 20s]", policy.maxBudget)
	}
	if len(policy.delays) < 4 {
		t.Fatalf("got %d retry delays, want at least 4", len(policy.delays))
	}
	var totalDelay time.Duration
	for _, d := range policy.delays {
		if d <= 0 {
			t.Fatalf("retry delay must be positive, got %v", d)
		}
		totalDelay += d
	}
	if totalDelay >= 15*time.Second {
		t.Fatalf("total backoff delay = %v, must stay below 15s for fast ECONNREFUSED fallback", totalDelay)
	}
}

func TestConnectQBittorrentRetriesTransientErrorsUntilSuccess(t *testing.T) {
	fastPolicy := startupRetryPolicy{
		delays:    []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond},
		maxBudget: 2 * time.Second,
	}

	t.Run("network error recovers on third attempt", func(t *testing.T) {
		runStartupRetryNetworkRecovery(t, fastPolicy)
	})
	t.Run("attempt timeout recovers on second attempt", func(t *testing.T) {
		runStartupRetryTimeoutRecovery(t, fastPolicy)
	})
}

func runStartupRetryNetworkRecovery(t *testing.T, policy startupRetryPolicy) {
	t.Helper()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testQBLoginPath {
			if attempts.Add(1) < 3 {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Error("expected http.Hijacker")
					return
				}
				conn, _, err := hj.Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "recovered-cookie-secret", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		if r.URL.Path == testTorrentsInfoPath {
			cookie, err := r.Cookie("sid")
			if err != nil || cookie.Value != "recovered-cookie-secret" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "[]")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	cfg := startupTestConfig(server.URL)
	var logs bytes.Buffer
	result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), policy)
	if result.Client == nil || result.Failure != "" {
		t.Fatalf("expected recovered client, got %+v", result)
	}
	if attempts.Load() != 3 {
		t.Fatalf("got %d login attempts, want 3", attempts.Load())
	}
	if _, err := result.Client.GetDownloads(t.Context(), "pending"); err != nil {
		t.Fatalf("authenticated request failed after retry recovery: %v", err)
	}
	logText := logs.String()
	if !strings.Contains(logText, "retrying") {
		t.Fatalf("expected retry log entry, got %s", logText)
	}
	for _, secret := range []string{server.URL, cfg.Password, "recovered-cookie-secret"} {
		if strings.Contains(logText, secret) {
			t.Errorf("retry logs expose %q", secret)
		}
	}
}

func runStartupRetryTimeoutRecovery(t *testing.T, policy startupRetryPolicy) {
	t.Helper()
	var attempts atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok-after-timeout", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
	}))
	defer server.Close()
	defer close(release)

	cfg := startupTestConfig(server.URL)
	cfg.Timeout = 40 * time.Millisecond
	var logs bytes.Buffer
	result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), policy)
	if result.Client == nil || result.Failure != "" {
		t.Fatalf("expected client after timeout retry, got %+v", result)
	}
	if attempts.Load() != 2 {
		t.Fatalf("got %d login attempts, want 2", attempts.Load())
	}
	if !strings.Contains(logs.String(), "retrying") {
		t.Fatalf("expected retry log entry, got %s", logs.String())
	}
}

func TestConnectQBittorrentRetriesExhaustedEntersFailureWithoutSecrets(t *testing.T) {
	closedServer := httptest.NewServer(http.NotFoundHandler())
	closedServer.Close()

	policy := startupRetryPolicy{
		delays:    []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond},
		maxBudget: time.Second,
	}
	cfg := startupTestConfig(closedServer.URL)
	var logs bytes.Buffer
	result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), policy)
	if result.Client != nil || !strings.Contains(result.Failure, "network") {
		t.Fatalf("expected network failure after retries exhausted, got %+v", result)
	}
	logText := logs.String()
	if got := strings.Count(logText, "retrying"); got != 3 {
		t.Fatalf("got %d retry log entries, want 3; logs: %s", got, logText)
	}
	for _, secret := range []string{closedServer.URL, cfg.Password} {
		if strings.Contains(result.Failure+logText, secret) {
			t.Errorf("exhausted retry diagnostics expose %q", secret)
		}
	}
}

func TestConnectQBittorrentStopsRetriesOnBudgetExpiry(t *testing.T) {
	var attempts atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)

	policy := startupRetryPolicy{
		delays:    []time.Duration{30 * time.Millisecond, 30 * time.Millisecond, 30 * time.Millisecond},
		maxBudget: 80 * time.Millisecond,
	}
	cfg := startupTestConfig(server.URL)
	cfg.Timeout = 60 * time.Millisecond
	result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(io.Discard), policy)
	if result.Client != nil || !strings.Contains(result.Failure, "timed out") {
		t.Fatalf("expected timeout failure on budget expiry, got %+v", result)
	}
	if attempts.Load() >= 4 {
		t.Fatalf("expected budget to cut retries short, got %d attempts", attempts.Load())
	}
}

func TestConnectQBittorrentCancelDuringBackoffReturnsZero(t *testing.T) {
	var attempts atomic.Int32
	failed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("expected http.Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
		close(failed)
	}))
	defer server.Close()

	policy := startupRetryPolicy{
		delays:    []time.Duration{2 * time.Second},
		maxBudget: 5 * time.Second,
	}
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()

	cfg := startupTestConfig(server.URL)
	finished := make(chan startupConnection, 1)
	go func() {
		finished <- connectQBittorrentWithPolicy(parent, &cfg, startupTestLogger(io.Discard), policy)
	}()

	select {
	case <-failed:
	case <-time.After(time.Second):
		t.Fatal("first attempt did not reach server")
	}
	start := time.Now()
	cancel()

	select {
	case result := <-finished:
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("cancellation during backoff took too long: %v", time.Since(start))
		}
		if result.Client != nil || result.Failure != "" || attempts.Load() != 1 {
			t.Fatalf("expected zero result with 1 attempt, got %+v, attempts=%d", result, attempts.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("did not exit promptly after cancellation during backoff")
	}
}

func TestConnectQBittorrentDoesNotRetryNonTransientErrors(t *testing.T) {
	policy := startupRetryPolicy{
		delays:    []time.Duration{5 * time.Millisecond, 5 * time.Millisecond},
		maxBudget: time.Second,
	}

	tlsServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("untrusted TLS server must not receive request")
		w.WriteHeader(http.StatusForbidden)
	}))
	tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0)
	tlsServer.StartTLS()
	defer tlsServer.Close()

	for _, tc := range []struct {
		name      string
		status    int
		version   string
		useTLS    bool
		wantReqs  int32
		wantError string
	}{
		{name: "HTTP 403", status: http.StatusForbidden, version: "v3", wantReqs: 1, wantError: "authentication failed"},
		{name: "HTTP 500", status: http.StatusInternalServerError, version: "v3", wantReqs: 1, wantError: "authentication failed"},
		{name: "HTTP 200 missing cookie", status: http.StatusOK, version: "v3", wantReqs: 1, wantError: "authentication failed"},
		{name: "adapter error", version: "unknown", wantReqs: 0, wantError: "client creation"},
		{name: "TLS error", version: "v3", useTLS: true, wantReqs: 0, wantError: "TLS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqs atomic.Int32
			addr := tlsServer.URL
			if !tc.useTLS {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reqs.Add(1)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, "Ok.")
				}))
				defer srv.Close()
				addr = srv.URL
			}
			cfg := startupTestConfig(addr)
			cfg.ApiVersion = tc.version
			var logs bytes.Buffer
			result := connectQBittorrentWithPolicy(t.Context(), &cfg, startupTestLogger(&logs), policy)
			if result.Client != nil || !strings.Contains(result.Failure, tc.wantError) {
				t.Fatalf("expected failure containing %q, got %+v", tc.wantError, result)
			}
			if reqs.Load() != tc.wantReqs {
				t.Fatalf("got %d requests, want %d", reqs.Load(), tc.wantReqs)
			}
			if strings.Contains(logs.String(), "retrying") {
				t.Fatalf("non-transient error must not retry; logs: %s", logs.String())
			}
		})
	}
}
