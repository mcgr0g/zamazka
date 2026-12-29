package v3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	return c.fetchDownloads(ctx, params)
}

func (c *client) GetDownloadsByHashes(ctx context.Context, hashes []string) ([]qbtypes.Download, error) {
	cleaned := cleanUniqueValues(hashes)
	if len(cleaned) == 0 {
		return []qbtypes.Download{}, nil
	}
	c.logger.Debug("fetching downloads by hashes", "count", len(cleaned))
	params := url.Values{
		"hashes": []string{strings.Join(cleaned, "|")},
	}
	return c.fetchDownloads(ctx, params)
}

func (c *client) fetchDownloads(ctx context.Context, params url.Values) ([]qbtypes.Download, error) {
	attempts := max(1, c.config.MaxRetries)
	for attempt := range attempts {
		downloads, err := c.fetchDownloadsAttempt(ctx, params)
		if err == nil {
			return downloads, nil
		}

		var authErr *qbtypes.AuthError
		if errors.As(err, &authErr) {
			return nil, err
		}

		if attempt == attempts-1 {
			return nil, err
		}

		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		timer := time.NewTimer(c.config.RetryDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}

	return nil, fmt.Errorf("failed to get downloads after %d attempts", attempts)
}

func (c *client) fetchDownloadsAttempt(ctx context.Context, params url.Values) ([]qbtypes.Download, error) {
	resp, err := c.doAuthorizedRequest(ctx, http.MethodGet, "/api/v2/torrents/info", "", params)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = drainAndCloseBody(resp.Body)
		if err != nil {
			c.logger.Error("failed close response body to get downloads attempt", "err", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		apiErr := newAPIStatusError("get downloads", resp)
		c.logger.Debug(
			"qBittorrent API error response",
			"status_code", apiErr.StatusCode,
			"body_preview", apiErr.Body[:min(len(apiErr.Body), maxBodyPreview)],
			"url", "/api/v2/torrents/info",
		)
		return nil, apiErr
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
	resp, err := c.doAuthorizedRequest(ctx, http.MethodGet, "/api/v2/torrents/properties", "", params)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = drainAndCloseBody(resp.Body)
		if err != nil {
			c.logger.Error("failed to fetch download properties", "error", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, newAPIStatusError("get properties", resp)
	}

	var props qbtypes.Properties
	if err := json.NewDecoder(resp.Body).Decode(&props); err != nil {
		return nil, fmt.Errorf("failed to parse properties: %w", err)
	}

	return &props, nil
}

func cleanUniqueValues(values []string) []string {
	cleaned := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		cleaned = append(cleaned, trimmed)
	}
	return cleaned
}

func (c *client) Delete(ctx context.Context, hash string, deleteFiles bool) error {
	c.logger.Debug("deleting download task", "hash", hash)
	form := url.Values{
		"hashes":      []string{hash},
		"deleteFiles": []string{fmt.Sprintf("%t", deleteFiles)},
	}

	return c.doFormPost(ctx, "/api/v2/torrents/delete", form, "delete download")
}

// SetCategory отправляет POST-запрос для изменения категории (перевода в enriched-статус).
// Официальный эндпоинт API: /api/v2/torrents/setCategory
func (c *client) SetCategory(ctx context.Context, hash, category string) error {
	c.logger.Debug("sending set category command to qBit", "hash", hash, "category", category)

	form := url.Values{
		"hashes":   []string{hash},
		"category": []string{category},
	}

	return c.doFormPost(ctx, "/api/v2/torrents/setCategory", form, "set category")
}
