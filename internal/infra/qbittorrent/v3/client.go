package v3

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

var _ qbtypes.Client = (*client)(nil)

const (
	defaultClientTimeout = 10 * time.Second
	maxErrorBodyBytes    = 4096
	maxBodyPreview       = 200
)

type sessionJar struct {
	mu  sync.RWMutex
	jar http.CookieJar
	gen uint64
}

func (s *sessionJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	s.mu.RLock()
	j := s.jar
	s.mu.RUnlock()
	if j != nil {
		j.SetCookies(u, cookies)
	}
}

func (s *sessionJar) Cookies(u *url.URL) []*http.Cookie {
	s.mu.RLock()
	j := s.jar
	s.mu.RUnlock()
	if j == nil {
		return nil
	}
	return j.Cookies(u)
}

func (s *sessionJar) Clear() {
	s.mu.Lock()
	s.jar = nil
	s.mu.Unlock()
}

func (s *sessionJar) Replace(jar http.CookieJar) uint64 {
	s.mu.Lock()
	s.jar = jar
	s.gen++
	gen := s.gen
	s.mu.Unlock()
	return gen
}

func (s *sessionJar) Generation() uint64 {
	s.mu.RLock()
	gen := s.gen
	s.mu.RUnlock()
	return gen
}

type client struct {
	config     *config.QBittorrentConfig
	origin     string
	referer    string
	httpClient *http.Client
	session    *sessionJar
	loginMu    sync.Mutex
	logger     *slog.Logger
}

// создаёт клиент для API v3
func New(cfg *config.QBittorrentConfig, logger *slog.Logger) (qbtypes.Client, error) {
	if cfg == nil {
		return nil, &qbtypes.AdapterError{Message: "connection settings are required"}
	}
	settings := *cfg
	// Нормализация: убираем завершающие слэши на локальной копии, не мутируя входной *cfg.
	settings.Address = strings.TrimRight(settings.Address, "/")
	if strings.TrimSpace(settings.Address) == "" {
		return nil, &qbtypes.AdapterError{Message: "connection address is required"}
	}
	parsed, err := url.Parse(settings.Address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return nil, &qbtypes.AdapterError{Message: "invalid connection address"}
	}
	if settings.Username == "" || settings.Password == "" {
		return nil, &qbtypes.AdapterError{Message: "username and password are required"}
	}
	if logger == nil {
		logger = slog.Default()
	}

	origin := parsed.Scheme + "://" + parsed.Host
	referer := origin + parsed.EscapedPath()

	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	// #nosec G402
	transport.TLSClientConfig.InsecureSkipVerify = settings.SSLIgnore

	timeout := settings.Timeout
	if timeout <= 0 {
		timeout = defaultClientTimeout
	}

	session := &sessionJar{}
	httpClient := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		Jar:       session,
	}

	return &client{
		config:     &settings,
		origin:     origin,
		referer:    referer,
		logger:     logger.With("api_version", "v3"),
		httpClient: httpClient,
		session:    session,
	}, nil
}

func (c *client) doAuthorizedRequest(ctx context.Context, method, path, formBody string, params url.Values) (*http.Response, error) {
	for attempt := range 2 {
		gen := c.session.Generation()
		var body io.Reader
		if formBody != "" {
			body = strings.NewReader(formBody)
		}
		resp, err := c.doRequest(ctx, method, path, body, params)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusForbidden {
			return resp, nil
		}
		_ = drainAndCloseBody(resp.Body)
		if attempt == 1 {
			return nil, &qbtypes.AuthError{Message: errSessionExpired}
		}
		if loginErr := c.reloginIfStale(ctx, gen); loginErr != nil {
			return nil, loginErr
		}
	}
	return nil, &qbtypes.AuthError{Message: errSessionExpired}
}

func drainAndCloseBody(body io.ReadCloser) error {
	if body == nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxErrorBodyBytes))
	return body.Close()
}

func newAPIStatusError(op string, resp *http.Response) *qbtypes.APIStatusError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	return &qbtypes.APIStatusError{
		Operation:  op,
		StatusCode: resp.StatusCode,
		Body:       string(body),
	}
}

// обертка для добавления common параметров к переданному http запросу:
//   - кукисы аутентификации
//   - base url path
func (c *client) doRequest(ctx context.Context, method, path string, body io.Reader, params url.Values) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fullURL := c.config.Address + path
	if params != nil {
		fullURL += "?" + params.Encode()
	}

	// Transport may finish a handshake on another goroutine, including after
	// cancellation. Keep the observation request-local and synchronized.
	var tlsHandshakeFailed atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err != nil {
				tlsHandshakeFailed.Store(true)
			}
		},
	})
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork, Cause: err}
	}

	// === КРИТИЧЕСКИ ВАЖНО ДЛЯ qBittorrent v5.0+ ===
	// Origin обязателен для ВСЕХ запросов (включая /auth/login)
	req.Header.Set("Origin", c.origin)

	// Referer обязателен для всех запросов кроме /auth/login
	if path != "/api/v2/auth/login" {
		req.Header.Set("Referer", c.referer)
	}
	// ===========================================

	// Устанавливаем Content-Type для форм
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	httpClient := c.httpClient
	if path == "/api/v2/auth/login" {
		// A redirect must not replay credentials or create a second login request.
		httpClient = &http.Client{
			Transport: c.httpClient.Transport,
			Timeout:   c.httpClient.Timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		kind := qbtypes.ConnectionNetwork
		var timeoutErr net.Error
		switch {
		case errors.As(err, &timeoutErr) && timeoutErr.Timeout():
			kind = qbtypes.ConnectionTimeout
		case tlsHandshakeFailed.Load(), errors.Is(err, http.ErrSchemeMismatch):
			kind = qbtypes.ConnectionTLS
		}
		return nil, &qbtypes.ConnectionError{Kind: kind, Cause: err}
	}

	return resp, nil
}
