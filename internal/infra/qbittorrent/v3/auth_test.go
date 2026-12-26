package v3_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/qbittorrent"
	"zamazka/internal/infra/qbittorrent/types"
	v3 "zamazka/internal/infra/qbittorrent/v3"
)

func loginClient(t *testing.T, address string, timeout time.Duration) types.Client {
	t.Helper()
	client, err := v3.New(&config.QBittorrentConfig{
		Address: address, Username: "private-user", Password: "private-password", Timeout: timeout, MaxRetries: 1,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func assertSafeLoginError(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected login failure")
	}
	for _, secret := range secrets {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error disclosed private data %q", secret)
		}
	}
}

func newLoginSessionTestServer(t *testing.T, prefix, setCookie string, status int, valid bool, wantCookie string) *httptest.Server {
	t.Helper()
	wantCookieName, _, _ := strings.Cut(setCookie, "=")
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix+"/api/v2/auth/login" {
			if r.Method != http.MethodPost || r.Header.Get("Cookie") != "" {
				t.Errorf("login must be POST without prior cookies")
			}
			if setCookie != "" {
				w.Header().Set("Set-Cookie", setCookie)
			}
			w.WriteHeader(status)
			if status != http.StatusNoContent {
				_, _ = io.WriteString(w, "private-response private-password")
			}
			return
		}
		cookie, err := r.Cookie(wantCookieName)
		if valid {
			if err != nil || cookie.Value != wantCookie {
				t.Error("subsequent request did not send the server cookie name and value")
			}
		} else if r.Header.Get("Cookie") != "" {
			t.Error("failed login retained cookies")
		}
		_, _ = io.WriteString(w, "[]")
	}))
}

func TestLoginSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cookie string
		status int
		valid  bool
		prefix string
	}{
		{name: "server cookie name", cookie: "server_session_478=private-cookie; Path=/; HttpOnly", status: 200, valid: true},
		{name: "no content with port-scoped cookie", cookie: "QBT_SID_8080=private-cookie; Path=/; HttpOnly; SameSite=Lax", status: 204, valid: true},
		{name: "future expiry", cookie: "server_session_478=private-cookie; Path=/; Expires=Fri, 01 Jan 2100 00:00:00 GMT", status: 200, valid: true},
		{name: "API prefix", cookie: "server_session_478=private-cookie; Path=/qbit/api/v2", status: 200, valid: true, prefix: "/qbit"},
		{name: "max age overrides past expiry", cookie: "server_session_478=private-cookie; Path=/; Max-Age=60; Expires=Thu, 01 Jan 1970 00:00:00 GMT", status: 200, valid: true},
		{name: "matching domain", cookie: "server_session_478=private-cookie; Path=/; Domain=127.0.0.1", status: 200, valid: true},
		{name: "missing", status: 200},
		{name: "no content without cookie", status: 204},
		{name: "no content with expired cookie", cookie: "QBT_SID_8080=private-cookie; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT", status: 204},
		{name: "accepted status rejected", cookie: "QBT_SID_8080=private-cookie; Path=/", status: 202},
		{name: "empty", cookie: "server_session_478=; Path=/", status: 200},
		{name: "deleted", cookie: "server_session_478=private-cookie; Path=/; Max-Age=0", status: 200},
		{name: "deletion overrides future expiry", cookie: "server_session_478=private-cookie; Path=/; Max-Age=0; Expires=Fri, 01 Jan 2100 00:00:00 GMT", status: 200},
		{name: "expired", cookie: "server_session_478=private-cookie; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT", status: 200},
		{name: "foreign domain", cookie: "server_session_478=private-cookie; Path=/; Domain=example.invalid", status: 200},
		{name: "unrelated path", cookie: "server_session_478=private-cookie; Path=/other", status: 200},
		{name: "default login path", cookie: "server_session_478=private-cookie", status: 200},
		{name: "secure on HTTP", cookie: "server_session_478=private-cookie; Path=/; Secure", status: 200},
		{name: "forbidden", cookie: "server_session_478=private-cookie; Path=/", status: 403},
		{name: "server failure", status: 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const wantCookie = "private-cookie"
			server := newLoginSessionTestServer(t, tc.prefix, tc.cookie, tc.status, tc.valid, wantCookie)
			defer server.Close()
			client := loginClient(t, server.URL+tc.prefix, time.Second)
			err := client.Login(t.Context())
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var authErr *types.AuthError
				if !errors.As(err, &authErr) {
					t.Fatalf("expected authentication error, got %v", err)
				}
				assertSafeLoginError(t, err, server.URL, "private-response", "private-password", wantCookie)
				if strings.Contains(err.Error(), "invalid username or password") {
					t.Fatal("server rejection must not diagnose invalid credentials")
				}
			}
			if _, err := client.GetDownloads(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFailedReloginClearsSession(t *testing.T) {
	for _, failure := range []string{"missing", "forbidden", "canceled"} {
		t.Run(failure, func(t *testing.T) {
			logins := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == testLoginPath {
					logins++
					if r.Header.Get("Cookie") != "" {
						t.Error("relogin sent the old session")
					}
					if logins == 1 {
						http.SetCookie(w, &http.Cookie{Name: "custom_session", Value: "old-session", Path: "/"})
					} else if failure == "forbidden" {
						w.WriteHeader(http.StatusForbidden)
					}
					return
				}
				if r.Header.Get("Cookie") != "" {
					t.Error("failed relogin retained the old session")
				}
				_, _ = io.WriteString(w, "[]")
			}))
			defer server.Close()
			client := loginClient(t, server.URL, time.Second)
			if err := client.Login(t.Context()); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if failure == "canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if err := client.Login(ctx); err == nil {
				t.Fatal("expected failed relogin")
			}
			if _, err := client.GetDownloads(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoginTransportFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer server.Close()
	t.Run("client timeout", func(t *testing.T) {
		err := loginClient(t, server.URL, 20*time.Millisecond).Login(t.Context())
		var connectionErr *types.ConnectionError
		if !errors.As(err, &connectionErr) || connectionErr.Kind != types.ConnectionTimeout {
			t.Fatalf("expected typed timeout, got %v", err)
		}
		assertSafeLoginError(t, err, server.URL, "private-password")
	})
	for _, deadline := range []bool{false, true} {
		name := "parent cancellation"
		if deadline {
			name = "parent deadline"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			want := context.Canceled
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
				want = context.DeadlineExceeded
			} else {
				cancel()
			}
			defer cancel()
			err := loginClient(t, server.URL, time.Second).Login(ctx)
			if !errors.Is(err, want) {
				t.Fatalf("expected parent error %v, got %v", want, err)
			}
		})
	}
	t.Run("network refusal", func(t *testing.T) {
		var lc net.ListenConfig
		listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := "http://" + listener.Addr().String()
		if closeErr := listener.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		err = loginClient(t, address, time.Second).Login(t.Context())
		var connectionErr *types.ConnectionError
		if !errors.As(err, &connectionErr) || connectionErr.Kind != types.ConnectionNetwork {
			t.Fatalf("expected typed network failure, got %v", err)
		}
		if errors.Unwrap(connectionErr) == nil {
			t.Fatal("transport cause was lost")
		}
		assertSafeLoginError(t, err, address)
	})
}

func TestAdapterSelectionFailure(t *testing.T) {
	client, err := qbittorrent.New(&config.QBittorrentConfig{ApiVersion: "private-adapter"}, slog.Default())
	var adapterErr *types.AdapterError
	if client != nil || !errors.As(err, &adapterErr) {
		t.Fatalf("expected adapter selection failure, got %v, %v", client, err)
	}
	assertSafeLoginError(t, err, "private-adapter")
}

func TestLoginCanceledDuringRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-entered:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := loginClient(t, server.URL, time.Second).Login(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation during login, got %v", err)
	}
}

func TestLoginMalformedAddressIsSafe(t *testing.T) {
	address := "http://private-user:private-password@127.0.0.1:invalid-port"
	_, err := v3.New(&config.QBittorrentConfig{
		Address: address, Username: "private-user", Password: "private-password", Timeout: time.Second, MaxRetries: 1,
	}, slog.Default())
	var adapterErr *types.AdapterError
	if !errors.As(err, &adapterErr) {
		t.Fatalf("expected *types.AdapterError, got %v", err)
	}
	assertSafeLoginError(t, err, address, "private-user", "private-password", "invalid-port")
}

func TestLoginSessionRespectsSubsequentRequestPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/qbit/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "scoped_session", Value: "private-cookie", Path: "/qbit/api/v2"})
		case "/qbit/api/v2/torrents/info":
			cookie, err := r.Cookie("scoped_session")
			if err != nil || cookie.Value != "private-cookie" {
				t.Error("API request did not receive the scoped session")
			}
			http.Redirect(w, r, "/outside", http.StatusFound)
		case "/outside":
			if r.Header.Get("Cookie") != "" {
				t.Error("session escaped its path scope on a subsequent request")
			}
			_, _ = io.WriteString(w, "[]")
		default:
			t.Errorf("unexpected request path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := loginClient(t, server.URL+"/qbit", time.Second)
	if err := client.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetDownloads(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestLoginDoesNotAcceptIntermediateResponseCookie(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "intermediate_session", Value: "private-cookie", Path: "/"})
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("unconfirmed session was sent after redirect or failed login")
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer server.Close()
	client := loginClient(t, server.URL, time.Second)
	var authErr *types.AuthError
	if err := client.Login(t.Context()); !errors.As(err, &authErr) {
		t.Fatalf("expected final response without session to fail, got %v", err)
	}
	if _, err := client.GetDownloads(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestLoginHTTPSAgainstHTTPServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("HTTP handler must not receive a successful TLS login")
	}))
	defer server.Close()
	address := "https://" + strings.TrimPrefix(server.URL, "http://")
	err := loginClient(t, address, time.Second).Login(t.Context())
	var connectionErr *types.ConnectionError
	if !errors.As(err, &connectionErr) || connectionErr.Kind != types.ConnectionTLS || !errors.Is(err, http.ErrSchemeMismatch) {
		t.Fatalf("expected typed TLS scheme mismatch, got %v", err)
	}
	assertSafeLoginError(t, err, address)
}

func TestLoginSessionRespectsRedirectHostAndScheme(t *testing.T) {
	for _, secure := range []bool{false, true} {
		name := "different host"
		if secure {
			name = "secure cookie over HTTP"
		}
		t.Run(name, func(t *testing.T) {
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Cookie") != "" {
					t.Error("session escaped its domain or secure scope")
				}
				_, _ = io.WriteString(w, "[]")
			}))
			defer destination.Close()
			target := destination.URL
			if !secure {
				target = strings.Replace(target, "127.0.0.1", "localhost", 1)
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == testLoginPath {
					http.SetCookie(w, &http.Cookie{Name: "scoped_session", Value: "private-cookie", Path: "/", Domain: "127.0.0.1", Secure: secure})
					return
				}
				cookie, err := r.Cookie("scoped_session")
				if err != nil || cookie.Value != "private-cookie" {
					t.Error("API request did not send the scoped session")
				}
				http.Redirect(w, r, target, http.StatusFound)
			})
			var source *httptest.Server
			if secure {
				source = httptest.NewTLSServer(handler)
			} else {
				source = httptest.NewServer(handler)
			}
			defer source.Close()
			client, err := v3.New(&config.QBittorrentConfig{
				Address: source.URL, Username: "private-user", Password: "private-password",
				Timeout: time.Second, MaxRetries: 1, SSLIgnore: secure,
			}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Login(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := client.GetDownloads(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoginDrainsBodyForKeepAlive(t *testing.T) {
	body := strings.Repeat("Ok.", 512)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testLoginPath {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "test-session", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, body)
			return
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer server.Close()

	client := loginClient(t, server.URL, time.Second)
	if err := client.Login(t.Context()); err != nil {
		t.Fatal(err)
	}

	var reused bool
	traceCtx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			reused = info.Reused
		},
	})
	if _, err := client.GetDownloads(traceCtx, ""); err != nil {
		t.Fatal(err)
	}
	if !reused {
		t.Fatal("expected subsequent request after Login to reuse keep-alive connection")
	}
}

func TestLoginDebugLoggingIsDiagnosticAndSafe(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		cookie    string
		wantErr   bool
		wantParts []string
	}{
		{
			name:      "rejected status logs status code without secrets",
			status:    http.StatusFound,
			cookie:    "QBT_SID_8080=private-cookie; Path=/",
			wantErr:   true,
			wantParts: []string{"status_code=302"},
		},
		{
			name:      "unusable cookie logs cookie counts without secrets",
			status:    http.StatusNoContent,
			cookie:    "QBT_SID_8080=private-cookie; Path=/other",
			wantErr:   true,
			wantParts: []string{"status_code=204", "response_cookies=1", "usable_cookies=0"},
		},
		{
			name:      "successful login logs status code and cookie count without secrets",
			status:    http.StatusNoContent,
			cookie:    "QBT_SID_8080=private-cookie; Path=/",
			wantParts: []string{"status_code=204", "response_cookies=1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.cookie != "" {
					w.Header().Set("Set-Cookie", tc.cookie)
				}
				w.WriteHeader(tc.status)
				if tc.status != http.StatusNoContent {
					_, _ = io.WriteString(w, "private-response-body")
				}
			}))
			defer server.Close()

			var logs bytes.Buffer
			debugLogger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			client, err := v3.New(&config.QBittorrentConfig{
				Address:    server.URL,
				Username:   "private-user",
				Password:   "private-password",
				Timeout:    time.Second,
				MaxRetries: 1,
			}, debugLogger)
			if err != nil {
				t.Fatal(err)
			}

			err = client.Login(t.Context())
			if tc.wantErr && err == nil {
				t.Fatal("expected login error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected login error: %v", err)
			}

			output := logs.String()
			for _, part := range tc.wantParts {
				if !strings.Contains(output, part) {
					t.Errorf("expected debug log to contain %q, got %q", part, output)
				}
			}
			for _, secret := range []string{server.URL, "private-user", "private-password", "private-cookie", "private-response-body"} {
				if strings.Contains(output, secret) {
					t.Errorf("debug log disclosed secret %q: %q", secret, output)
				}
			}
		})
	}
}
