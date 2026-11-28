package v3

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func (c *client) Login(ctx context.Context) error {
	// A new attempt must neither send nor retain the previous session.
	c.httpClient.Jar = nil
	formData := url.Values{
		"username": []string{c.config.Username},
		"password": []string{c.config.Password},
	}

	// Используем doRequest для корректного добавления заголовка Origin
	resp, err := c.doRequest(ctx, "POST", "/api/v2/auth/login", strings.NewReader(formData.Encode()), nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusForbidden {
		return &qbtypes.AuthError{Message: "login rejected by server (HTTP 403)"}
	}

	if resp.StatusCode != http.StatusOK {
		return &qbtypes.AuthError{Message: fmt.Sprintf("login rejected by server (HTTP %d)", resp.StatusCode)}
	}

	// Only the final successful response can establish a session. The jar
	// applies Domain, Path, Secure, expiry and Max-Age precedence consistently
	// both here and when the HTTP client sends subsequent requests.
	session, _ := cookiejar.New(nil)
	session.SetCookies(resp.Request.URL, resp.Cookies())
	downloadsURL, err := url.Parse(c.config.Address + "/api/v2/torrents/info")
	if err != nil {
		return &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork, Cause: err}
	}
	for _, cookie := range session.Cookies(downloadsURL) {
		if cookie.Value != "" {
			c.httpClient.Jar = session
			return nil
		}
	}
	return &qbtypes.AuthError{Message: "server did not provide a valid session cookie"}
}
