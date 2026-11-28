package v3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func (c *client) Login(ctx context.Context) error {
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
		return &qbtypes.AuthError{Message: "invalid username or password"}
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("authentication failed with status %d: %s", resp.StatusCode, string(body))
	}

	// Сохраняем куки из ответа
	c.cookies = resp.Cookies()
	return nil
}
