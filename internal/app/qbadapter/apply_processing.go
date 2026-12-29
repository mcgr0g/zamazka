package qbadapter

import (
	"context"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/applyprocessing"
)

var (
	_ applyprocessing.TorrentClient = (*qbApplyAdapter)(nil)

	applyReadErrorSentinels = errorSentinels{
		unavailable: domain.ErrApplyQBittorrentUnavailable,
		notFound:    domain.ErrApplyDownloadNotFound,
		rejected:    domain.ErrApplyQBittorrentRejected,
	}
	applyMutationErrorSentinels = errorSentinels{
		timeout:     domain.ErrApplyQBittorrentTimeout,
		unavailable: domain.ErrApplyQBittorrentUnavailable,
		notFound:    domain.ErrApplyDownloadNotFound,
		rejected:    domain.ErrApplyQBittorrentRejected,
	}
)

type qbApplyAdapter struct {
	client qbtypes.Client
}

// NewApply создаёт адаптер qBittorrent для сервиса применения подтверждённых планов.
func NewApply(client qbtypes.Client) applyprocessing.TorrentClient {
	return &qbApplyAdapter{client: client}
}

func (a *qbApplyAdapter) GetDownload(ctx context.Context, hash string) (applyprocessing.TorrentDownload, error) {
	if a.client == nil {
		return applyprocessing.TorrentDownload{}, domain.ErrApplyQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return applyprocessing.TorrentDownload{}, domain.ErrApplyDownloadNotFound
	}

	items, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return applyprocessing.TorrentDownload{}, mapQBError(err, &applyReadErrorSentinels)
	}

	for i := range items {
		d := &items[i]
		if d.Hash != targetHash {
			continue
		}
		return applyprocessing.TorrentDownload{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			State:       d.State,
			AutoTMM:     d.AutoTMM,
		}, nil
	}

	return applyprocessing.TorrentDownload{}, domain.ErrApplyDownloadNotFound
}

func (a *qbApplyAdapter) GetFiles(ctx context.Context, hash string) ([]applyprocessing.TorrentFile, error) {
	if a.client == nil {
		return nil, domain.ErrApplyQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return nil, domain.ErrApplyDownloadNotFound
	}

	raw, err := a.client.GetFiles(ctx, targetHash)
	if err != nil {
		return nil, mapQBError(err, &applyReadErrorSentinels)
	}

	files := make([]applyprocessing.TorrentFile, 0, len(raw))
	for i := range raw {
		files = append(files, applyprocessing.TorrentFile{
			Name: raw[i].Name,
			Size: raw[i].Size,
		})
	}
	return files, nil
}

func (a *qbApplyAdapter) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	return resolveCategorySavePath(
		ctx,
		a.client,
		category,
		domain.ErrApplyQBittorrentUnavailable,
		domain.ErrApplyTargetCategoryNotSet,
		&applyReadErrorSentinels,
	)
}

func (a *qbApplyAdapter) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if a.client == nil {
		return domain.ErrApplyQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.ErrApplyDownloadNotFound
	}

	if err := a.client.RenameFile(ctx, targetHash, oldPath, newPath); err != nil {
		return mapQBError(err, &applyMutationErrorSentinels)
	}
	return nil
}

func (a *qbApplyAdapter) SetCategory(ctx context.Context, hash, category string) error {
	if a.client == nil {
		return domain.ErrApplyQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.ErrApplyDownloadNotFound
	}

	if err := a.client.SetCategory(ctx, targetHash, strings.TrimSpace(category)); err != nil {
		return mapQBError(err, &applyMutationErrorSentinels)
	}
	return nil
}
