package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/applyprocessing"
)

type fakeQBApplyClient struct {
	qbtypes.Client

	downloads      []qbtypes.Download
	downloadsErr   error
	files          []qbtypes.File
	filesErr       error
	categories     map[string]qbtypes.Category
	categoriesErr  error
	renameErr      error
	setCategoryErr error

	lastListCat    string
	lastHashes     []string
	lastFilesHash  string
	getCategoriesN int
	renameCalls    []string
	setCatCalls    []string
}

func (f *fakeQBApplyClient) GetDownloads(_ context.Context, category string) ([]qbtypes.Download, error) {
	f.lastListCat = category
	if f.downloadsErr != nil {
		return nil, f.downloadsErr
	}
	return f.downloads, nil
}

func (f *fakeQBApplyClient) GetDownloadsByHashes(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
	f.lastHashes = append([]string(nil), hashes...)
	if f.downloadsErr != nil {
		return nil, f.downloadsErr
	}
	return f.downloads, nil
}

func (f *fakeQBApplyClient) GetFiles(_ context.Context, hash string) ([]qbtypes.File, error) {
	f.lastFilesHash = hash
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files, nil
}

func (f *fakeQBApplyClient) GetCategories(_ context.Context) (map[string]qbtypes.Category, error) {
	f.getCategoriesN++
	if f.categoriesErr != nil {
		return nil, f.categoriesErr
	}
	return f.categories, nil
}

func (f *fakeQBApplyClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.renameCalls = append(f.renameCalls, hash+":"+oldPath+"->"+newPath)
	return f.renameErr
}

func (f *fakeQBApplyClient) SetCategory(_ context.Context, hash, category string) error {
	f.setCatCalls = append(f.setCatCalls, hash+":"+category)
	return f.setCategoryErr
}

func TestQBApplyAdapter_NilClient(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	adapter := newQBApplyAdapter(nil)

	_, err := adapter.GetDownload(ctx, "h1")
	require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

	_, err = adapter.GetFiles(ctx, "h1")
	require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

	_, err = adapter.GetCategorySavePath(ctx, "movies-ready")
	require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

	err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
	require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

	err = adapter.SetCategory(ctx, "h1", "movies-ready")
	require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
}

func TestQBApplyAdapter_GetDownloadAndFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns matching download and converts fields including AutoTMM", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			downloads: []qbtypes.Download{
				{Hash: "other", Name: "Other"},
				{
					Hash:        "h1",
					Name:        "Dune (2021)",
					Category:    "movies-pending",
					SavePath:    "/downloads/movies-pending",
					ContentPath: "/downloads/movies-pending/Dune (2021)/Dune (2021).mkv",
					State:       "uploading",
					AutoTMM:     true,
				},
			},
		}
		adapter := newQBApplyAdapter(client)

		dl, err := adapter.GetDownload(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"h1"}, client.lastHashes)
		require.Equal(t, applyprocessing.TorrentDownload{
			Hash:        "h1",
			Name:        "Dune (2021)",
			Category:    "movies-pending",
			SavePath:    "/downloads/movies-pending",
			ContentPath: "/downloads/movies-pending/Dune (2021)/Dune (2021).mkv",
			State:       "uploading",
			AutoTMM:     true,
		}, dl)
	})

	t.Run("preserves AutoTMM false", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			downloads: []qbtypes.Download{
				{
					Hash:     "h2",
					Name:     "Show",
					Category: "series-pending",
					SavePath: "/downloads/series-pending",
					State:    "stalledUP",
					AutoTMM:  false,
				},
			},
		}
		adapter := newQBApplyAdapter(client)

		dl, err := adapter.GetDownload(ctx, "h2")
		require.NoError(t, err)
		require.False(t, dl.AutoTMM)
	})

	t.Run("returns ErrApplyDownloadNotFound when hash is missing or blank", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other"}},
		}
		adapter := newQBApplyAdapter(client)

		_, err := adapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)

		_, err = adapter.GetDownload(ctx, "   ")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
	})

	t.Run("GetFiles forwards trimmed hash and converts file list", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			files: []qbtypes.File{
				{Name: "Show/01.mkv", Size: 2048},
				{Name: "Show/Subs/01.ass", Size: 512},
			},
		}
		adapter := newQBApplyAdapter(client)

		files, err := adapter.GetFiles(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, "h1", client.lastFilesHash)
		require.Equal(t, []applyprocessing.TorrentFile{
			{Name: "Show/01.mkv", Size: 2048},
			{Name: "Show/Subs/01.ass", Size: 512},
		}, files)
	})

	t.Run("GetFiles maps blank hash and 404 errors to ErrApplyDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			filesErr: &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
		}
		adapter := newQBApplyAdapter(client)

		_, err := adapter.GetFiles(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)

		_, err = adapter.GetFiles(ctx, "  ")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
	})
}

func TestQBApplyAdapter_GetCategorySavePath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns trimmed savePath for existing category", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			categories: map[string]qbtypes.Category{
				"movies-ready": {Name: "movies-ready", SavePath: " /library/movies "},
			},
		}
		adapter := newQBApplyAdapter(client)

		savePath, err := adapter.GetCategorySavePath(ctx, " movies-ready ")
		require.NoError(t, err)
		require.Equal(t, "/library/movies", savePath)
		require.Equal(t, 1, client.getCategoriesN)
	})

	t.Run("returns ErrApplyTargetCategoryNotSet for empty name, missing category, or empty savePath", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{
			categories: map[string]qbtypes.Category{
				"empty-path": {Name: "empty-path", SavePath: "   "},
			},
		}
		adapter := newQBApplyAdapter(client)

		_, err := adapter.GetCategorySavePath(ctx, "  ")
		require.ErrorIs(t, err, domain.ErrApplyTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "unknown")
		require.ErrorIs(t, err, domain.ErrApplyTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "empty-path")
		require.ErrorIs(t, err, domain.ErrApplyTargetCategoryNotSet)
	})
}

func TestQBApplyAdapter_Mutations(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("RenameFile forwards trimmed hash and exact file paths", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{}
		adapter := newQBApplyAdapter(client)

		err := adapter.RenameFile(ctx, " h1 ", "Old/01.mkv", "New/Show - S01E01.mkv")
		require.NoError(t, err)
		require.Equal(t, []string{"h1:Old/01.mkv->New/Show - S01E01.mkv"}, client.renameCalls)
	})

	t.Run("SetCategory forwards trimmed hash and category", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{}
		adapter := newQBApplyAdapter(client)

		err := adapter.SetCategory(ctx, " h1 ", " series-ready ")
		require.NoError(t, err)
		require.Equal(t, []string{"h1:series-ready"}, client.setCatCalls)
	})

	t.Run("blank hash on RenameFile or SetCategory returns ErrApplyDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBApplyClient{}
		adapter := newQBApplyAdapter(client)

		err := adapter.RenameFile(ctx, "   ", "a.mkv", "b.mkv")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)

		err = adapter.SetCategory(ctx, "   ", "series-ready")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.Empty(t, client.renameCalls)
		require.Empty(t, client.setCatCalls)
	})
}

func TestQBApplyAdapter_ErrorMapping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	unavailableCases := []struct {
		name string
		err  error
	}{
		{name: "auth error", err: &qbtypes.AuthError{Message: "forbidden"}},
		{name: "connection network error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}},
		{name: "connection tls error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS}},
		{name: "wrapped connection error", err: errors.Join(errors.New("qbittorrent: failed to execute rename file request"), &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork})},
		{name: "context canceled", err: context.Canceled},
	}

	for _, tc := range unavailableCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := newQBApplyAdapter(&fakeQBApplyClient{
				downloadsErr:   tc.err,
				filesErr:       tc.err,
				categoriesErr:  tc.err,
				renameErr:      tc.err,
				setCategoryErr: tc.err,
			})

			_, err := adapter.GetDownload(ctx, "h1")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

			_, err = adapter.GetFiles(ctx, "h1")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

			_, err = adapter.GetCategorySavePath(ctx, "movies-ready")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

			err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

			err = adapter.SetCategory(ctx, "h1", "movies-ready")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		})
	}

	timeoutCases := []struct {
		name string
		err  error
	}{
		{name: "connection timeout error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}},
		{name: "deadline exceeded", err: context.DeadlineExceeded},
		{name: "net timeout error", err: &net.OpError{Op: "dial", Err: context.DeadlineExceeded}},
	}

	for _, tc := range timeoutCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := newQBApplyAdapter(&fakeQBApplyClient{
				downloadsErr:   tc.err,
				filesErr:       tc.err,
				categoriesErr:  tc.err,
				renameErr:      tc.err,
				setCategoryErr: tc.err,
			})

			_, err := adapter.GetDownload(ctx, "h1")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentTimeout)

			_, err = adapter.GetFiles(ctx, "h1")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentTimeout)

			_, err = adapter.GetCategorySavePath(ctx, "movies-ready")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentTimeout)

			err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentTimeout)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

			err = adapter.SetCategory(ctx, "h1", "movies-ready")
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentTimeout)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		})
	}

	t.Run("404 errors on files and mutations map to ErrApplyDownloadNotFound", func(t *testing.T) {
		t.Parallel()

		adapter := newQBApplyAdapter(&fakeQBApplyClient{
			filesErr:       &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
			renameErr:      &qbtypes.APIStatusError{Operation: "rename file", StatusCode: http.StatusNotFound, Body: "Not Found"},
			setCategoryErr: &qbtypes.APIStatusError{Operation: "set category", StatusCode: http.StatusNotFound, Body: "Not Found"},
		})

		_, err := adapter.GetFiles(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

		err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

		err = adapter.SetCategory(ctx, "h1", "movies-ready")
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
	})

	t.Run("non-connection non-404 API errors map to ErrApplyQBittorrentRejected without leaking raw body", func(t *testing.T) {
		t.Parallel()

		apiErr := errors.New("qbittorrent: rename file failed with status 409: secret-body-detail")
		adapter := newQBApplyAdapter(&fakeQBApplyClient{
			downloadsErr:   apiErr,
			filesErr:       apiErr,
			categoriesErr:  apiErr,
			renameErr:      apiErr,
			setCategoryErr: apiErr,
		})

		for _, err := range []error{
			func() error { _, e := adapter.GetDownload(ctx, "h1"); return e }(),
			func() error { _, e := adapter.GetFiles(ctx, "h1"); return e }(),
			func() error { _, e := adapter.GetCategorySavePath(ctx, "movies-ready"); return e }(),
			adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv"),
			adapter.SetCategory(ctx, "h1", "movies-ready"),
		} {
			require.ErrorIs(t, err, domain.ErrApplyQBittorrentRejected)
			require.ErrorIs(t, err, apiErr)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
			require.NotErrorIs(t, err, domain.ErrApplyDownloadNotFound)
			require.NotContains(t, err.Error(), "secret-body-detail")
		}
	})
}
