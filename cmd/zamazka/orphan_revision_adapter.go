package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type qbOrphanRevisionAdapter struct {
	client qbtypes.Client
}

func newQBOrphanRevisionAdapter(client qbtypes.Client) *qbOrphanRevisionAdapter {
	if client == nil {
		return nil
	}
	return &qbOrphanRevisionAdapter{client: client}
}

func (a *qbOrphanRevisionAdapter) ListAllTorrentHashes(ctx context.Context) (map[string]struct{}, error) {
	if a == nil || a.client == nil {
		return nil, fmt.Errorf("%w: qbittorrent client is not configured", domain.ErrOrphanScanQBUnavailable)
	}

	downloads, err := a.client.GetDownloads(ctx, "")
	if err != nil {
		return nil, mapQBOrphanScanError(err)
	}

	hashes := make(map[string]struct{}, len(downloads))
	for i := range downloads {
		hash := strings.ToLower(strings.TrimSpace(downloads[i].Hash))
		if hash == "" {
			continue
		}
		hashes[hash] = struct{}{}
	}
	return hashes, nil
}

func mapQBOrphanScanError(err error) error {
	safeErr := safeQBHistoryError{err: err}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrOrphanScanQBAuthFailed, safeErr)
	}
	return fmt.Errorf("%w: %w", domain.ErrOrphanScanQBUnavailable, safeErr)
}
