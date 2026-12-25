package v3_test

import (
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/qbittorrent/types"
	v3 "zamazka/internal/infra/qbittorrent/v3"
)

const testLoginPath = "/api/v2/auth/login"

func TestLoginWithUntrustedCertificate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sslIgnore bool
	}{
		{name: "verify"},
		{name: "ignore", sslIgnore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logins atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != testLoginPath {
					http.NotFound(w, r)
					return
				}
				logins.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session", Path: "/", Secure: true})
				_, _ = io.WriteString(w, "Ok.")
			}))
			defer server.Close()

			client, err := v3.New(&config.QBittorrentConfig{
				Address:   server.URL,
				Username:  "test-user",
				Password:  "test-password",
				Timeout:   2 * time.Second,
				SSLIgnore: tc.sslIgnore,
			}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			err = client.Login(t.Context())
			if tc.sslIgnore {
				if err != nil || logins.Load() != 1 {
					t.Fatalf("expected a successful login over TLS, got %d login requests and error %v", logins.Load(), err)
				}
				return
			}
			var connectionErr *types.ConnectionError
			var certificateErr *tls.CertificateVerificationError
			if !errors.As(err, &connectionErr) || connectionErr.Kind != types.ConnectionTLS || !errors.As(err, &certificateErr) {
				t.Fatalf("expected typed certificate verification rejection, got %v", err)
			}
			if got := logins.Load(); got != 0 {
				t.Fatalf("server received %d login requests despite the TLS rejection", got)
			}
		})
	}
}

func TestLoginWithIncompatibleTLSVersion(t *testing.T) {
	var logins atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		logins.Add(1)
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session", Path: "/", Secure: true})
	}))
	// #nosec G402 -- deliberately incompatible protocol version for this fixture
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS10,
		MaxVersion: tls.VersionTLS10,
	}
	server.StartTLS()
	defer server.Close()

	client, err := v3.New(&config.QBittorrentConfig{
		Address: server.URL, Username: "test-user", Password: "test-password",
		Timeout: time.Second, SSLIgnore: true,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	err = client.Login(t.Context())
	var connectionErr *types.ConnectionError
	if !errors.As(err, &connectionErr) || connectionErr.Kind != types.ConnectionTLS {
		t.Fatalf("expected TLS handshake failure for incompatible protocol versions, got %v", err)
	}
	if errors.Unwrap(connectionErr) == nil {
		t.Fatal("TLS handshake cause was lost")
	}
	if got := logins.Load(); got != 0 {
		t.Fatalf("server received %d login requests despite incompatible TLS versions", got)
	}
	assertSafeLoginError(t, err, server.URL, "test-user", "test-password", "test-session")
}

func TestGetDownloadsDecodesTagsAndRunsAtLeastOnce(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/torrents/info" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("category"); got != "ani-raw" {
			t.Errorf("category query = %q, want %q", got, "ani-raw")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"hash":"h1","name":"Frieren","category":"ani-raw","save_path":"/dl/frieren","size":1024,"num_files":12,"state":"uploading","progress":1,"tags":"subs, zamazano"}]`)
	}))
	defer server.Close()

	client, err := v3.New(&config.QBittorrentConfig{
		Address:    server.URL,
		Username:   "test-user",
		Password:   "test-password",
		Timeout:    2 * time.Second,
		MaxRetries: 0,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	downloads, err := client.GetDownloads(t.Context(), "ani-raw")
	if err != nil {
		t.Fatalf("GetDownloads: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 request when MaxRetries=0, got %d", calls.Load())
	}
	if len(downloads) != 1 {
		t.Fatalf("expected 1 download, got %d", len(downloads))
	}
	if downloads[0].Tags != "subs, zamazano" {
		t.Fatalf("Tags = %q, want %q", downloads[0].Tags, "subs, zamazano")
	}
	if downloads[0].Hash != "h1" || downloads[0].NumFiles != 12 {
		t.Fatalf("unexpected download payload: %+v", downloads[0])
	}
}

func TestGetDownloadsShortErrorBodyDoesNotPanic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "err")
	}))
	defer server.Close()

	client, err := v3.New(&config.QBittorrentConfig{
		Address:    server.URL,
		Username:   "test-user",
		Password:   "test-password",
		Timeout:    2 * time.Second,
		MaxRetries: 1,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	_, err = client.GetDownloads(t.Context(), "series-pending")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected API error 500, got %v", err)
	}
}

func TestDeleteSendsFormBody(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotContentType, gotHashes, gotDeleteFiles string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotContentType = r.Header.Get("Content-Type")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotHashes = r.PostForm.Get("hashes")
		gotDeleteFiles = r.PostForm.Get("deleteFiles")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := v3.New(&config.QBittorrentConfig{
		Address:  server.URL,
		Username: "test-user",
		Password: "test-password",
		Timeout:  2 * time.Second,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Delete(t.Context(), "abc123", true); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v2/torrents/delete" {
		t.Fatalf("request = %s %s, want POST /api/v2/torrents/delete", gotMethod, gotPath)
	}
	if gotQuery != "" {
		t.Fatalf("expected empty query string, got %q", gotQuery)
	}
	if !strings.HasPrefix(gotContentType, "application/x-www-form-urlencoded") {
		t.Fatalf("Content-Type = %q, want application/x-www-form-urlencoded", gotContentType)
	}
	if gotHashes != "abc123" || gotDeleteFiles != "true" {
		t.Fatalf("form values: hashes=%q deleteFiles=%q, want hashes=abc123 deleteFiles=true", gotHashes, gotDeleteFiles)
	}
}

func TestDeleteForbiddenReturnsAuthError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client, err := v3.New(&config.QBittorrentConfig{
		Address:  server.URL,
		Username: "test-user",
		Password: "test-password",
		Timeout:  2 * time.Second,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	err = client.Delete(t.Context(), "abc123", true)
	var authErr *types.AuthError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected *types.AuthError, got %v", err)
	}
}

func TestNewOriginRefererWithPathPrefixAndNoMutation(t *testing.T) {
	type captured struct {
		path    string
		origin  string
		referer string
	}
	requests := make([]captured, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, captured{
			path:    r.URL.Path,
			origin:  r.Header.Get("Origin"),
			referer: r.Header.Get("Referer"),
		})
		if r.URL.Path == "/qbit"+testLoginPath {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer server.Close()

	rawAddress := server.URL + "/qbit///"
	cfg := &config.QBittorrentConfig{
		Address:  rawAddress,
		Username: "test-user",
		Password: "test-password",
		Timeout:  2 * time.Second,
	}
	client, err := v3.New(cfg, nil)
	if err != nil {
		t.Fatalf("New with nil logger and path prefix failed: %v", err)
	}
	if cfg.Address != rawAddress {
		t.Fatalf("New mutated caller cfg.Address: got %q, want %q", cfg.Address, rawAddress)
	}
	if err := client.Login(t.Context()); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if _, err := client.GetDownloads(t.Context(), "sonarr"); err != nil {
		t.Fatalf("GetDownloads: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(requests))
	}
	if requests[0].origin != server.URL || requests[0].referer != "" {
		t.Fatalf("login headers = (Origin=%q, Referer=%q), want (%q, \"\")", requests[0].origin, requests[0].referer, server.URL)
	}
	wantReferer := server.URL + "/qbit"
	if requests[1].origin != server.URL || requests[1].referer != wantReferer {
		t.Fatalf("api headers = (Origin=%q, Referer=%q), want (%q, %q)", requests[1].origin, requests[1].referer, server.URL, wantReferer)
	}
}

func TestNewStripsUserinfoFromOriginAndReferer(t *testing.T) {
	var gotOrigin, gotReferer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer server.Close()

	addressWithUser := strings.Replace(server.URL, "http://", "http://user:secret@", 1) + "/sub/"
	client, err := v3.New(&config.QBittorrentConfig{
		Address:  addressWithUser,
		Username: "test-user",
		Password: "test-password",
		Timeout:  2 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.GetDownloads(t.Context(), "sonarr"); err != nil {
		t.Fatalf("GetDownloads: %v", err)
	}
	if gotOrigin != server.URL || gotReferer != server.URL+"/sub" {
		t.Fatalf("headers = (Origin=%q, Referer=%q), want (%q, %q)", gotOrigin, gotReferer, server.URL, server.URL+"/sub")
	}
}

func TestNewRejectsInvalidAddresses(t *testing.T) {
	for _, addr := range []string{"", "   ", "localhost:8080", "ftp://localhost:8080", "http://:8080", "://bad"} {
		_, err := v3.New(&config.QBittorrentConfig{
			Address:  addr,
			Username: "test-user",
			Password: "test-password",
		}, slog.Default())
		var adapterErr *types.AdapterError
		if !errors.As(err, &adapterErr) {
			t.Fatalf("address %q: expected *types.AdapterError, got %v", addr, err)
		}
	}
}
