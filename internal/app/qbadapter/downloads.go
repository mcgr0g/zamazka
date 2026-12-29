package qbadapter

import (
	"context"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/downloads"
)

type qbDownloadsAdapter struct {
	client qbtypes.Client
}

// NewDownloads создаёт адаптер qBittorrent для сервиса списков загрузок.
func NewDownloads(client qbtypes.Client) downloads.TorrentClient {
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

func mapQBDownloadsError(err error, isDelete bool) error {
	if isDelete {
		return mapQBError(err, &errorSentinels{
			auth:        downloads.ErrQBittorrentAuth,
			timeout:     downloads.ErrDeleteOutcomeUnknown,
			unavailable: downloads.ErrQBittorrentUnavailable,
			rejected:    downloads.ErrDeleteFailed,
		})
	}
	return mapQBError(err, &errorSentinels{
		auth:        downloads.ErrQBittorrentAuth,
		unavailable: downloads.ErrQBittorrentUnavailable,
		rejected:    downloads.ErrQBittorrentRejected,
	})
}
