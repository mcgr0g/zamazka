package v3_test

import (
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/qbittorrent/v3"
)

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
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/auth/login" {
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
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
