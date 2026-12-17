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
		return nil, &qbtypes.AuthError{Message: errSessionExpired}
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

	return c.doFormPost(ctx, "/api/v2/torrents/renameFile", form, "rename file")
}
