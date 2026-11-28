package v3_test

import (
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
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "test-session"})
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
			if !errors.As(err, &connectionErr) || !strings.Contains(connectionErr.Error(), "failed to verify certificate") {
				t.Fatalf("expected certificate verification to reject the connection, got %v", err)
			}
			if got := logins.Load(); got != 0 {
				t.Fatalf("server received %d login requests despite the TLS rejection", got)
			}
		})
	}
}
