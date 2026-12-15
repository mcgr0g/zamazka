package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/movieanalysis"
)

type fakeQBMovieClient struct {
	qbtypes.Client
	downloads   []qbtypes.Download
	downloadsFn func(ctx context.Context, category string) ([]qbtypes.Download, error)
	files       []qbtypes.File
	filesErr    error
}

func (f *fakeQBMovieClient) GetDownloads(ctx context.Context, category string) ([]qbtypes.Download, error) {
	if f.downloadsFn != nil {
		return f.downloadsFn(ctx, category)
	}
	return f.downloads, nil
}

func (f *fakeQBMovieClient) GetFiles(_ context.Context, _ string) ([]qbtypes.File, error) {
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files, nil
}

func TestQBMovieAnalysisAdapter_NilClientAndErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil client returns ErrQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		adapter := newQBMovieAnalysisAdapter(nil, "radarr")
		_, err := adapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = adapter.GetFiles(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
	})

	t.Run("auth and connection errors map to ErrQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		authAdapter := newQBMovieAnalysisAdapter(&fakeQBMovieClient{
			downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
				return nil, &qbtypes.AuthError{Message: "forbidden"}
			},
		}, "radarr")
		_, err := authAdapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		connAdapter := newQBMovieAnalysisAdapter(&fakeQBMovieClient{
			downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
				return nil, &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}
			},
		}, "radarr")
		_, err = connAdapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
	})

	t.Run("missing hash returns ErrDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		adapter := newQBMovieAnalysisAdapter(&fakeQBMovieClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "radarr"}},
		}, "radarr")
		_, err := adapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})

	t.Run("finds matching download and files", func(t *testing.T) {
		t.Parallel()

		adapter := newQBMovieAnalysisAdapter(&fakeQBMovieClient{
			downloads: []qbtypes.Download{{Hash: "h1", Name: "Dune (2021)", Category: "radarr", Size: 2048}},
			files:     []qbtypes.File{{Name: "Dune (2021).mkv", Size: 2048}},
		}, "radarr")

		dl, err := adapter.GetDownload(ctx, "h1")
		require.NoError(t, err)
		require.Equal(t, "Dune (2021)", dl.Name)

		files, err := adapter.GetFiles(ctx, "h1")
		require.NoError(t, err)
		require.Equal(t, []movieanalysis.TorrentFile{{Name: "Dune (2021).mkv", Size: 2048}}, files)
	})
}
