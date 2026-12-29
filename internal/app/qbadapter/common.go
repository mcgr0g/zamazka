package qbadapter

import (
	"context"
	"fmt"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

func parseQBTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	tags := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			tags = append(tags, trimmed)
		}
	}
	if len(tags) == 0 {
		return nil
	}
	return tags
}

func findDownloadByHash(items []qbtypes.Download, targetHash string) (qbtypes.Download, bool) {
	for i := range items {
		if items[i].Hash == targetHash {
			return items[i], true
		}
	}
	return qbtypes.Download{}, false
}

func resolveCategorySavePath(
	ctx context.Context,
	client qbtypes.Client,
	category string,
	unavailableErr, notSetErr error,
	sentinels *errorSentinels,
) (string, error) {
	if client == nil {
		return "", unavailableErr
	}

	targetCategory := strings.TrimSpace(category)
	if targetCategory == "" {
		return "", fmt.Errorf("%w: category name is empty", notSetErr)
	}

	categories, err := client.GetCategories(ctx)
	if err != nil {
		return "", mapQBError(err, sentinels)
	}

	cat, ok := categories[targetCategory]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", notSetErr, targetCategory)
	}

	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", notSetErr, targetCategory)
	}

	return savePath, nil
}
