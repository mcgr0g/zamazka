package v3

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

var _ qbtypes.Client = (*client)(nil)

type client struct {
	config     *config.QBittorrentConfig
	httpClient *http.Client
	logger     *slog.Logger
	cookies    []*http.Cookie
}

// создаёт клиент для API v3
func New(cfg *config.QBittorrentConfig, logger *slog.Logger) (qbtypes.Client, error) {
	if cfg.Address == "" {
		return nil, fmt.Errorf("qbit.address is required")
	}
	if cfg.Username == "" || cfg.Password == "" {
		return nil, fmt.Errorf("qbit.username and qbit.password are required")
	}

	// Нормализация: убираем завершающий слэш
	cfg.Address = strings.TrimSuffix(cfg.Address, "/")

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			// #nosec G402
			InsecureSkipVerify: cfg.SSLIgnore,
		},
	}

	httpClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: transport,
	}

	return &client{
		config:     cfg,
		logger:     logger.With("api_version", "v3"),
		httpClient: httpClient,
	}, nil
}

// обертка для добавления common параметров к переданному http запросу:
//   - кукисы аутентификации
//   - base url path
func (c *client) doRequest(ctx context.Context, method, path string, body io.Reader, params url.Values) (*http.Response, error) {
	fullURL := c.config.Address + path
	if params != nil {
		fullURL += "?" + params.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, &qbtypes.ConnectionError{Message: err.Error()}
	}

	// === КРИТИЧЕСКИ ВАЖНО ДЛЯ qBittorrent v5.0+ ===
	// Origin обязателен для ВСЕХ запросов (включая /auth/login)
	req.Header.Set("Origin", c.config.Address)

	// Referer обязателен для всех запросов кроме /auth/login
	if path != "/api/v2/auth/login" {
		req.Header.Set("Referer", c.config.Address)
	}
	// ===========================================

	// Добавляем куки аутентификации
	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
	}

	// Устанавливаем Content-Type для форм
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &qbtypes.ConnectionError{Message: err.Error()}
	}

	return resp, nil
}
