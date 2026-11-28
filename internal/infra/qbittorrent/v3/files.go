package v3

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func (c *client) GetFiles(ctx context.Context, hash string) ([]qbtypes.File, error) {
	c.logger.Debug("fetching files from download task", "hash", hash)
	params := url.Values{"hash": []string{hash}}
	resp, err := c.doRequest(ctx, "GET", "/api/v2/torrents/files", nil, params)
	if err != nil {
		return nil, err
	}

	defer func() {
		err = resp.Body.Close()
		if err != nil {
			c.logger.Error("failed to get files from download task", "error", err)
		}
	}()

	if resp.StatusCode == http.StatusForbidden {
		return nil, &qbtypes.AuthError{Message: "session expired, re-authentication required"}
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(body))
	}

	var files []qbtypes.File
	if err := json.NewDecoder(resp.Body).Decode(&files); err != nil {
		return nil, fmt.Errorf("failed to parse files: %w", err)
	}

	return files, nil
}

// RenameFile отправляет POST-запрос к API qBittorrent для переименования конкретного файла внутри торрента.
// Официальный эндпоинт API: /api/v2/torrents/renameFile
func (c *client) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	c.logger.Debug("sending rename file command to qBit", "hash", hash, "old", oldPath, "new", newPath)

	// Формируем параметры формы согласно спецификации WebUI API qBittorrent
	form := url.Values{
		"hash":    []string{hash},
		"oldPath": []string{oldPath},
		"newPath": []string{newPath},
	}

	resp, err := c.doRequest(ctx, "POST", "/api/v2/torrents/renameFile", nil, form)
	if err != nil {
		return fmt.Errorf("qbittorrent: failed to execute rename file request: %w", err)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			c.logger.Error("failed to close response body in rename file command", "err", errClose)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("qbittorrent: rename file failed with status %d: %s", resp.StatusCode, string(body))
	}

	return nil
}
