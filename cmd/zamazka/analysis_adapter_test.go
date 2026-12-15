package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/seriesanalysis"
)

type fakeQBAnalysisClient struct {
	qbtypes.Client
	downloads     []qbtypes.Download
	downloadsFn   func(ctx context.Context, category string) ([]qbtypes.Download, error)
	files         []qbtypes.File
	filesFn       func(ctx context.Context, hash string) ([]qbtypes.File, error)
	filesErr      error
	lastCategory  string
	lastFilesHash string
}

func (f *fakeQBAnalysisClient) GetDownloads(ctx context.Context, category string) ([]qbtypes.Download, error) {
	f.lastCategory = category
	if f.downloadsFn != nil {
		return f.downloadsFn(ctx, category)
	}
	return f.downloads, nil
}

func (f *fakeQBAnalysisClient) GetFiles(ctx context.Context, hash string) ([]qbtypes.File, error) {
	f.lastFilesHash = hash
	if f.filesFn != nil {
		return f.filesFn(ctx, hash)
	}
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files, nil
}

func TestQBAnalysisAdapter_NilClientAndErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil client returns ErrAnalysisQBittorrentUnavailable for movie and series", func(t *testing.T) {
		t.Parallel()

		movieAdapter := newQBMovieAnalysisAdapter(nil, "radarr")
		_, err := movieAdapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = movieAdapter.GetFiles(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		seriesAdapter := newQBSeriesAnalysisAdapter(nil, "sonarr")
		_, err = seriesAdapter.GetDownload(ctx, "h2")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = seriesAdapter.GetFiles(ctx, "h2")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
	})

	t.Run("auth, connection, and deadline errors map to ErrAnalysisQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name string
			err  error
		}{
			{name: "auth error", err: &qbtypes.AuthError{Message: "forbidden"}},
			{name: "connection error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}},
			{name: "deadline exceeded", err: context.DeadlineExceeded},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				movieAdapter := newQBMovieAnalysisAdapter(&fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
					filesErr: tc.err,
				}, "radarr")
				_, err := movieAdapter.GetDownload(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				_, err = movieAdapter.GetFiles(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

				seriesAdapter := newQBSeriesAnalysisAdapter(&fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
					filesErr: tc.err,
				}, "sonarr")
				_, err = seriesAdapter.GetDownload(ctx, "h2")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				_, err = seriesAdapter.GetFiles(ctx, "h2")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
			})
		}
	})

	t.Run("missing hash and 404 files map to ErrAnalysisDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		movieAdapter := newQBMovieAnalysisAdapter(&fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "radarr"}},
			filesErr:  errors.New("API error 404: Not Found"),
		}, "radarr")
		_, err := movieAdapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		_, err = movieAdapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)

		seriesAdapter := newQBSeriesAnalysisAdapter(&fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "sonarr"}},
			filesErr:  errors.New("API error 404: Not Found"),
		}, "sonarr")
		_, err = seriesAdapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		_, err = seriesAdapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})
}

func TestQBAnalysisAdapter_FindsDownloadAndFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("movie adapter finds matching download and files", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "h1", Name: "Dune (2021)", Category: "radarr", Size: 2048}},
			files:     []qbtypes.File{{Name: "Dune (2021).mkv", Size: 2048}},
		}
		adapter := newQBMovieAnalysisAdapter(client, " radarr ")

		dl, err := adapter.GetDownload(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, "radarr", client.lastCategory)
		require.Equal(t, movieanalysis.TorrentDownload{
			Hash:     "h1",
			Name:     "Dune (2021)",
			Category: "radarr",
			Size:     2048,
		}, dl)

		files, err := adapter.GetFiles(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, "h1", client.lastFilesHash)
		require.Equal(t, []movieanalysis.TorrentFile{{Name: "Dune (2021).mkv", Size: 2048}}, files)
	})

	t.Run("series adapter finds matching download with progress/state and files", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{
				Hash:     "s1",
				Name:     "Frieren S01",
				Category: "sonarr",
				Size:     4096,
				Progress: 0.75,
				State:    "downloading",
			}},
			files: []qbtypes.File{
				{Name: "Frieren/01.mkv", Size: 2048},
				{Name: "Frieren/02.mkv", Size: 2048},
			},
		}
		adapter := newQBSeriesAnalysisAdapter(client, " sonarr ")

		dl, err := adapter.GetDownload(ctx, " s1 ")
		require.NoError(t, err)
		require.Equal(t, "sonarr", client.lastCategory)
		require.Equal(t, seriesanalysis.TorrentDownload{
			Hash:     "s1",
			Name:     "Frieren S01",
			Category: "sonarr",
			Size:     4096,
			Progress: 0.75,
			State:    "downloading",
		}, dl)

		files, err := adapter.GetFiles(ctx, " s1 ")
		require.NoError(t, err)
		require.Equal(t, "s1", client.lastFilesHash)
		require.Equal(t, []seriesanalysis.TorrentFile{
			{Name: "Frieren/01.mkv", Size: 2048},
			{Name: "Frieren/02.mkv", Size: 2048},
		}, files)
	})
}
