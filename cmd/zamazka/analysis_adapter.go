package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/animeanalysis"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/seriesanalysis"
)

type completedHashChecker interface {
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
}

// qbAnalysisClient инкапсулирует общую read-only логику чтения раздачи и её файлов из qBittorrent.
type qbAnalysisClient struct {
	client          qbtypes.Client
	pendingCategory string
	targetCategory  string
	completed       completedHashChecker
}

func newQBAnalysisClient(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed completedHashChecker,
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
		return qbtypes.Download{}, mapQBAnalysisError(err)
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

func findDownloadByHash(items []qbtypes.Download, targetHash string) (qbtypes.Download, bool) {
	for i := range items {
		if items[i].Hash == targetHash {
			return items[i], true
		}
	}
	return qbtypes.Download{}, false
}

func (c qbAnalysisClient) getFiles(ctx context.Context, hash string) ([]qbtypes.File, error) {
	if c.client == nil {
		return nil, domain.ErrAnalysisQBittorrentUnavailable
	}

	raw, err := c.client.GetFiles(ctx, strings.TrimSpace(hash))
	if err != nil {
		if isQBNotFoundError(err) {
			return nil, fmt.Errorf("%w: %w", domain.ErrAnalysisDownloadNotFound, safeQBHistoryError{err: err})
		}
		return nil, mapQBAnalysisError(err)
	}

	return raw, nil
}

func mapQBAnalysisError(err error) error {
	if err == nil {
		return nil
	}
	safeErr := safeQBHistoryError{err: err}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, safeErr)
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, safeErr)
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, safeErr)
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, safeErr)
	}

	if isQBNotFoundError(err) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisDownloadNotFound, safeErr)
	}

	return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentRejected, safeErr)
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

func newQBMovieAnalysisAdapter(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed completedHashChecker,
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

func newQBSeriesAnalysisAdapter(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed completedHashChecker,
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

// qbAnimeAnalysisAdapter адаптирует общий read-only клиент торрентов к контракту анализа сложного аниме.
type qbAnimeAnalysisAdapter struct {
	base qbAnalysisClient
}

// newQBAnimeAnalysisAdapter создаёт read-only адаптер чтения аниме-раздач для категории ожидания
// и (для незавершённых в истории перезагрузок) целевой категории.
func newQBAnimeAnalysisAdapter(
	client qbtypes.Client,
	pendingCategory, targetCategory string,
	completed completedHashChecker,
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
	if a.base.client == nil {
		return "", domain.ErrAnalysisQBittorrentUnavailable
	}

	targetCategory := strings.TrimSpace(category)
	if targetCategory == "" {
		return "", fmt.Errorf("%w: category name is empty", domain.ErrAnalysisTargetCategoryNotSet)
	}

	categories, err := a.base.client.GetCategories(ctx)
	if err != nil {
		return "", mapQBAnalysisError(err)
	}

	cat, ok := categories[targetCategory]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", domain.ErrAnalysisTargetCategoryNotSet, targetCategory)
	}

	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", domain.ErrAnalysisTargetCategoryNotSet, targetCategory)
	}

	return savePath, nil
}
