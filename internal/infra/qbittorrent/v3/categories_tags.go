package v3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

const errSessionExpired = "session expired, re-authentication required"

// GetCategories возвращает словарь категорий qBittorrent и их путей сохранения.
func (c *client) GetCategories(ctx context.Context) (map[string]qbtypes.Category, error) {
	c.logger.Debug("fetching categories from qBit")
	resp, err := c.doAuthorizedRequest(ctx, http.MethodGet, "/api/v2/torrents/categories", "", nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if errClose := drainAndCloseBody(resp.Body); errClose != nil {
			c.logger.Error("failed to close response body in get categories", "err", errClose)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, newAPIStatusError("get categories", resp)
	}

	var categories map[string]qbtypes.Category
	if err := json.NewDecoder(resp.Body).Decode(&categories); err != nil {
		return nil, fmt.Errorf("qbittorrent: failed to parse categories: %w", err)
	}
	if categories == nil {
		return map[string]qbtypes.Category{}, nil
	}

	return categories, nil
}

// CreateTags создаёт теги в qBittorrent.
func (c *client) CreateTags(ctx context.Context, tags []string) error {
	cleaned := cleanTags(tags)
	if len(cleaned) == 0 {
		return nil
	}
	c.logger.Debug("creating tags in qBit", "tags", cleaned)
	form := url.Values{
		"tags": []string{strings.Join(cleaned, ",")},
	}
	return c.doFormPost(ctx, "/api/v2/torrents/createTags", form, "create tags")
}

// AddTags присваивает теги загрузке в qBittorrent.
func (c *client) AddTags(ctx context.Context, hash string, tags []string) error {
	cleaned := cleanTags(tags)
	if len(cleaned) == 0 {
		return nil
	}
	c.logger.Debug("adding tags to torrent in qBit", "hash", hash, "tags", cleaned)
	form := url.Values{
		"hashes": []string{hash},
		"tags":   []string{strings.Join(cleaned, ",")},
	}
	return c.doFormPost(ctx, "/api/v2/torrents/addTags", form, "add tags")
}

// RemoveTags снимает теги с загрузки в qBittorrent.
func (c *client) RemoveTags(ctx context.Context, hash string, tags []string) error {
	cleaned := cleanTags(tags)
	if len(cleaned) == 0 {
		return nil
	}
	c.logger.Debug("removing tags from torrent in qBit", "hash", hash, "tags", cleaned)
	form := url.Values{
		"hashes": []string{hash},
		"tags":   []string{strings.Join(cleaned, ",")},
	}
	return c.doFormPost(ctx, "/api/v2/torrents/removeTags", form, "remove tags")
}

func (c *client) doFormPost(ctx context.Context, path string, form url.Values, op string) error {
	resp, err := c.doAuthorizedRequest(ctx, http.MethodPost, path, form.Encode(), nil)
	if err != nil {
		var authErr *qbtypes.AuthError
		if errors.As(err, &authErr) {
			return err
		}
		return fmt.Errorf("qbittorrent: failed to execute %s request: %w", op, err)
	}
	defer func() {
		if errClose := drainAndCloseBody(resp.Body); errClose != nil {
			c.logger.Error("failed to close response body", "operation", op, "err", errClose)
		}
	}()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return newAPIStatusError(op, resp)
	}

	return nil
}

func cleanTags(tags []string) []string {
	cleaned := make([]string, 0, len(tags))
	for _, tag := range tags {
		trimmed := strings.TrimSpace(tag)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return cleaned
}
