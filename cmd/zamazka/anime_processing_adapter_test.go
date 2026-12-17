package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/usecase/animeprocessing"
)

type fakeQBAnimeProcessingClient struct {
	qbtypes.Client

	downloads       []qbtypes.Download
	downloadsErr    error
	categories      map[string]qbtypes.Category
	categoriesErr   error
	renameErr       error
	setCategoryErr  error
	createTagsErr   error
	addTagsErr      error
	lastListCat     string
	getCategoriesN  int
	renameCalls     []string
	setCatCalls     []string
	createTagsCalls [][]string
	addTagsCalls    []string
	callOrder       []string
}

func (f *fakeQBAnimeProcessingClient) GetDownloads(_ context.Context, category string) ([]qbtypes.Download, error) {
	f.lastListCat = category
	f.callOrder = append(f.callOrder, "GetDownloads:"+category)
	if f.downloadsErr != nil {
		return nil, f.downloadsErr
	}
	return f.downloads, nil
}

func (f *fakeQBAnimeProcessingClient) GetCategories(_ context.Context) (map[string]qbtypes.Category, error) {
	f.getCategoriesN++
	f.callOrder = append(f.callOrder, "GetCategories")
	if f.categoriesErr != nil {
		return nil, f.categoriesErr
	}
	return f.categories, nil
}

func (f *fakeQBAnimeProcessingClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.renameCalls = append(f.renameCalls, hash+":"+oldPath+"->"+newPath)
	f.callOrder = append(f.callOrder, "RenameFile:"+hash+":"+oldPath+"->"+newPath)
	return f.renameErr
}

func (f *fakeQBAnimeProcessingClient) SetCategory(_ context.Context, hash, category string) error {
	f.setCatCalls = append(f.setCatCalls, hash+":"+category)
	f.callOrder = append(f.callOrder, "SetCategory:"+hash+":"+category)
	return f.setCategoryErr
}

func (f *fakeQBAnimeProcessingClient) CreateTags(_ context.Context, tags []string) error {
	copied := append([]string(nil), tags...)
	f.createTagsCalls = append(f.createTagsCalls, copied)
	f.callOrder = append(f.callOrder, "CreateTags")
	return f.createTagsErr
}

func (f *fakeQBAnimeProcessingClient) AddTags(_ context.Context, hash string, tags []string) error {
	for _, tag := range tags {
		f.addTagsCalls = append(f.addTagsCalls, hash+":"+tag)
	}
	f.callOrder = append(f.callOrder, "AddTags:"+hash)
	return f.addTagsErr
}

func TestQBAnimeProcessingAdapter_NilClient(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	adapter := newQBAnimeProcessingAdapter(nil)

	_, err := adapter.GetDownload(ctx, "h1")
	require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

	_, err = adapter.GetCategorySavePath(ctx, "anime")
	require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

	err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
	require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

	err = adapter.SetCategory(ctx, "h1", "anime")
	require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

	err = adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
	require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
}

func TestQBAnimeProcessingAdapter_GetDownload(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns matching download with AutoTMM and parsed tags", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			downloads: []qbtypes.Download{
				{Hash: "other", Name: "Other"},
				{
					Hash:     "h1",
					Name:     "Frieren",
					Category: "ani-raw",
					SavePath: "/downloads/ani-raw",
					State:    "uploading",
					AutoTMM:  true,
					Tags:     " subs , , zamazano , ",
				},
			},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		dl, err := adapter.GetDownload(ctx, " h1 ")
		require.NoError(t, err)
		require.Empty(t, client.lastListCat)
		require.Equal(t, animeprocessing.TorrentDownload{
			Hash:     "h1",
			Name:     "Frieren",
			Category: "ani-raw",
			SavePath: "/downloads/ani-raw",
			State:    "uploading",
			AutoTMM:  true,
			Tags:     []string{"subs", "zamazano"},
		}, dl)
	})

	t.Run("handles empty tags and AutoTMM false", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			downloads: []qbtypes.Download{
				{
					Hash:     "h2",
					Name:     "Bocchi",
					Category: "anime",
					SavePath: "/media/anime",
					State:    "stalledUP",
					AutoTMM:  false,
					Tags:     "   ",
				},
			},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		dl, err := adapter.GetDownload(ctx, "h2")
		require.NoError(t, err)
		require.False(t, dl.AutoTMM)
		require.Nil(t, dl.Tags)
	})

	t.Run("returns ErrAnimeProcDownloadNotFound when hash is missing or empty", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			downloads: []qbtypes.Download{{Hash: "other", Name: "Other"}},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		_, err := adapter.GetDownload(ctx, "missing")
		require.ErrorIs(t, err, domain.ErrAnimeProcDownloadNotFound)

		_, err = adapter.GetDownload(ctx, "   ")
		require.ErrorIs(t, err, domain.ErrAnimeProcDownloadNotFound)
	})
}

func TestQBAnimeProcessingAdapter_GetCategorySavePath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns trimmed savePath for existing category", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			categories: map[string]qbtypes.Category{
				"anime": {Name: "anime", SavePath: " /library/anime "},
			},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		savePath, err := adapter.GetCategorySavePath(ctx, " anime ")
		require.NoError(t, err)
		require.Equal(t, "/library/anime", savePath)
		require.Equal(t, 1, client.getCategoriesN)
	})

	t.Run("rejects missing category, empty category name, and empty savePath", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			categories: map[string]qbtypes.Category{
				"empty-path": {Name: "empty-path", SavePath: "   "},
			},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		_, err := adapter.GetCategorySavePath(ctx, "unknown")
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "empty-path")
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)

		_, err = adapter.GetCategorySavePath(ctx, "  ")
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
	})
}

func TestQBAnimeProcessingAdapter_MutationsAndTags(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("RenameFile forwards trimmed hash and exact file paths", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{}
		adapter := newQBAnimeProcessingAdapter(client)

		err := adapter.RenameFile(ctx, " h1 ", "Sub/01.ass", "Show - S01E01.rus.ass")
		require.NoError(t, err)
		require.Equal(t, []string{"h1:Sub/01.ass->Show - S01E01.rus.ass"}, client.renameCalls)
	})

	t.Run("SetCategory forwards trimmed hash and category", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{}
		adapter := newQBAnimeProcessingAdapter(client)

		err := adapter.SetCategory(ctx, " h1 ", " anime ")
		require.NoError(t, err)
		require.Equal(t, []string{"h1:anime"}, client.setCatCalls)
	})

	t.Run("EnsureTagAndAssign calls CreateTags then AddTags", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{}
		adapter := newQBAnimeProcessingAdapter(client)

		err := adapter.EnsureTagAndAssign(ctx, " h1 ", " zamazano ")
		require.NoError(t, err)
		require.Equal(t, [][]string{{"zamazano"}}, client.createTagsCalls)
		require.Equal(t, []string{"h1:zamazano"}, client.addTagsCalls)
		require.Equal(t, []string{"CreateTags", "AddTags:h1"}, client.callOrder)
	})

	t.Run("EnsureTagAndAssign stops before AddTags on CreateTags failure", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{
			createTagsErr: errors.New("API error 500"),
		}
		adapter := newQBAnimeProcessingAdapter(client)

		err := adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
		require.Error(t, err)
		require.Empty(t, client.addTagsCalls)
	})

	t.Run("EnsureTagAndAssign rejects blank tag", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnimeProcessingClient{}
		adapter := newQBAnimeProcessingAdapter(client)

		err := adapter.EnsureTagAndAssign(ctx, "h1", "   ")
		require.Error(t, err)
		require.Empty(t, client.createTagsCalls)
		require.Empty(t, client.addTagsCalls)
	})
}

func TestQBAnimeProcessingAdapter_ErrorMapping(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	cases := []struct {
		name string
		err  error
	}{
		{name: "auth error", err: &qbtypes.AuthError{Message: "forbidden"}},
		{name: "connection network error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}},
		{name: "connection timeout error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}},
		{name: "deadline exceeded", err: context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
				downloadsErr:   tc.err,
				categoriesErr:  tc.err,
				renameErr:      tc.err,
				setCategoryErr: tc.err,
				createTagsErr:  tc.err,
				addTagsErr:     tc.err,
			})

			_, err := adapter.GetDownload(ctx, "h1")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

			_, err = adapter.GetCategorySavePath(ctx, "anime")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

			err = adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

			err = adapter.SetCategory(ctx, "h1", "anime")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

			err = adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		})
	}

	t.Run("AddTags auth or connection error maps to ErrAnimeProcQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		adapter := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
			addTagsErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork},
		})
		err := adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
	})

	t.Run("non-connection API errors are preserved without false unavailable mapping", func(t *testing.T) {
		t.Parallel()

		apiErr := errors.New("API error 409: conflict")
		adapter := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
			renameErr:      apiErr,
			setCategoryErr: apiErr,
		})

		err := adapter.RenameFile(ctx, "h1", "a.mkv", "b.mkv")
		require.ErrorIs(t, err, apiErr)
		require.NotErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)

		err = adapter.SetCategory(ctx, "h1", "anime")
		require.ErrorIs(t, err, apiErr)
		require.NotErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
	})
}

func TestRemuxRunnerAdapter(t *testing.T) {
	t.Run("nil runner returns error on CheckAvailable and RemuxEpisode", func(t *testing.T) {
		t.Parallel()
		adapter := newRemuxRunnerAdapter(nil)
		require.Error(t, adapter.CheckAvailable())
		_, err := adapter.RemuxEpisode(t.Context(), animeprocessing.RemuxEpisodeInput{})
		require.Error(t, err)
	})

	t.Run("delegates CheckAvailable and RemuxEpisode to MKVMergeRunner", func(t *testing.T) {
		sourceDir := t.TempDir()
		targetDir := t.TempDir()
		fakeBin := t.TempDir()

		videoPath := filepath.Join(sourceDir, "ep01.mkv")
		require.NoError(t, os.WriteFile(videoPath, []byte("video"), 0o600))

		fakeMKV := filepath.Join(fakeBin, "mkvmerge")
		script := "#!/bin/sh\nout=\"\"\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = \"-o\" ]; then shift; out=\"$1\"; break; fi\n  shift\ndone\nprintf '\\x1a\\x45\\xdf\\xa3ok' > \"$out\"\n"
		//nolint:gosec // G306: тестовый исполняемый скрипт fake mkvmerge в t.TempDir()
		require.NoError(t, os.WriteFile(fakeMKV, []byte(script), 0o755))
		t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

		adapter := newRemuxRunnerAdapter(remuxer.New(nil))
		require.NoError(t, adapter.CheckAvailable())

		out, err := adapter.RemuxEpisode(t.Context(), animeprocessing.RemuxEpisodeInput{
			SourceDir:  sourceDir,
			TargetDir:  targetDir,
			TargetName: "Show - S01E01.mkv",
			VideoPath:  "ep01.mkv",
		})
		require.NoError(t, err)
		require.Equal(t, filepath.Join(targetDir, "Show - S01E01.mkv"), out.FinalPath)
		require.Greater(t, out.FileSize, int64(0))
	})
}
