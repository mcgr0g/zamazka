package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/downloads"
)

type qbDownloadsAdapter struct {
	client qbtypes.Client
}

func newQBDownloadsAdapter(client qbtypes.Client) downloads.TorrentClient {
	if client == nil {
		return nil
	}
	return &qbDownloadsAdapter{client: client}
}

func (a *qbDownloadsAdapter) ListByCategory(ctx context.Context, category string) ([]downloads.Torrent, error) {
	raw, err := a.client.GetDownloads(ctx, category)
	if err != nil {
		return nil, mapQBDownloadsError(err, false)
	}

	result := make([]downloads.Torrent, 0, len(raw))
	for i := range raw {
		d := &raw[i]
		result = append(result, downloads.Torrent{
			Hash:     d.Hash,
			Name:     d.Name,
			Category: d.Category,
			SavePath: d.SavePath,
			Size:     d.Size,
			NumFiles: d.NumFiles,
			AddedOn:  d.AddedOn,
			State:    d.State,
			Progress: d.Progress,
			Tags:     parseQBTags(d.Tags),
		})
	}
	return result, nil
}

func (a *qbDownloadsAdapter) Delete(ctx context.Context, hash string, deleteFiles bool) error {
	if err := a.client.Delete(ctx, hash, deleteFiles); err != nil {
		return mapQBDownloadsError(err, true)
	}
	return nil
}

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

func mapQBDownloadsError(err error, isDelete bool) error {
	if err == nil {
		return nil
	}

	safeErr := safeQBHistoryError{err: err}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", downloads.ErrQBittorrentAuth, safeErr)
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		if connErr.Kind == qbtypes.ConnectionTimeout && isDelete {
			return fmt.Errorf("%w: %w", downloads.ErrDeleteOutcomeUnknown, safeErr)
		}
		return fmt.Errorf("%w: %w", downloads.ErrQBittorrentUnavailable, safeErr)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		if isDelete {
			return fmt.Errorf("%w: %w", downloads.ErrDeleteOutcomeUnknown, safeErr)
		}
		return fmt.Errorf("%w: %w", downloads.ErrQBittorrentUnavailable, safeErr)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", downloads.ErrQBittorrentUnavailable, safeErr)
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() && isDelete {
			return fmt.Errorf("%w: %w", downloads.ErrDeleteOutcomeUnknown, safeErr)
		}
		return fmt.Errorf("%w: %w", downloads.ErrQBittorrentUnavailable, safeErr)
	}

	if isDelete {
		return fmt.Errorf("%w: %w", downloads.ErrDeleteFailed, safeErr)
	}
	return fmt.Errorf("%w: %w", downloads.ErrQBittorrentRejected, safeErr)
}
