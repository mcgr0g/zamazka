package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/movieanalysis"
)

type qbMovieAnalysisAdapter struct {
	client        qbtypes.Client
	movieCategory string
}

func newQBMovieAnalysisAdapter(client qbtypes.Client, movieCategory string) movieanalysis.TorrentReader {
	return &qbMovieAnalysisAdapter{
		client:        client,
		movieCategory: strings.TrimSpace(movieCategory),
	}
}

func (a *qbMovieAnalysisAdapter) GetDownload(ctx context.Context, hash string) (movieanalysis.TorrentDownload, error) {
	if a.client == nil {
		return movieanalysis.TorrentDownload{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	items, err := a.client.GetDownloads(ctx, a.movieCategory)
	if err != nil {
		return movieanalysis.TorrentDownload{}, mapQBMovieAnalysisError(err)
	}

	targetHash := strings.TrimSpace(hash)
	for _, d := range items {
		if d.Hash == targetHash {
			return movieanalysis.TorrentDownload{
				Hash:     d.Hash,
				Name:     d.Name,
				Category: d.Category,
				Size:     d.Size,
			}, nil
		}
	}

	return movieanalysis.TorrentDownload{}, domain.ErrAnalysisDownloadNotFound
}

func (a *qbMovieAnalysisAdapter) GetFiles(ctx context.Context, hash string) ([]movieanalysis.TorrentFile, error) {
	if a.client == nil {
		return nil, domain.ErrAnalysisQBittorrentUnavailable
	}

	raw, err := a.client.GetFiles(ctx, strings.TrimSpace(hash))
	if err != nil {
		if strings.Contains(err.Error(), "API error 404") {
			return nil, fmt.Errorf("%w: %w", domain.ErrAnalysisDownloadNotFound, err)
		}
		return nil, mapQBMovieAnalysisError(err)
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

func mapQBMovieAnalysisError(err error) error {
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
