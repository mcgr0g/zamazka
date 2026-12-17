package animeprocessing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type renameCall struct {
	hash    string
	oldPath string
	newPath string
}

type categoryCall struct {
	hash     string
	category string
}

type fakeTorrentClient struct {
	mu               sync.Mutex
	downloads        []TorrentDownload // последовательные ответы GetDownload (при len > 1 сдвигается)
	getDownloadErr   error
	categorySavePath map[string]string
	categoryErr      error
	renameErrAt      int // 1-based индекс вызова RenameFile, на котором вернуть ошибку
	renameErr        error
	setCategoryErr   error
	tagErr           error

	calls       []string
	renames     []renameCall
	categories  []categoryCall
	tagCalls    []string
	downloadIdx int
}

func (f *fakeTorrentClient) GetDownload(_ context.Context, hash string) (TorrentDownload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetDownload:"+hash)
	if f.getDownloadErr != nil {
		return TorrentDownload{}, f.getDownloadErr
	}
	if len(f.downloads) == 0 {
		return TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
	}
	idx := f.downloadIdx
	if idx >= len(f.downloads) {
		idx = len(f.downloads) - 1
	} else {
		f.downloadIdx++
	}
	return f.downloads[idx], nil
}

func (f *fakeTorrentClient) GetCategorySavePath(_ context.Context, category string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetCategorySavePath:"+category)
	if f.categoryErr != nil {
		return "", f.categoryErr
	}
	path, ok := f.categorySavePath[category]
	if !ok || strings.TrimSpace(path) == "" {
		return "", domain.ErrAnimeProcTargetCategoryNotSet
	}
	return path, nil
}

func (f *fakeTorrentClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "RenameFile:"+oldPath+"->"+newPath)
	f.renames = append(f.renames, renameCall{hash: hash, oldPath: oldPath, newPath: newPath})
	if f.renameErr != nil && (f.renameErrAt == 0 || len(f.renames) == f.renameErrAt) {
		return f.renameErr
	}
	return nil
}

func (f *fakeTorrentClient) SetCategory(_ context.Context, hash, category string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "SetCategory:"+category)
	f.categories = append(f.categories, categoryCall{hash: hash, category: category})
	if f.setCategoryErr != nil {
		return f.setCategoryErr
	}
	return nil
}

func (f *fakeTorrentClient) EnsureTagAndAssign(_ context.Context, hash, tag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "EnsureTagAndAssign:"+hash+":"+tag)
	f.tagCalls = append(f.tagCalls, tag)
	return f.tagErr
}

type fakeHistoryStore struct {
	mu               sync.Mutex
	anime            *domain.Anime
	getAnimeErr      error
	saveErr          error
	deleteRemuxErr   error
	replaceArtErr    error
	checkpoint       *domain.AnimeRemuxCheckpoint
	calls            []string
	savedAnime       []*domain.Anime
	deletedRemuxHash []string
	replacedArts     []domain.ExternalArtifact
	replacedType     domain.DownloadCategory
	replacedHash     string
}

func (f *fakeHistoryStore) GetAnimeByHash(_ context.Context, hash string) (*domain.Anime, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetAnimeByHash:"+hash)
	if f.getAnimeErr != nil {
		return nil, f.getAnimeErr
	}
	return f.anime, nil
}

func (f *fakeHistoryStore) SaveAnime(_ context.Context, anime *domain.Anime) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "SaveAnime:"+anime.TorrentHash)
	if f.saveErr != nil {
		return f.saveErr
	}
	copied := *anime
	copied.VoiceGroups = append([]string(nil), anime.VoiceGroups...)
	copied.SubtitleGroups = append([]string(nil), anime.SubtitleGroups...)
	copied.DetectedParts = append([]string(nil), anime.DetectedParts...)
	f.savedAnime = append(f.savedAnime, &copied)
	f.anime = &copied
	return nil
}

func (f *fakeHistoryStore) UpdateAnimeProcessingStatus(_ context.Context, hash, status, _ string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpdateAnimeProcessingStatus:"+hash+":"+status)
	return nil
}

func (f *fakeHistoryStore) GetIncompleteRemux(_ context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetIncompleteRemux:"+hash)
	return f.checkpoint, nil
}

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт HistoryStore
func (f *fakeHistoryStore) UpsertRemuxEpisode(_ context.Context, hash string, _ domain.AnimeCompletedEpisodeRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpsertRemuxEpisode:"+hash)
	return nil
}

func (f *fakeHistoryStore) DeleteRemuxEpisodes(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "DeleteRemuxEpisodes:"+hash)
	if f.deleteRemuxErr != nil {
		return f.deleteRemuxErr
	}
	f.deletedRemuxHash = append(f.deletedRemuxHash, hash)
	return nil
}

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт HistoryStore
func (f *fakeHistoryStore) UpsertExternalArtifact(_ context.Context, artifact domain.ExternalArtifact) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpsertExternalArtifact:"+artifact.FilePath)
	return nil
}

func (f *fakeHistoryStore) ReplaceExternalArtifacts(_ context.Context, contentType domain.DownloadCategory, hash string, artifacts []domain.ExternalArtifact) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ReplaceExternalArtifacts:"+hash)
	if f.replaceArtErr != nil {
		return f.replaceArtErr
	}
	f.replacedType = contentType
	f.replacedHash = hash
	f.replacedArts = append([]domain.ExternalArtifact(nil), artifacts...)
	return nil
}

func (f *fakeHistoryStore) RecoverStaleAnimeProcessing(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "RecoverStaleAnimeProcessing")
	return 0, nil
}

type fakeRemuxRunner struct{}

func (*fakeRemuxRunner) CheckAvailable() error { return nil }

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт RemuxRunner
func (*fakeRemuxRunner) RemuxEpisode(_ context.Context, _ RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
	return RemuxEpisodeOutput{}, nil
}

type fakeArtifactChecker struct{}

func (*fakeArtifactChecker) CheckMKV(_ context.Context, _ string, _ int64) (domain.RemuxFileStatus, error) {
	return domain.RemuxFileMissing, nil
}

type fakeDiskSpaceChecker struct{}

func (*fakeDiskSpaceChecker) CheckTargetSpace(_ context.Context, _ string, _, _ uint64) error {
	return nil
}

func newTestService(torrents TorrentClient, history HistoryStore, opts Options) *Service {
	svc := NewService(
		context.Background(),
		torrents,
		history,
		&fakeRemuxRunner{},
		&fakeArtifactChecker{},
		&fakeDiskSpaceChecker{},
		opts,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	svc.moveWaitTimeout = 80 * time.Millisecond
	svc.movePollInterval = 5 * time.Millisecond
	return svc
}

func sampleFlatPlan() domain.AnimeEnrichmentPlan {
	return domain.AnimeEnrichmentPlan{
		TorrentHash:            "h-frieren",
		Title:                  "Frieren",
		SeasonCode:             "S01",
		DefaultStrategy:        domain.StrategyFlatRename,
		MatchedPattern:         "%* S%s ep.%e%*",
		PosterFile:             "Frieren TV-1/a/poster.jpg",
		ExtraFiles:             []string{"Frieren TV-1/OP/intro.mkv", "Frieren TV-1/ED/intro.mkv"},
		FontFiles:              []string{"Frieren TV-1/Fonts/font1.ttf", "Frieren TV-1/Fonts/sub/font2.otf"},
		SelectedVoiceGroups:    []string{"anilibria"},
		SelectedSubtitleGroups: []string{"Crunchyroll"},
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   0,
				EpisodeCode:     "E00",
				VideoSourcePath: "Frieren TV-1/Specials/Frieren SP00.mkv",
				BaseTargetName:  "Frieren - S01E00",
				RemuxTargetName: "Frieren - S01E00.mkv",
				FlatVideoTarget: "Frieren - S01E00.mkv",
			},
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv",
				BaseTargetName:  "Frieren - S01E01",
				RemuxTargetName: "Frieren - S01E01.mkv",
				FlatVideoTarget: "Frieren - S01E01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{
						Kind:           domain.AnimeTrackKindAudio,
						Group:          "anilibria",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka",
						FlatTargetName: "Frieren - S01E01.ru.anilibria.mka",
					},
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Crunchyroll",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass",
						FlatTargetName: "Frieren - S01E01.ru.Crunchyroll.ass",
					},
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Crunchyroll",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass",
						FlatTargetName: "Frieren - S01E01.ru.Crunchyroll.ass",
					},
				},
			},
		},
		SkippedFiles: []string{
			"Frieren TV-1/RUS Sound/[SHIZA]/ep01.mka",
			"Frieren TV-1/Frieren S1 ep.01 (10bit).mkv",
			"Frieren TV-1/Extras/rejected_trailer.mkv",
		},
	}
}

func TestPathsHelpers(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Fate stay night", sanitizePathComponent("Fate/stay\\night"))
	require.Equal(t, "Title Test", sanitizePathComponent("Title: *?\"<>| Test.. "))
	require.Equal(t, "", sanitizePathComponent(".."))
	require.Equal(t, "", sanitizePathComponent("/\\"))

	require.Equal(t, "Season 01", seasonFolderName("S01"))
	require.Equal(t, "Season 12", seasonFolderName("S12"))
	require.Equal(t, "Season 00", seasonFolderName("S00"))

	mediaRoot := string(filepath.Separator) + "media"
	targetDir, err := buildRemuxTargetDir(filepath.Join(mediaRoot, "anime"), "Fate/stay\\night", "S02")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(mediaRoot, "anime", "Fate stay night", "Season 02"), targetDir)

	require.Equal(t, "Frieren TV-1", computeCommonRoot([]string{
		"Frieren TV-1/01.mkv",
		"Frieren TV-1\\Subs\\01.ass",
	}))
	require.Equal(t, "", computeCommonRoot([]string{
		"01.mkv",
		"Subs/01.ass",
	}))
	require.Equal(t, "", computeCommonRoot([]string{
		"DirA/01.mkv",
		"DirB/02.mkv",
	}))

	dlRoot := string(filepath.Separator) + "downloads"
	srcDir := filepath.Join(dlRoot, "ani-raw", "Frieren")
	require.ErrorIs(t, validateDistinctTargetDir(srcDir, srcDir), domain.ErrAnimeProcTargetOverlapsSource)
	require.ErrorIs(t, validateDistinctTargetDir(srcDir, filepath.Join(srcDir, "Season 01")), domain.ErrAnimeProcTargetOverlapsSource)
	require.NoError(t, validateDistinctTargetDir(srcDir, filepath.Join(dlRoot, "ani-raw-library", "Frieren", "Season 01")))
}

func TestService_ProcessAnime_ValidationAndClientErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects missing mandatory plan fields before calling qBittorrent", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})

		cases := []struct {
			name   string
			mutate func(*domain.AnimeEnrichmentPlan)
		}{
			{name: "empty hash", mutate: func(p *domain.AnimeEnrichmentPlan) { p.TorrentHash = " " }},
			{name: "empty title", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Title = "" }},
			{name: "invalid sanitized title", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Title = "///" }},
			{name: "empty season code", mutate: func(p *domain.AnimeEnrichmentPlan) { p.SeasonCode = "" }},
			{name: "no episodes", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Episodes = nil }},
		}

		for _, tc := range cases {
			plan := sampleFlatPlan()
			tc.mutate(&plan)
			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
			require.Error(t, err, tc.name)
			require.Empty(t, qbit.calls, tc.name)
		}
	})

	t.Run("rejects invalid strategy with ErrAnimeProcInvalidStrategy", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.AnimeStrategy("unknown"),
		})
		require.ErrorIs(t, err, domain.ErrAnimeProcInvalidStrategy)
		require.Empty(t, qbit.calls)
	})

	t.Run("rejects nil torrent client", func(t *testing.T) {
		t.Parallel()

		svc := newTestService(nil, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
	})

	t.Run("propagates qBittorrent unavailable and download not found without mutations", func(t *testing.T) {
		t.Parallel()

		qbitUnavail := &fakeTorrentClient{getDownloadErr: domain.ErrAnimeProcQBittorrentUnavailable}
		history := &fakeHistoryStore{}
		svc := newTestService(qbitUnavail, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.Empty(t, history.calls)

		qbitMissing := &fakeTorrentClient{}
		svc2 := newTestService(qbitMissing, history, Options{EnrichedCategory: "ani-ready"})
		_, err = svc2.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcDownloadNotFound)
		require.Empty(t, history.calls)
	})

	t.Run("rejects empty download save path without mutations", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: "   "}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcSourcePathMissing)
		require.Empty(t, qbit.renames)
		require.Empty(t, history.calls)
	})

	t.Run("propagates qBittorrent error from GetCategorySavePath", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads:   []TorrentDownload{{Hash: "h-frieren", SavePath: "/dl/ani-raw"}},
			categoryErr: domain.ErrAnimeProcQBittorrentUnavailable,
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.Empty(t, qbit.renames)
		require.Empty(t, history.calls)
	})

	t.Run("rejects flat_rename when EnrichedCategory is not configured in normal mode", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: "/dl/ani-raw"}},
		}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
		require.Empty(t, qbit.renames)
	})
}

func TestService_ProcessAnime_DefaultStrategyFallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rawDir := t.TempDir()

	plan := sampleFlatPlan()
	plan.DefaultStrategy = ""
	plan.SelectedStrategy = ""

	qbit := &fakeTorrentClient{
		downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: rawDir, State: "uploading"}},
	}
	history := &fakeHistoryStore{}
	svc := newTestService(qbit, history, Options{
		EnrichedCategory: "ani-ready",
		DefaultStrategy:  domain.StrategyFlatRename,
	})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:   plan,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, domain.StrategyFlatRename, res.Strategy)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
}

func TestService_ProcessAnime_FlatRenameDryRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rawDir := filepath.Join(t.TempDir(), "ani-raw")
	readyDir := filepath.Join(t.TempDir(), "ani-ready")
	require.NoError(t, os.MkdirAll(rawDir, 0o750))
	require.NoError(t, os.MkdirAll(readyDir, 0o750))

	plan := sampleFlatPlan()
	qbit := &fakeTorrentClient{
		downloads: []TorrentDownload{{
			Hash:     "h-frieren",
			SavePath: rawDir,
			AutoTMM:  true,
			State:    "uploading",
		}},
		categorySavePath: map[string]string{
			"ani-ready": readyDir,
		},
	}
	history := &fakeHistoryStore{}
	svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:     plan,
		Strategy: domain.StrategyFlatRename,
		DryRun:   true,
	})
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
	require.Equal(t, domain.StrategyFlatRename, res.Strategy)
	require.Equal(t, rawDir, res.SourcePath)
	require.Equal(t, filepath.Join(readyDir, "Frieren TV-1"), res.TargetPath)
	require.Equal(t, "ani-ready", res.TargetCategory)

	// Никаких мутаций qBittorrent, ФС и БД.
	require.Empty(t, qbit.renames)
	require.Empty(t, qbit.categories)
	require.Empty(t, qbit.tagCalls)
	require.Empty(t, history.calls)

	_, statErr := os.Stat(filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
	_, statRawErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
	require.ErrorIs(t, statRawErr, os.ErrNotExist)

	// Проверяем плановые операции: эпизоды, дорожки (с дедупликацией), постер, extra (с дедупликацией) и .ignore.
	expectedOps := []domain.AnimePlannedFileOp{
		{Kind: "episode", SourcePath: "Frieren TV-1/Specials/Frieren SP00.mkv", TargetPath: "Frieren TV-1/Frieren - S01E00.mkv"},
		{Kind: "episode", SourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv", TargetPath: "Frieren TV-1/Frieren - S01E01.mkv"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.anilibria.mka", Language: "ru", Group: "anilibria"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll.ass", Language: "ru", Group: "Crunchyroll"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll (2).ass", Language: "ru", Group: "Crunchyroll"},
		{Kind: "poster", SourcePath: "Frieren TV-1/a/poster.jpg", TargetPath: "Frieren TV-1/poster.jpg"},
		{Kind: "extra", SourcePath: "Frieren TV-1/OP/intro.mkv", TargetPath: "Frieren TV-1/extras/intro.mkv"},
		{Kind: "extra", SourcePath: "Frieren TV-1/ED/intro.mkv", TargetPath: "Frieren TV-1/extras/intro (2).mkv"},
		{Kind: "ignore", TargetPath: filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore")},
		{Kind: "ignore", TargetPath: filepath.Join(readyDir, "Frieren TV-1", "RUS Sound", ".ignore")},
	}
	require.Equal(t, expectedOps, res.Operations)
}

func TestService_ProcessAnime_FlatRenameExecutionAndIgnoreIsolation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("renames episodes, tracks, poster, extras, creates ignore only in non-selected subdirs and saves history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))

		plan := sampleFlatPlan()
		// Добавим постер уже на нужном месте во втором эпизоде? Нет, добавим уже переименованный эпизод через отдельный кейс,
		// а здесь проверим полный цикл.
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{
				Hash:     "h-frieren",
				SavePath: saveDir,
				AutoTMM:  false,
				State:    "uploading",
			}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     plan,
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.False(t, res.DryRun)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, filepath.Join(saveDir, "Frieren TV-1"), res.TargetPath)
		require.Equal(t, "ani-ready", res.TargetCategory)

		// Проверяем переименования (невыбранные файлы из SkippedFiles не переименовываются).
		require.Equal(t, []renameCall{
			{hash: "h-frieren", oldPath: "Frieren TV-1/Specials/Frieren SP00.mkv", newPath: "Frieren TV-1/Frieren - S01E00.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/Frieren S1 ep.01.mkv", newPath: "Frieren TV-1/Frieren - S01E01.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka", newPath: "Frieren TV-1/Frieren - S01E01.ru.anilibria.mka"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass", newPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll.ass"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass", newPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll (2).ass"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/a/poster.jpg", newPath: "Frieren TV-1/poster.jpg"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/OP/intro.mkv", newPath: "Frieren TV-1/extras/intro.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/ED/intro.mkv", newPath: "Frieren TV-1/extras/intro (2).mkv"},
		}, qbit.renames)

		require.Equal(t, []categoryCall{{hash: "h-frieren", category: "ani-ready"}}, qbit.categories)
		require.Empty(t, qbit.tagCalls)

		// .ignore создан только в Fonts и RUS Sound; корень и extras/Extras не затронуты.
		fontsIgnore := filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore")
		rusSoundIgnore := filepath.Join(saveDir, "Frieren TV-1", "RUS Sound", ".ignore")
		require.FileExists(t, fontsIgnore)
		require.FileExists(t, rusSoundIgnore)

		_, rootIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", ".ignore"))
		require.ErrorIs(t, rootIgnoreErr, os.ErrNotExist)
		_, saveRootIgnoreErr := os.Stat(filepath.Join(saveDir, ".ignore"))
		require.ErrorIs(t, saveRootIgnoreErr, os.ErrNotExist)
		_, extrasIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Extras", ".ignore"))
		require.ErrorIs(t, extrasIgnoreErr, os.ErrNotExist)
		_, lowerExtrasIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "extras", ".ignore"))
		require.ErrorIs(t, lowerExtrasIgnoreErr, os.ErrNotExist)

		// История и реестр артефактов обновлены корректно.
		require.Len(t, history.savedAnime, 1)
		saved := history.savedAnime[0]
		require.NotEmpty(t, saved.ID)
		require.Equal(t, "h-frieren", saved.TorrentHash)
		require.Equal(t, "Frieren", saved.Title)
		require.Equal(t, 1, saved.Season)
		require.Equal(t, string(domain.StrategyFlatRename), saved.Strategy)
		require.Equal(t, string(domain.StatusCompleted), saved.ProcessingStatus)
		require.True(t, saved.Applied)
		require.Equal(t, saveDir, saved.SavePath)
		require.Equal(t, []string{"anilibria"}, saved.VoiceGroups)
		require.Equal(t, []string{"Crunchyroll"}, saved.SubtitleGroups)
		require.Equal(t, "%* S%s ep.%e%*", saved.CustomPattern)

		var restoredPlan domain.AnimeEnrichmentPlan
		require.NoError(t, json.Unmarshal([]byte(saved.PlanJSON), &restoredPlan))
		require.Equal(t, "h-frieren", restoredPlan.TorrentHash)
		require.Len(t, restoredPlan.Episodes, 2)

		require.Equal(t, []string{"h-frieren"}, history.deletedRemuxHash)
		require.Equal(t, domain.CategoryAnime, history.replacedType)
		require.Equal(t, "h-frieren", history.replacedHash)
		require.Equal(t, []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "h-frieren", Kind: domain.ArtifactIgnoreFile, FilePath: fontsIgnore},
			{ContentType: domain.CategoryAnime, TorrentHash: "h-frieren", Kind: domain.ArtifactIgnoreFile, FilePath: rusSoundIgnore},
		}, history.replacedArts)
	})

	t.Run("works without commonRoot and skips redundant RenameFile when already at target", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "flat-root")
		require.NoError(t, os.MkdirAll(saveDir, 0o750))

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-no-root",
			Title:           "Bocchi",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyFlatRename,
			PosterFile:      "poster.jpg",
			FontFiles:       []string{"Fonts/font.ttf"},
			SkippedFiles:    []string{"skipped_at_root.mkv", "extras/ignored.txt"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Bocchi - S01E01.mkv",
					BaseTargetName:  "Bocchi - S01E01",
					FlatVideoTarget: "Bocchi - S01E01.mkv",
				},
			},
		}

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-no-root", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, saveDir, res.TargetPath)
		require.Empty(t, qbit.renames) // оба файла уже на целевых путях
		require.FileExists(t, filepath.Join(saveDir, "Fonts", ".ignore"))
		_, rootErr := os.Stat(filepath.Join(saveDir, ".ignore"))
		require.ErrorIs(t, rootErr, os.ErrNotExist)
		_, extrasErr := os.Stat(filepath.Join(saveDir, "extras", ".ignore"))
		require.ErrorIs(t, extrasErr, os.ErrNotExist)
	})
}

func TestService_ProcessAnime_FlatRenameAutoTMMMoveWait(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("waits for qBittorrent move before creating ignore files in finalSavePath", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		require.NoError(t, os.MkdirAll(rawDir, 0o750))
		require.NoError(t, os.MkdirAll(readyDir, 0o750))

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "uploading"},
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "moving"},
				{Hash: "h-frieren", SavePath: readyDir, AutoTMM: true, State: "uploading"},
			},
			categorySavePath: map[string]string{
				"ani-ready": readyDir,
			},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, filepath.Join(readyDir, "Frieren TV-1"), res.TargetPath)

		// .ignore создан только в конечном каталоге readyDir, а не в ani-raw.
		require.FileExists(t, filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
		_, rawIgnoreErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, rawIgnoreErr, os.ErrNotExist)
		require.Equal(t, readyDir, history.savedAnime[0].SavePath)
	})

	t.Run("returns error and skips ignore and history when AutoTMM move times out", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "uploading"},
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "moving"},
			},
			categorySavePath: map[string]string{
				"ani-ready": readyDir,
			},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.moveWaitTimeout = 25 * time.Millisecond
		svc.movePollInterval = 5 * time.Millisecond

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.Error(t, err)
		require.Empty(t, history.savedAnime)
		_, rawIgnoreErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, rawIgnoreErr, os.ErrNotExist)
		_, readyIgnoreErr := os.Stat(filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, readyIgnoreErr, os.ErrNotExist)
	})
}

func TestService_ProcessAnime_FlatRenameFailuresPreventSuccess(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("stops immediately on RenameFile error without SetCategory, ignore files, or completed history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		qbit := &fakeTorrentClient{
			downloads:   []TorrentDownload{{Hash: "h-frieren", SavePath: saveDir, State: "uploading"}},
			renameErrAt: 2,
			renameErr:   errors.New("rename failed"),
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.Error(t, err)
		require.Len(t, qbit.renames, 2)
		require.Empty(t, qbit.categories)
		require.Empty(t, history.savedAnime)
		_, ignoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, ignoreErr, os.ErrNotExist)
	})

	t.Run("stops on SetCategory error without ignore files or completed history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		qbit := &fakeTorrentClient{
			downloads:      []TorrentDownload{{Hash: "h-frieren", SavePath: saveDir, State: "uploading"}},
			setCategoryErr: errors.New("set category failed"),
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.Error(t, err)
		require.NotEmpty(t, qbit.renames)
		require.Len(t, qbit.categories, 1)
		require.Empty(t, history.savedAnime)
		_, ignoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, ignoreErr, os.ErrNotExist)
	})
}
