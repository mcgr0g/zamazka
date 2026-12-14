package v3

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func (c *client) GetDownloads(ctx context.Context, category string) ([]qbtypes.Download, error) {
	c.logger.Debug("fetching downloads", "category", category)
	params := url.Values{}
	if category != "" {
		params.Add("category", category)
	}

	attempts := max(1, c.config.MaxRetries)
	for attempt := range attempts {
		downloads, err := c.getDownloadsAttempt(ctx, params)
		if err == nil {
			return downloads, nil
		}

		// type assertion через указатель, рассыпется если коряво обновлять типы ошибок
		if _, ok := err.(*qbtypes.AuthError); ok {
			return nil, err
		}

		if attempt == attempts-1 {
			return nil, err
		}

		select {
		case <-time.After(c.config.RetryDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	return nil, fmt.Errorf("failed to get downloads after %d attempts", attempts)
}

func (c *client) getDownloadsAttempt(ctx context.Context, params url.Values) ([]qbtypes.Download, error) {
	resp, err := c.doRequest(ctx, "GET", "/api/v2/torrents/info", nil, params)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = resp.Body.Close()
		if err != nil {
			c.logger.Error("failed close response body to get downloads attempt", "err", err)
		}
	}()

	if resp.StatusCode == http.StatusForbidden {
		return nil, &qbtypes.AuthError{Message: "session expired, re-authentication required"}
	}

	if resp.StatusCode != http.StatusOK {
		const maxBodyPreview = 200
		body, _ := io.ReadAll(resp.Body)
		c.logger.Debug(
			"qBittorrent API error response",
			"status_code", resp.StatusCode,
			"body_preview", string(body[:min(len(body), maxBodyPreview)]),
			"url", "/api/v2/torrents/info",
		)
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	var downloads []qbtypes.Download
	if err := json.NewDecoder(resp.Body).Decode(&downloads); err != nil {
		return nil, fmt.Errorf("failed to parse downloads: %w", err)
	}

	return downloads, nil
}

func (c *client) GetProperties(ctx context.Context, hash string) (*qbtypes.Properties, error) {
	c.logger.Debug("fetching download properties", "hash", hash)
	params := url.Values{"hash": []string{hash}}
	resp, err := c.doRequest(ctx, "GET", "/api/v2/torrents/properties", nil, params)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = resp.Body.Close()
		if err != nil {
			c.logger.Error("failed to fetch download properties", "error", err)
		}
	}()

	if resp.StatusCode == http.StatusForbidden {
		return nil, &qbtypes.AuthError{Message: "session expired, re-authentication required"}
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	var props qbtypes.Properties
	if err := json.NewDecoder(resp.Body).Decode(&props); err != nil {
		return nil, fmt.Errorf("failed to parse properties: %w", err)
	}

	return &props, nil
}

func (c *client) Delete(ctx context.Context, hash string, deleteFiles bool) error {
	c.logger.Debug("deleting download task", "hash", hash)
	form := url.Values{
		"hashes":      []string{hash},
		"deleteFiles": []string{fmt.Sprintf("%t", deleteFiles)},
	}

	resp, err := c.doRequest(ctx, "POST", "/api/v2/torrents/delete", strings.NewReader(form.Encode()), nil)
	if err != nil {
		c.logger.Error("failed delete download", "hash", hash, "err", err)
		return err
	}
	defer func() {
		err = resp.Body.Close()
		if err != nil {
			c.logger.Error("failed close delete response", "hash", hash, "err", err)
		}
	}()

	if resp.StatusCode == http.StatusForbidden {
		return &qbtypes.AuthError{Message: "session expired, re-authentication required"}
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// SetCategory отправляет POST-запрос для изменения категории (перевода в enriched-статус).
// Официальный эндпоинт API: /api/v2/torrents/setCategory
func (c *client) SetCategory(ctx context.Context, hash, category string) error {
	c.logger.Debug("sending set category command to qBit", "hash", hash, "category", category)

	form := url.Values{
		"hashes":   []string{hash},
		"category": []string{category},
	}

	resp, err := c.doRequest(ctx, "POST", "/api/v2/torrents/setCategory", nil, form)
	if err != nil {
		return fmt.Errorf("qbittorrent: failed to execute set category request: %w", err)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			c.logger.Error("failed to close response body in set category command", "err", errClose)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("qbittorrent: set category failed with status %d: %s", resp.StatusCode, string(body))
	}

	return nil
}
