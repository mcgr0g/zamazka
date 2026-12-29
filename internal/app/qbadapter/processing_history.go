package qbadapter

import (
	"context"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

var (
	historyReadErrorSentinels = errorSentinels{
		unavailable: domain.ErrHistoryTorrentUnavailable,
		rejected:    domain.ErrHistoryTorrentRejected,
	}
	historyDeleteErrorSentinels = errorSentinels{
		timeout:     domain.ErrHistoryTorrentOutcomeUnknown,
		unavailable: domain.ErrHistoryTorrentUnavailable,
		rejected:    domain.ErrHistoryTorrentRejected,
	}
)

// HistoryAdapter адаптирует клиент qBittorrent для сервиса истории обогащений.
type HistoryAdapter struct {
	client qbtypes.Client
}

// NewHistory создаёт адаптер qBittorrent для сервиса истории обогащений.
func NewHistory(client qbtypes.Client) *HistoryAdapter {
	if client == nil {
		return nil
	}
	return &HistoryAdapter{client: client}
}

func (a *HistoryAdapter) Inspect(ctx context.Context, hash string) (domain.HistoryTorrentView, error) {
	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
	}
	downloads, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return domain.HistoryTorrentView{}, mapQBError(err, &historyReadErrorSentinels)
	}
	for i := range downloads {
		d := &downloads[i]
		if d.Hash != targetHash {
			continue
		}
		return domain.HistoryTorrentView{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			Tags:        parseQBTags(d.Tags),
			Present:     true,
		}, nil
	}
	return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
}

func (a *HistoryAdapter) DeleteWithFiles(ctx context.Context, hash string) error {
	view, err := a.Inspect(ctx, hash)
	if err != nil {
		return err
	}
	if !view.Present {
		return domain.ErrHistoryTorrentAbsent
	}
	if err := a.client.Delete(ctx, hash, true); err != nil {
		return mapQBError(err, &historyDeleteErrorSentinels)
	}
	return nil
}

func (a *HistoryAdapter) RemoveTag(ctx context.Context, hash, tag string) error {
	view, err := a.Inspect(ctx, hash)
	if err != nil {
		return err
	}
	if !view.Present {
		return nil
	}
	matched := domain.MatchingRemuxTags(view.Tags, tag)
	if len(matched) == 0 {
		return nil
	}
	if err := a.client.RemoveTags(ctx, hash, matched); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTagRemoveFailed, mapQBError(err, &historyDeleteErrorSentinels))
	}
	return nil
}
