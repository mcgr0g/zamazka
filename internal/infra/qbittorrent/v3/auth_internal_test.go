package v3

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

const (
	testNonLoopbackHost   = "qbit.example.invalid"
	testInternalLoginPath = "/api/v2/auth/login"
	testPrivatePassword   = "private-password"
	testPrivateCookie     = "private-cookie"
)

func newRoutedClient(t *testing.T, address string, sslIgnore bool, routes map[string]string) qbtypes.Client {
	t.Helper()
	created, err := New(&config.QBittorrentConfig{
		Address:    address,
		Username:   "private-user",
		Password:   testPrivatePassword,
		Timeout:    time.Second,
		MaxRetries: 1,
		SSLIgnore:  sslIgnore,
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	cli, ok := created.(*client)
	if !ok {
		t.Fatalf("expected *client, got %T", created)
	}
	transport, ok := cli.httpClient.Transport.(*http.Transport)
	if !ok || transport == nil {
		t.Fatalf("expected *http.Transport, got %T", cli.httpClient.Transport)
	}
	dialer := &net.Dialer{}
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if mapped, found := routes[addr]; found {
			return dialer.DialContext(ctx, network, mapped)
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return created
}

func TestLoginSession_RejectsSecureCookieOnNonLoopbackHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testInternalLoginPath {
			w.Header().Set("Set-Cookie", "server_session_478="+testPrivateCookie+"; Path=/; Secure")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "Ok.")
			return
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("secure cookie was sent over non-loopback HTTP")
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer server.Close()

	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	hostAddr := testNonLoopbackHost + ":" + port
	cli := newRoutedClient(t, "http://"+hostAddr, false, map[string]string{
		hostAddr: server.Listener.Addr().String(),
	})

	err = cli.Login(t.Context())
	var authErr *qbtypes.AuthError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected authentication error, got %v", err)
	}
	for _, secret := range []string{testNonLoopbackHost, testPrivatePassword, testPrivateCookie} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error disclosed private data %q", secret)
		}
	}
	if _, err := cli.GetDownloads(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestLoginSession_SecureCookieDoesNotLeakOnNonLoopbackHTTPRedirect(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("session escaped its secure scope")
		}
		_, _ = io.WriteString(w, "[]")
	}))
	defer destination.Close()

	_, dstPort, err := net.SplitHostPort(destination.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dstHostAddr := testNonLoopbackHost + ":" + dstPort

	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testInternalLoginPath {
			http.SetCookie(w, &http.Cookie{
				Name:   "scoped_session",
				Value:  testPrivateCookie,
				Path:   "/",
				Domain: testNonLoopbackHost,
				Secure: true,
			})
			return
		}
		cookie, cookieErr := r.Cookie("scoped_session")
		if cookieErr != nil || cookie.Value != testPrivateCookie {
			t.Error("API request did not send the scoped session")
		}
		http.Redirect(w, r, "http://"+dstHostAddr, http.StatusFound)
	}))
	defer source.Close()

	_, srcPort, err := net.SplitHostPort(source.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srcHostAddr := testNonLoopbackHost + ":" + srcPort

	cli := newRoutedClient(t, "https://"+srcHostAddr, true, map[string]string{
		srcHostAddr: source.Listener.Addr().String(),
		dstHostAddr: destination.Listener.Addr().String(),
	})

	if err := cli.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.GetDownloads(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}
