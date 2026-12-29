package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/animeanalysis"
	"zamazka/internal/usecase/movieanalysis"
	"zamazka/internal/usecase/seriesanalysis"
)

type fakeQBAnalysisClient struct {
	qbtypes.Client
	downloads     []qbtypes.Download
	downloadsFn   func(ctx context.Context, category string) ([]qbtypes.Download, error)
	byHashesFn    func(ctx context.Context, hashes []string) ([]qbtypes.Download, error)
	files         []qbtypes.File
	filesFn       func(ctx context.Context, hash string) ([]qbtypes.File, error)
	filesErr      error
	categories    map[string]qbtypes.Category
	categoriesErr error
	lastCategory  string
	lastHashes    []string
	lastFilesHash string
	mutations     []string
}

func (f *fakeQBAnalysisClient) Delete(_ context.Context, hash string, _ bool) error {
	f.mutations = append(f.mutations, "Delete:"+hash)
	return nil
}

func (f *fakeQBAnalysisClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.mutations = append(f.mutations, "RenameFile:"+hash+":"+oldPath+"->"+newPath)
	return nil
}

func (f *fakeQBAnalysisClient) SetCategory(_ context.Context, hash, category string) error {
	f.mutations = append(f.mutations, "SetCategory:"+hash+":"+category)
	return nil
}

func (f *fakeQBAnalysisClient) GetCategories(_ context.Context) (map[string]qbtypes.Category, error) {
	if f.categoriesErr != nil {
		return nil, f.categoriesErr
	}
	return f.categories, nil
}

func (*fakeQBAnalysisClient) CreateTags(_ context.Context, _ []string) error {
	return nil
}

func (*fakeQBAnalysisClient) AddTags(_ context.Context, _ string, _ []string) error {
	return nil
}

func (*fakeQBAnalysisClient) RemoveTags(_ context.Context, _ string, _ []string) error {
	return nil
}

func (f *fakeQBAnalysisClient) GetDownloads(ctx context.Context, category string) ([]qbtypes.Download, error) {
	f.lastCategory = category
	if f.downloadsFn != nil {
		return f.downloadsFn(ctx, category)
	}
	return f.downloads, nil
}

func (f *fakeQBAnalysisClient) GetDownloadsByHashes(ctx context.Context, hashes []string) ([]qbtypes.Download, error) {
	f.lastHashes = append([]string(nil), hashes...)
	if f.byHashesFn != nil {
		return f.byHashesFn(ctx, hashes)
	}
	if f.downloadsFn != nil {
		return f.downloadsFn(ctx, "")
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

	t.Run("nil client returns ErrAnalysisQBittorrentUnavailable for movie, series, and anime", func(t *testing.T) {
		t.Parallel()

		movieAdapter := newQBMovieAnalysisAdapter(nil, "radarr", "movie", nil)
		_, err := movieAdapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = movieAdapter.GetFiles(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		seriesAdapter := newQBSeriesAnalysisAdapter(nil, "sonarr", "series", nil)
		_, err = seriesAdapter.GetDownload(ctx, "h2")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = seriesAdapter.GetFiles(ctx, "h2")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		animeAdapter := newQBAnimeAnalysisAdapter(nil, "ani-raw", "ani-ready", nil)
		_, err = animeAdapter.GetDownload(ctx, "h3")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		_, err = animeAdapter.GetFiles(ctx, "h3")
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
			{name: "canceled", err: context.Canceled},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				movieAdapter := newQBMovieAnalysisAdapter(&fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
					filesErr: tc.err,
				}, "radarr", "", nil)
				_, err := movieAdapter.GetDownload(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				_, err = movieAdapter.GetFiles(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

				seriesAdapter := newQBSeriesAnalysisAdapter(&fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
					filesErr: tc.err,
				}, "sonarr", "", nil)
				_, err = seriesAdapter.GetDownload(ctx, "h2")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				_, err = seriesAdapter.GetFiles(ctx, "h2")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

				animeClient := &fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
					filesErr: tc.err,
				}
				animeAdapter := newQBAnimeAnalysisAdapter(animeClient, "ani-raw", "", nil)
				_, err = animeAdapter.GetDownload(ctx, "h3")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				_, err = animeAdapter.GetFiles(ctx, "h3")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				require.Empty(t, animeClient.mutations)
			})
		}
	})

	t.Run("missing hash and 404 files map to ErrAnalysisDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		movieAdapter := newQBMovieAnalysisAdapter(&fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "radarr"}},
			filesErr:  &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
		}, "radarr", "", nil)
		_, err := movieAdapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		_, err = movieAdapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})

	t.Run("server rejection maps to ErrAnalysisQBittorrentRejected without raw body", func(t *testing.T) {
		t.Parallel()

		rawErr := errors.New("API error 500: secret internal body")
		movieAdapter := newQBMovieAnalysisAdapter(&fakeQBAnalysisClient{
			downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) { return nil, rawErr },
			filesErr:    rawErr,
		}, "radarr", "", nil)
		_, err := movieAdapter.GetDownload(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentRejected)
		require.NotContains(t, err.Error(), "secret internal body")

		_, err = movieAdapter.GetFiles(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentRejected)
		require.NotContains(t, err.Error(), "secret internal body")

		seriesAdapter := newQBSeriesAnalysisAdapter(&fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "sonarr"}},
			filesErr:  &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
		}, "sonarr", "", nil)
		_, err = seriesAdapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		_, err = seriesAdapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)

		animeClient := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other", Category: "ani-raw"}},
			filesErr:  &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
		}
		animeAdapter := newQBAnimeAnalysisAdapter(animeClient, "ani-raw", "", nil)
		_, err = animeAdapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		_, err = animeAdapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.Empty(t, animeClient.mutations)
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
		adapter := newQBMovieAnalysisAdapter(client, " radarr ", "", nil)

		dl, err := adapter.GetDownload(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"h1"}, client.lastHashes)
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
		adapter := newQBSeriesAnalysisAdapter(client, " sonarr ", "", nil)

		dl, err := adapter.GetDownload(ctx, " s1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"s1"}, client.lastHashes)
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

	t.Run("anime adapter finds matching download in configured category and files without mutations", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{
				{Hash: "other", Name: "Other Anime", Category: "ani-raw"},
				{
					Hash:     "a1",
					Name:     "Dungeon Meshi",
					Category: "ani-raw",
					Size:     8192,
					Progress: 0.5,
					State:    "downloading",
				},
			},
			files: []qbtypes.File{
				{Name: "Dungeon Meshi/01.mkv", Size: 4096},
				{Name: "Dungeon Meshi/Rus Sub/01.ass", Size: 128},
			},
		}
		adapter := newQBAnimeAnalysisAdapter(client, " ani-raw ", "", nil)

		dl, err := adapter.GetDownload(ctx, " a1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"a1"}, client.lastHashes)
		require.Equal(t, animeanalysis.TorrentDownload{
			Hash:     "a1",
			Name:     "Dungeon Meshi",
			Category: "ani-raw",
			Size:     8192,
			Progress: 0.5,
			State:    "downloading",
		}, dl)

		files, err := adapter.GetFiles(ctx, " a1 ")
		require.NoError(t, err)
		require.Equal(t, "a1", client.lastFilesHash)
		require.Equal(t, []animeanalysis.TorrentFile{
			{Name: "Dungeon Meshi/01.mkv", Size: 4096},
			{Name: "Dungeon Meshi/Rus Sub/01.ass", Size: 128},
		}, files)
		require.Empty(t, client.mutations)
	})

	t.Run("anime adapter resolves target category save path and maps errors", func(t *testing.T) {
		t.Parallel()

		nilAdapter := newQBAnimeAnalysisAdapter(nil, "ani-raw", "", nil)
		_, err := nilAdapter.GetCategorySavePath(ctx, "ani-ready")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		client := &fakeQBAnalysisClient{
			categories: map[string]qbtypes.Category{
				"ani-ready":  {Name: "ani-ready", SavePath: " /media/anime "},
				"empty-path": {Name: "empty-path", SavePath: "   "},
			},
		}
		adapter := newQBAnimeAnalysisAdapter(client, "ani-raw", "", nil)

		savePath, err := adapter.GetCategorySavePath(ctx, " ani-ready ")
		require.NoError(t, err)
		require.Equal(t, "/media/anime", savePath)

		_, err = adapter.GetCategorySavePath(ctx, "  ")
		require.ErrorIs(t, err, domain.ErrAnalysisTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "unknown")
		require.ErrorIs(t, err, domain.ErrAnalysisTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "empty-path")
		require.ErrorIs(t, err, domain.ErrAnalysisTargetCategoryNotSet)

		client.categoriesErr = &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}
		_, err = adapter.GetCategorySavePath(ctx, "ani-ready")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
	})
}

type stubCompletedHashChecker struct {
	done bool
	err  error
}

func (s stubCompletedHashChecker) IsCompletedHash(context.Context, string) (bool, error) {
	return s.done, s.err
}

func TestQBAnalysisAdapter_TargetCategoryFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	makeClient := func() (*fakeQBAnalysisClient, *[][]string) {
		var queried [][]string
		client := &fakeQBAnalysisClient{
			byHashesFn: func(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
				queried = append(queried, append([]string(nil), hashes...))
				return []qbtypes.Download{{Hash: "h-target", Name: "Severance", Category: "series"}}, nil
			},
		}
		return client, &queried
	}

	t.Run("allows unregistered torrent in target category", func(t *testing.T) {
		client, queried := makeClient()
		adapter := newQBSeriesAnalysisAdapter(client, "sonarr", "series", stubCompletedHashChecker{done: false})
		dl, err := adapter.GetDownload(ctx, "h-target")
		require.NoError(t, err)
		require.Equal(t, "series", dl.Category)
		require.Equal(t, [][]string{{"h-target"}}, *queried)
	})

	t.Run("rejects completed torrent in target category", func(t *testing.T) {
		client, queried := makeClient()
		adapter := newQBSeriesAnalysisAdapter(client, "sonarr", "series", stubCompletedHashChecker{done: true})
		_, err := adapter.GetDownload(ctx, "h-target")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.Equal(t, [][]string{{"h-target"}}, *queried)
	})

	t.Run("refuses target category fallback when checker is nil", func(t *testing.T) {
		client, queried := makeClient()
		adapter := newQBSeriesAnalysisAdapter(client, "sonarr", "series", nil)
		_, err := adapter.GetDownload(ctx, "h-target")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.Equal(t, [][]string{{"h-target"}}, *queried)
	})

	t.Run("rejects torrent from unrelated category without calling checker", func(t *testing.T) {
		client := &fakeQBAnalysisClient{
			byHashesFn: func(_ context.Context, _ []string) ([]qbtypes.Download, error) {
				return []qbtypes.Download{{Hash: "h-other", Name: "Other", Category: "radarr"}}, nil
			},
		}
		adapter := newQBSeriesAnalysisAdapter(client, "sonarr", "series", stubCompletedHashChecker{err: errors.New("must not be called")})
		_, err := adapter.GetDownload(ctx, "h-other")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})

	t.Run("propagates checker error", func(t *testing.T) {
		client, queried := makeClient()
		wantErr := errors.New("db offline")
		adapter := newQBSeriesAnalysisAdapter(client, "sonarr", "series", stubCompletedHashChecker{err: wantErr})
		_, err := adapter.GetDownload(ctx, "h-target")
		require.ErrorIs(t, err, wantErr)
		require.Equal(t, [][]string{{"h-target"}}, *queried)
	})
}
