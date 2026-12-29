package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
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
	lastHashes      []string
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

func (f *fakeQBAnimeProcessingClient) GetDownloadsByHashes(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
	f.lastHashes = append([]string(nil), hashes...)
	f.callOrder = append(f.callOrder, "GetDownloadsByHashes:"+filepath.Join(hashes...))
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
					Hash:        "h1",
					Name:        "Frieren",
					Category:    "ani-raw",
					SavePath:    "/downloads/ani-raw",
					ContentPath: "/downloads/ani-raw/Frieren",
					State:       "uploading",
					AutoTMM:     true,
					Tags:        " subs , , zamazano , ",
				},
			},
		}
		adapter := newQBAnimeProcessingAdapter(client)

		dl, err := adapter.GetDownload(ctx, " h1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"h1"}, client.lastHashes)
		require.Equal(t, animeprocessing.TorrentDownload{
			Hash:        "h1",
			Name:        "Frieren",
			Category:    "ani-raw",
			SavePath:    "/downloads/ani-raw",
			ContentPath: "/downloads/ani-raw/Frieren",
			State:       "uploading",
			AutoTMM:     true,
			Tags:        []string{"subs", "zamazano"},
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

func TestQBAnimeProcessingAdapter_TagTimeoutPreservesUnknownOutcome(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	cases := []struct {
		name      string
		createErr error
		addErr    error
		wantCtx   bool
	}{
		{
			name:      "CreateTags ConnectionTimeout",
			createErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout},
		},
		{
			name:   "AddTags ConnectionTimeout",
			addErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout},
		},
		{
			name:    "AddTags DeadlineExceeded",
			addErr:  context.DeadlineExceeded,
			wantCtx: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adapter := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
				createTagsErr: tc.createErr,
				addTagsErr:    tc.addErr,
			})
			err := adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
			require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
			require.ErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
			if tc.wantCtx {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			}
		})
	}

	t.Run("non-timeout network error does not report unknown outcome", func(t *testing.T) {
		t.Parallel()

		adapter := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
			addTagsErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork},
		})
		err := adapter.EnsureTagAndAssign(ctx, "h1", "zamazano")
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.NotErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
	})

	t.Run("canceled context maps to unavailable and raw HTTP body is hidden", func(t *testing.T) {
		t.Parallel()

		adapterCancel := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
			addTagsErr: context.Canceled,
		})
		err := adapterCancel.EnsureTagAndAssign(ctx, "h1", "zamazano")
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.ErrorIs(t, err, context.Canceled)

		adapterRaw := newQBAnimeProcessingAdapter(&fakeQBAnimeProcessingClient{
			renameErr:      errors.New("qbittorrent: rename failed with status 500: super-secret-body"),
			setCategoryErr: errors.New("qbittorrent: set category failed with status 500: super-secret-body"),
			createTagsErr:  errors.New("qbittorrent: create tags failed with status 500: super-secret-body"),
			addTagsErr:     errors.New("qbittorrent: add tags failed with status 500: super-secret-body"),
		})
		require.NotContains(t, adapterRaw.RenameFile(ctx, "h1", "a", "b").Error(), "super-secret-body")
		require.NotContains(t, adapterRaw.SetCategory(ctx, "h1", "ani-ready").Error(), "super-secret-body")
		require.NotContains(t, adapterRaw.EnsureTagAndAssign(ctx, "h1", "zamazano").Error(), "super-secret-body")
	})
}

func captureStagedRemuxCompletion(t *testing.T, mediaRoot string, paths []struct {
	kind domain.ExternalArtifactKind
	path string
	data []byte
}) *domain.RemuxCompletion {
	t.Helper()

	scope := &domain.HistoryScope{
		Root:      mediaRoot,
		MediaRoot: mediaRoot,
	}
	for _, p := range paths {
		require.NoError(t, os.MkdirAll(filepath.Dir(p.path), 0o750))
		require.NoError(t, os.WriteFile(p.path, p.data, 0o600))
		scope.Paths = append(scope.Paths, domain.HistoryPath{Path: p.path, Kind: p.kind})
	}

	evidence, err := historyfs.New().Capture(t.Context(), scope)
	require.NoError(t, err)

	files := make([]domain.HistoryFactFile, 0, len(evidence.Items))
	for i := range evidence.Items {
		item := &evidence.Items[i]
		require.Equal(t, domain.HistoryPathPresent, item.State)
		files = append(files, domain.HistoryFactFile{
			Kind:     item.Kind,
			Path:     item.Path,
			Identity: item.Identity,
		})
	}

	return &domain.RemuxCompletion{
		ID:          "stage-check-1",
		TorrentHash: "h-stage",
		Tag:         "zamazano",
		Fact: domain.EnrichmentFact{
			Files: files,
			Scopes: []domain.HistoryScope{{
				Root:      mediaRoot,
				MediaRoot: mediaRoot,
			}},
		},
	}
}

func TestRemuxStageCheckerAdapter_ClassifiesMKVPosterAndExtra(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	validMKV := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02, 0x03, 0x04}

	t.Run("ok when MKV, poster, and extra match identity and EBML header", func(t *testing.T) {
		t.Parallel()

		mediaRoot := t.TempDir()
		targetDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
		epPath := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		posterPath := filepath.Join(targetDir, "poster.jpg")
		extraPath := filepath.Join(targetDir, "extras", "NCOP.mkv")

		completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
			kind domain.ExternalArtifactKind
			path string
			data []byte
		}{
			{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV},
			{kind: domain.ArtifactRemuxPoster, path: posterPath, data: []byte("jpeg-bytes")},
			{kind: domain.ArtifactRemuxExtra, path: extraPath, data: []byte("non-ebml-extra-allowed")},
		})

		checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
		outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
		require.NoError(t, err)
		require.Equal(t, animeprocessing.RemuxStageCheckOK, outcome)
		require.Empty(t, reason)
	})

	t.Run("missing_or_corrupted for MKV missing, corrupted EBML, identity mismatch, and symlink", func(t *testing.T) {
		t.Parallel()

		t.Run("missing MKV", func(t *testing.T) {
			mediaRoot := t.TempDir()
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV}})
			require.NoError(t, os.Remove(epPath))

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
			require.Contains(t, reason, epPath)
		})

		t.Run("corrupted MKV header caught by MKVChecker even when identity matches", func(t *testing.T) {
			mediaRoot := t.TempDir()
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: []byte("not-a-valid-ebml")}})

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
			require.Contains(t, reason, epPath)
		})

		t.Run("substituted MKV identity mismatch", func(t *testing.T) {
			mediaRoot := t.TempDir()
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV}})
			require.NoError(t, os.WriteFile(epPath, append(validMKV, 0x99), 0o600))

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, _, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
		})

		t.Run("symlinked MKV rejected by historyfs", func(t *testing.T) {
			mediaRoot := t.TempDir()
			outside := filepath.Join(t.TempDir(), "outside.mkv")
			require.NoError(t, os.WriteFile(outside, validMKV, 0o600))
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV}})
			require.NoError(t, os.Remove(epPath))
			require.NoError(t, os.Symlink(outside, epPath))

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, _, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
		})
	})

	t.Run("missing_or_corrupted for poster and extra missing, substituted, or symlinked", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name string
			kind domain.ExternalArtifactKind
			rel  string
		}{
			{name: "poster", kind: domain.ArtifactRemuxPoster, rel: "poster.jpg"},
			{name: "extra", kind: domain.ArtifactRemuxExtra, rel: filepath.Join("extras", "NCOP.mkv")},
		} {
			t.Run(tc.name+" missing", func(t *testing.T) {
				mediaRoot := t.TempDir()
				epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
				assetPath := filepath.Join(mediaRoot, "Show", "S01", tc.rel)
				completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
					kind domain.ExternalArtifactKind
					path string
					data []byte
				}{
					{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV},
					{kind: tc.kind, path: assetPath, data: []byte("asset-v1")},
				})
				require.NoError(t, os.Remove(assetPath))

				checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
				outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
				require.NoError(t, err)
				require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
				require.Contains(t, reason, assetPath)
			})

			t.Run(tc.name+" substituted", func(t *testing.T) {
				mediaRoot := t.TempDir()
				epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
				assetPath := filepath.Join(mediaRoot, "Show", "S01", tc.rel)
				completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
					kind domain.ExternalArtifactKind
					path string
					data []byte
				}{
					{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV},
					{kind: tc.kind, path: assetPath, data: []byte("asset-v1")},
				})
				require.NoError(t, os.WriteFile(assetPath, []byte("asset-replaced-longer"), 0o600))

				checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
				outcome, _, err := checker.CheckStagedArtifacts(ctx, completion)
				require.NoError(t, err)
				require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
			})

			t.Run(tc.name+" symlinked", func(t *testing.T) {
				mediaRoot := t.TempDir()
				outside := filepath.Join(t.TempDir(), "outside-asset")
				require.NoError(t, os.WriteFile(outside, []byte("asset-v1"), 0o600))
				epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
				assetPath := filepath.Join(mediaRoot, "Show", "S01", tc.rel)
				completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
					kind domain.ExternalArtifactKind
					path string
					data []byte
				}{
					{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV},
					{kind: tc.kind, path: assetPath, data: []byte("asset-v1")},
				})
				require.NoError(t, os.Remove(assetPath))
				require.NoError(t, os.Symlink(outside, assetPath))

				checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
				outcome, _, err := checker.CheckStagedArtifacts(ctx, completion)
				require.NoError(t, err)
				require.Equal(t, animeprocessing.RemuxStageCheckMissingOrCorrupted, outcome)
			})
		}
	})

	t.Run("transient_error when media root unavailable or permission denied on MKV, poster, or extra", func(t *testing.T) {
		t.Parallel()

		t.Run("media root missing / offline", func(t *testing.T) {
			mediaRoot := filepath.Join(t.TempDir(), "offline-mount")
			require.NoError(t, os.MkdirAll(mediaRoot, 0o750))
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV}})
			require.NoError(t, os.RemoveAll(mediaRoot))

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckTransientError, outcome)
			require.NotEmpty(t, reason)
		})

		if runtime.GOOS == "windows" || os.Getuid() == 0 {
			return
		}

		t.Run("permission denied on MKV file read", func(t *testing.T) {
			mediaRoot := t.TempDir()
			epPath := filepath.Join(mediaRoot, "Show", "S01", "ep01.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV}})
			require.NoError(t, os.Chmod(epPath, 0o000))
			t.Cleanup(func() { _ = os.Chmod(epPath, 0o600) })

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckTransientError, outcome)
			require.Contains(t, reason, epPath)
		})

		t.Run("permission denied on poster parent dir", func(t *testing.T) {
			mediaRoot := t.TempDir()
			showDir := filepath.Join(mediaRoot, "Show", "S01")
			posterPath := filepath.Join(showDir, "poster.jpg")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{{kind: domain.ArtifactRemuxPoster, path: posterPath, data: []byte("poster")}})
			require.NoError(t, os.Chmod(showDir, 0o000))
			t.Cleanup(func() { _ = os.Chmod(showDir, 0o750) }) //nolint:gosec // restore dir permissions

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckTransientError, outcome)
			require.Contains(t, reason, posterPath)
		})

		t.Run("permission denied on extra dir", func(t *testing.T) {
			mediaRoot := t.TempDir()
			showDir := filepath.Join(mediaRoot, "Show", "S01")
			epPath := filepath.Join(showDir, "ep01.mkv")
			extrasDir := filepath.Join(showDir, "extras")
			extraPath := filepath.Join(extrasDir, "NCOP.mkv")
			completion := captureStagedRemuxCompletion(t, mediaRoot, []struct {
				kind domain.ExternalArtifactKind
				path string
				data []byte
			}{
				{kind: domain.ArtifactRemuxEpisode, path: epPath, data: validMKV},
				{kind: domain.ArtifactRemuxExtra, path: extraPath, data: []byte("extra")},
			})
			require.NoError(t, os.Chmod(extrasDir, 0o000))
			t.Cleanup(func() { _ = os.Chmod(extrasDir, 0o750) }) //nolint:gosec // restore dir permissions

			checker := newRemuxStageCheckerAdapter(historyfs.New(), remuxer.NewMKVChecker())
			outcome, reason, err := checker.CheckStagedArtifacts(ctx, completion)
			require.NoError(t, err)
			require.Equal(t, animeprocessing.RemuxStageCheckTransientError, outcome)
			require.Contains(t, reason, extraPath)
		})
	})
}
