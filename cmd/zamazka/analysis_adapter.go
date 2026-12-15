package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/seriesanalysis"
)

// qbAnalysisClient инкапсулирует общую read-only логику чтения раздачи и её файлов из qBittorrent.
type qbAnalysisClient struct {
	client          qbtypes.Client
	pendingCategory string
}

func newQBAnalysisClient(client qbtypes.Client, pendingCategory string) qbAnalysisClient {
	return qbAnalysisClient{
		client:          client,
		pendingCategory: strings.TrimSpace(pendingCategory),
	}
}

func (c qbAnalysisClient) getDownload(ctx context.Context, hash string) (qbtypes.Download, error) {
	if c.client == nil {
		return qbtypes.Download{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	items, err := c.client.GetDownloads(ctx, c.pendingCategory)
	if err != nil {
		return qbtypes.Download{}, mapQBAnalysisError(err)
	}

	targetHash := strings.TrimSpace(hash)
	for _, d := range items {
		if d.Hash == targetHash {
			return d, nil
		}
	}

	return qbtypes.Download{}, domain.ErrAnalysisDownloadNotFound
}

func (c qbAnalysisClient) getFiles(ctx context.Context, hash string) ([]qbtypes.File, error) {
	if c.client == nil {
		return nil, domain.ErrAnalysisQBittorrentUnavailable
	}

	raw, err := c.client.GetFiles(ctx, strings.TrimSpace(hash))
	if err != nil {
		if strings.Contains(err.Error(), "API error 404") {
			return nil, fmt.Errorf("%w: %w", domain.ErrAnalysisDownloadNotFound, err)
		}
		return nil, mapQBAnalysisError(err)
	}

	return raw, nil
}

func mapQBAnalysisError(err error) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, err)
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, err)
	}

	return fmt.Errorf("%w: %w", domain.ErrAnalysisQBittorrentUnavailable, err)
}

type qbMovieAnalysisAdapter struct {
	base qbAnalysisClient
}

func newQBMovieAnalysisAdapter(client qbtypes.Client, movieCategory string) movieanalysis.TorrentReader {
	return &qbMovieAnalysisAdapter{
		base: newQBAnalysisClient(client, movieCategory),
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
	}, nil
}

func (a *qbMovieAnalysisAdapter) GetFiles(ctx context.Context, hash string) ([]movieanalysis.TorrentFile, error) {
	raw, err := a.base.getFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	files := make([]movieanalysis.TorrentFile, 0, len(raw))
	for _, f := range raw {
		files = append(files, movieanalysis.TorrentFile{
			Name: f.Name,
			Size: f.Size,
		})
	}
	return files, nil
}

type qbSeriesAnalysisAdapter struct {
	base qbAnalysisClient
}

func newQBSeriesAnalysisAdapter(client qbtypes.Client, seriesCategory string) seriesanalysis.TorrentReader {
	return &qbSeriesAnalysisAdapter{
		base: newQBAnalysisClient(client, seriesCategory),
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
	raw, err := a.base.getFiles(ctx, hash)
	if err != nil {
		return nil, err
	}
	files := make([]seriesanalysis.TorrentFile, 0, len(raw))
	for _, f := range raw {
		files = append(files, seriesanalysis.TorrentFile{
			Name: f.Name,
			Size: f.Size,
		})
	}
	return files, nil
}
