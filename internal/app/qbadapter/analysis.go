package qbadapter

import (
	"context"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/animeanalysis"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/seriesanalysis"
)

// CompletedHashChecker проверяет, зарегистрирован ли хеш как завершённая запись истории.
type CompletedHashChecker interface {
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
}

var analysisErrorSentinels = errorSentinels{
	unavailable: domain.ErrAnalysisQBittorrentUnavailable,
	notFound:    domain.ErrAnalysisDownloadNotFound,
	rejected:    domain.ErrAnalysisQBittorrentRejected,
}

// qbAnalysisClient инкапсулирует общую read-only логику чтения раздачи и её файлов из qBittorrent.
type qbAnalysisClient struct {
	client          qbtypes.Client
	pendingCategory string
	targetCategory  string
	completed       CompletedHashChecker
}

func newQBAnalysisClient(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed CompletedHashChecker,
) qbAnalysisClient {
	return qbAnalysisClient{
		client:          client,
		pendingCategory: strings.TrimSpace(pendingCategory),
		targetCategory:  strings.TrimSpace(targetCategory),
		completed:       completed,
	}
}

func (c qbAnalysisClient) getDownload(ctx context.Context, hash string) (qbtypes.Download, error) {
	if c.client == nil {
		return qbtypes.Download{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return qbtypes.Download{}, domain.ErrAnalysisDownloadNotFound
	}
	items, err := c.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return qbtypes.Download{}, mapQBError(err, &analysisErrorSentinels)
	}
	found, ok := findDownloadByHash(items, targetHash)
	if !ok {
		return qbtypes.Download{}, domain.ErrAnalysisDownloadNotFound
	}
	if c.pendingCategory == "" {
		return found, nil
	}

	foundCategory := strings.TrimSpace(found.Category)
	if foundCategory == c.pendingCategory {
		return found, nil
	}

	if c.targetCategory != "" && c.targetCategory != c.pendingCategory && c.completed != nil && foundCategory == c.targetCategory {
		done, chkErr := c.completed.IsCompletedHash(ctx, targetHash)
		if chkErr != nil {
			return qbtypes.Download{}, fmt.Errorf("check completed history hash: %w", chkErr)
		}
		if done {
			return qbtypes.Download{}, domain.ErrAnalysisDownloadNotFound
		}
		return found, nil
	}

	return qbtypes.Download{}, domain.ErrAnalysisDownloadNotFound
}

func (c qbAnalysisClient) getFiles(ctx context.Context, hash string) ([]qbtypes.File, error) {
	if c.client == nil {
		return nil, domain.ErrAnalysisQBittorrentUnavailable
	}

	raw, err := c.client.GetFiles(ctx, strings.TrimSpace(hash))
	if err != nil {
		return nil, mapQBError(err, &analysisErrorSentinels)
	}

	return raw, nil
}

func mapAnalysisFiles[T any](
	ctx context.Context,
	base qbAnalysisClient,
	hash string,
	mapFn func(qbtypes.File) T,
) ([]T, error) {
	raw, err := base.getFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	files := make([]T, 0, len(raw))
	for _, f := range raw {
		files = append(files, mapFn(f))
	}
	return files, nil
}

type qbMovieAnalysisAdapter struct {
	base qbAnalysisClient
}

// NewMovieAnalysis создаёт read-only адаптер чтения фильмов для сервиса анализа.
func NewMovieAnalysis(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed CompletedHashChecker,
) movieanalysis.TorrentReader {
	return &qbMovieAnalysisAdapter{
		base: newQBAnalysisClient(client, pendingCategory, targetCategory, completed),
	}
}

func (a *qbMovieAnalysisAdapter) GetDownload(ctx context.Context, hash string) (movieanalysis.TorrentDownload, error) {
	d, err := a.base.getDownload(ctx, hash)
	if err != nil {
		return movieanalysis.TorrentDownload{}, err
	}
	return movieanalysis.TorrentDownload{
		Hash:     d.Hash,
		Name:     d.Name,
		Category: d.Category,
		Size:     d.Size,
		Progress: d.Progress,
		State:    d.State,
	}, nil
}

func (a *qbMovieAnalysisAdapter) GetFiles(ctx context.Context, hash string) ([]movieanalysis.TorrentFile, error) {
	return mapAnalysisFiles(ctx, a.base, hash, func(f qbtypes.File) movieanalysis.TorrentFile {
		return movieanalysis.TorrentFile{
			Name: f.Name,
			Size: f.Size,
		}
	})
}

type qbSeriesAnalysisAdapter struct {
	base qbAnalysisClient
}

// NewSeriesAnalysis создаёт read-only адаптер чтения сериалов для сервиса анализа.
func NewSeriesAnalysis(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed CompletedHashChecker,
) seriesanalysis.TorrentReader {
	return &qbSeriesAnalysisAdapter{
		base: newQBAnalysisClient(client, pendingCategory, targetCategory, completed),
	}
}

func (a *qbSeriesAnalysisAdapter) GetDownload(ctx context.Context, hash string) (seriesanalysis.TorrentDownload, error) {
	d, err := a.base.getDownload(ctx, hash)
	if err != nil {
		return seriesanalysis.TorrentDownload{}, err
	}
	return seriesanalysis.TorrentDownload{
		Hash:     d.Hash,
		Name:     d.Name,
		Category: d.Category,
		Size:     d.Size,
		Progress: d.Progress,
		State:    d.State,
	}, nil
}

func (a *qbSeriesAnalysisAdapter) GetFiles(ctx context.Context, hash string) ([]seriesanalysis.TorrentFile, error) {
	return mapAnalysisFiles(ctx, a.base, hash, func(f qbtypes.File) seriesanalysis.TorrentFile {
		return seriesanalysis.TorrentFile{
			Name: f.Name,
			Size: f.Size,
		}
	})
}

type qbAnimeAnalysisAdapter struct {
	base qbAnalysisClient
}

// NewAnimeAnalysis создаёт read-only адаптер чтения аниме-раздач для категории ожидания
// и (для незавершённых в истории перезагрузок) целевой категории.
func NewAnimeAnalysis(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed CompletedHashChecker,
) animeanalysis.TorrentReader {
	return &qbAnimeAnalysisAdapter{
		base: newQBAnalysisClient(client, pendingCategory, targetCategory, completed),
	}
}

func (a *qbAnimeAnalysisAdapter) GetDownload(ctx context.Context, hash string) (animeanalysis.TorrentDownload, error) {
	d, err := a.base.getDownload(ctx, hash)
	if err != nil {
		return animeanalysis.TorrentDownload{}, err
	}
	return animeanalysis.TorrentDownload{
		Hash:     d.Hash,
		Name:     d.Name,
		Category: d.Category,
		Size:     d.Size,
		Progress: d.Progress,
		State:    d.State,
	}, nil
}

func (a *qbAnimeAnalysisAdapter) GetFiles(ctx context.Context, hash string) ([]animeanalysis.TorrentFile, error) {
	return mapAnalysisFiles(ctx, a.base, hash, func(f qbtypes.File) animeanalysis.TorrentFile {
		return animeanalysis.TorrentFile{
			Name: f.Name,
			Size: f.Size,
		}
	})
}

func (a *qbAnimeAnalysisAdapter) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	return resolveCategorySavePath(
		ctx,
		a.base.client,
		category,
		domain.ErrAnalysisQBittorrentUnavailable,
		domain.ErrAnalysisTargetCategoryNotSet,
		&analysisErrorSentinels,
	)
}
