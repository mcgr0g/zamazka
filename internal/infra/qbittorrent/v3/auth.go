package v3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

const maxLoginDrainBytes = 4096

func (c *client) Login(ctx context.Context) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	return c.loginLocked(ctx)
}

func (c *client) reloginIfStale(ctx context.Context, failedGen uint64) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.session.Generation() != failedGen {
		return nil
	}
	return c.loginLocked(ctx)
}

func (c *client) loginLocked(ctx context.Context) error {
	// A new attempt must neither send nor retain the previous session.
	c.session.Clear()
	formData := url.Values{
		"username": []string{c.config.Username},
		"password": []string{c.config.Password},
	}

	// Используем doRequest для корректного добавления заголовка Origin
	resp, err := c.doRequest(ctx, "POST", "/api/v2/auth/login", strings.NewReader(formData.Encode()), nil)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxLoginDrainBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusForbidden {
		c.logger.Debug("qBittorrent login rejected", "status_code", resp.StatusCode)
		return &qbtypes.AuthError{Message: "login rejected by server (HTTP 403)"}
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		c.logger.Debug("qBittorrent login rejected", "status_code", resp.StatusCode)
		return &qbtypes.AuthError{Message: fmt.Sprintf("login rejected by server (HTTP %d)", resp.StatusCode)}
	}

	// Only the final successful response can establish a session. The jar
	// applies Domain, Path, Secure, expiry and Max-Age precedence consistently
	// both here and when the HTTP client sends subsequent requests.
	session, _ := cookiejar.New(nil)
	respCookies := resp.Cookies()
	session.SetCookies(resp.Request.URL, respCookies)
	downloadsURL, err := url.Parse(c.config.Address + "/api/v2/torrents/info")
	if err != nil {
		return &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork, Cause: err}
	}
	for _, cookie := range session.Cookies(downloadsURL) {
		if cookie.Value != "" {
			c.session.Replace(session)
			c.logger.Debug("qBittorrent login succeeded", "status_code", resp.StatusCode, "response_cookies", len(respCookies))
			return nil
		}
	}
	c.logger.Debug(
		"qBittorrent login missing usable session cookie",
		"status_code", resp.StatusCode,
		"response_cookies", len(respCookies),
		"usable_cookies", 0,
	)
	return &qbtypes.AuthError{Message: "server did not provide a valid session cookie"}
}
