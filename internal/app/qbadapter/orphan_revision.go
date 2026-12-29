package qbadapter

import (
	"context"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

var orphanScanErrorSentinels = errorSentinels{
	auth:        domain.ErrOrphanScanQBAuthFailed,
	unavailable: domain.ErrOrphanScanQBUnavailable,
	rejected:    domain.ErrOrphanScanQBUnavailable,
}

// OrphanRevisionAdapter адаптирует клиент qBittorrent для сервиса ревизии потеряшек.
type OrphanRevisionAdapter struct {
	client qbtypes.Client
}

// NewOrphanRevision создаёт адаптер чтения активных хешей для ревизии потеряшек.
func NewOrphanRevision(client qbtypes.Client) *OrphanRevisionAdapter {
	if client == nil {
		return nil
	}
	return &OrphanRevisionAdapter{client: client}
}

func (a *OrphanRevisionAdapter) ListAllTorrentHashes(ctx context.Context) (map[string]struct{}, error) {
	if a == nil || a.client == nil {
		return nil, fmt.Errorf("%w: qbittorrent client is not configured", domain.ErrOrphanScanQBUnavailable)
	}

	downloads, err := a.client.GetDownloads(ctx, "")
	if err != nil {
		return nil, mapQBError(err, &orphanScanErrorSentinels)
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
