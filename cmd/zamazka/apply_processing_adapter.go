package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/applyprocessing"
)

var _ applyprocessing.TorrentClient = (*qbApplyAdapter)(nil)

// qbApplyAdapter адаптирует клиент qBittorrent к минимальному контракту applyprocessing.TorrentClient.
type qbApplyAdapter struct {
	client qbtypes.Client
}

// newQBApplyAdapter создаёт адаптер qBittorrent для сервиса применения подтверждённых планов.
func newQBApplyAdapter(client qbtypes.Client) applyprocessing.TorrentClient {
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
		return applyprocessing.TorrentDownload{}, mapQBApplyReadError(err)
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
		return nil, mapQBApplyReadError(err)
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
	if a.client == nil {
		return "", domain.ErrApplyQBittorrentUnavailable
	}

	targetCategory := strings.TrimSpace(category)
	if targetCategory == "" {
		return "", fmt.Errorf("%w: category name is empty", domain.ErrApplyTargetCategoryNotSet)
	}

	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return "", mapQBApplyReadError(err)
	}

	cat, ok := categories[targetCategory]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", domain.ErrApplyTargetCategoryNotSet, targetCategory)
	}

	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", domain.ErrApplyTargetCategoryNotSet, targetCategory)
	}

	return savePath, nil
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
		return mapQBApplyMutationError(err)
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
		return mapQBApplyMutationError(err)
	}
	return nil
}

func mapQBApplyReadError(err error) error {
	return mapQBApplyError(err, domain.ErrApplyQBittorrentUnavailable)
}

func mapQBApplyMutationError(err error) error {
	return mapQBApplyError(err, domain.ErrApplyQBittorrentTimeout)
}

func mapQBApplyError(err, timeoutSentinel error) error {
	if err == nil {
		return nil
	}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, safeQBHistoryError{err: err})
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			return fmt.Errorf("%w: %w", timeoutSentinel, safeQBHistoryError{err: err})
		case qbtypes.ConnectionNetwork, qbtypes.ConnectionTLS:
			return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, safeQBHistoryError{err: err})
		}
		return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, safeQBHistoryError{err: err})
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", timeoutSentinel, safeQBHistoryError{err: err})
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, safeQBHistoryError{err: err})
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return fmt.Errorf("%w: %w", timeoutSentinel, safeQBHistoryError{err: err})
		}
		return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, safeQBHistoryError{err: err})
	}

	if isQBNotFoundError(err) {
		return fmt.Errorf("%w: %w", domain.ErrApplyDownloadNotFound, safeQBHistoryError{err: err})
	}

	return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentRejected, safeQBHistoryError{err: err})
}

func isQBNotFoundError(err error) bool {
	var apiErr *qbtypes.APIStatusError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}
