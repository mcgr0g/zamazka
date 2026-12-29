package animeanalysis

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type fakeTorrentReader struct {
	download         TorrentDownload
	files            []TorrentFile
	categorySavePath map[string]string
	downloadErr      error
	filesErr         error
	categoryErr      error
	calls            []string
}

func (f *fakeTorrentReader) GetDownload(_ context.Context, hash string) (TorrentDownload, error) {
	f.calls = append(f.calls, "GetDownload:"+hash)
	if f.downloadErr != nil {
		return TorrentDownload{}, f.downloadErr
	}
	return f.download, nil
}

func (f *fakeTorrentReader) GetFiles(_ context.Context, hash string) ([]TorrentFile, error) {
	f.calls = append(f.calls, "GetFiles:"+hash)
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files, nil
}

func (f *fakeTorrentReader) GetCategorySavePath(_ context.Context, category string) (string, error) {
	f.calls = append(f.calls, "GetCategorySavePath:"+category)
	if f.categoryErr != nil {
		return "", f.categoryErr
	}
	if p, ok := f.categorySavePath[category]; ok {
		return p, nil
	}
	return "", domain.ErrAnalysisTargetCategoryNotSet
}

type fakeHistoryReader struct {
	checkpoint   *domain.AnimeRemuxCheckpoint
	staged       *domain.RemuxCompletion
	stageErr     error
	artifacts    []domain.ExternalArtifact
	artifactsErr error
	err          error
	calls        []string
}

func (f *fakeHistoryReader) GetIncompleteRemux(_ context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error) {
	f.calls = append(f.calls, "GetIncompleteRemux:"+hash)
	if f.err != nil {
		return nil, f.err
	}
	return f.checkpoint, nil
}

func (f *fakeHistoryReader) GetRemuxFinalization(_ context.Context, hash string) (*domain.RemuxCompletion, error) {
	f.calls = append(f.calls, "GetRemuxFinalization:"+hash)
	if f.stageErr != nil {
		return nil, f.stageErr
	}
	return f.staged, nil
}

func (f *fakeHistoryReader) ListExternalArtifacts(_ context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error) {
	f.calls = append(f.calls, "ListExternalArtifacts:"+string(contentType)+":"+hash)
	if f.artifactsErr != nil {
		return nil, f.artifactsErr
	}
	return f.artifacts, nil
}

type fakeArtifactChecker struct {
	dirErrs  map[string]error
	statuses map[string]domain.RemuxFileStatus
	errs     map[string]error
	calls    []string
}

func (f *fakeArtifactChecker) CheckDir(_ context.Context, path string) error {
	f.calls = append(f.calls, "CheckDir:"+path)
	if err := f.dirErrs[path]; err != nil {
		return err
	}
	return nil
}

func (f *fakeArtifactChecker) CheckMKV(_ context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error) {
	f.calls = append(f.calls, "CheckMKV:"+path)
	if err := f.errs[path]; err != nil {
		return "", err
	}
	if st, ok := f.statuses[path]; ok {
		return st, nil
	}
	_ = expectedSize
	return domain.RemuxFileMissing, nil
}

func testAnimeParser() *mediaparse.AnimeParser {
	return mediaparse.NewAnimeParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Многопапочный релиз с внешними дорожками",
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* S%s ep.%e%*",
			},
			{
				Name:        "Сизон пак с группой",
				FilePattern: "[%g] %t - S%sE%e%*",
			},
		},
		mediaparse.MediaExtensions{
			Video:     []string{".mkv", ".mp4", ".avi"},
			Audio:     []string{".mka", ".aac", ".flac"},
			Subtitles: []string{".ass", ".srt", ".vtt"},
		},
		mediaparse.DefaultAnimeExtrasRules(),
	)
}

func newTestService(torrents TorrentReader, opts Options) *Service {
	return NewService(torrents, nil, nil, testAnimeParser(), opts, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestService_AnalyzeAnime_ConnectionAndNotFoundErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil torrent reader returns ErrAnalysisQBittorrentUnavailable without plan", func(t *testing.T) {
		t.Parallel()

		svc := newTestService(nil, Options{})
		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "hash-nil"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})

	t.Run("reader unavailable error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisQBittorrentUnavailable}
		svc := newTestService(reader, Options{})
		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "hash-down"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
		require.Equal(t, []string{"GetDownload:hash-down"}, reader.calls)
	})

	t.Run("download not found error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisDownloadNotFound}
		svc := newTestService(reader, Options{})
		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "missing"})
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.Nil(t, res.Plan)
	})

	t.Run("files fetch error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-files-err", Name: "Show TV-1", Progress: 1},
			filesErr: domain.ErrAnalysisQBittorrentUnavailable,
		}
		svc := newTestService(reader, Options{})
		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-files-err"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
		require.Equal(t, []string{"GetDownload:h-files-err", "GetFiles:h-files-err"}, reader.calls)
	})
}

func TestService_AnalyzeAnime_ThreeStatesGroupsAndMediaClassification(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("clean success with deterministic group ordering, coverage, extra, poster and fonts", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-clean",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Size:     15000,
				Progress: 1,
				State:    "uploading",
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 4000},
				{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000},
				{Name: "Frieren TV-1/Frieren S1 ep.03.mkv", Size: 4000},
				{Name: "Frieren TV-1/Frieren S1 ep.01 creditless OP.mkv", Size: 500},
				{Name: "Frieren TV-1/Bonus/PV01.mp4", Size: 300},
				{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.02.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.03.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.02.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.03.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01 creditless OP.mka", Size: 50},
				{Name: "Frieren TV-1/RUS Subs/[Crunchyroll]/Frieren S1 ep.01.ass", Size: 20},
				{Name: "Frieren TV-1/RUS Subs/[Crunchyroll]/Frieren S1 ep.02.ass", Size: 20},
				{Name: "Frieren TV-1/RUS Subs/[Crunchyroll]/Frieren S1 ep.03.ass", Size: 20},
				{Name: "Frieren TV-1/ENG Subs/[Cafesubs]/Frieren S1 ep.01.eng.ass", Size: 20},
				{Name: "Frieren TV-1/ENG Subs/[Cafesubs]/Frieren S1 ep.02.eng.ass", Size: 20},
				{Name: "Frieren TV-1/ENG Subs/[Cafesubs]/Frieren S1 ep.03.eng.ass", Size: 20},
				{Name: "Frieren TV-1/z/Poster.PNG", Size: 30},
				{Name: "Frieren TV-1/a/poster.jpg", Size: 30},
				{Name: "Frieren TV-1/Fonts/z_font.otf", Size: 40},
				{Name: "Frieren TV-1/Fonts/a_font.ttf", Size: 40},
				{Name: "Frieren TV-1/readme.txt", Size: 10},
			},
		}
		history := &fakeHistoryReader{}
		checker := &fakeArtifactChecker{}
		svc := NewService(reader, history, checker, testAnimeParser(), Options{DefaultStrategy: domain.StrategyRemux}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-clean"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.Equal(t, "h-clean", res.TorrentHash)
		require.Equal(t, "Frieren TV-1", res.TorrentName)
		require.Equal(t, "ani-raw", res.Category)
		require.Equal(t, int64(15000), res.TotalSize)
		require.Equal(t, len(reader.files), res.TotalFiles)
		require.False(t, res.IsIncomplete)
		require.Equal(t, domain.StrategyRemux, res.DefaultStrategy)
		require.Equal(t, "Frieren", res.Title)
		require.Equal(t, "1", res.Season)
		require.Equal(t, "S01", res.SeasonCode)
		require.Equal(t, "Многопапочный релиз с внешними дорожками", res.MatchedStrategyName)
		require.Equal(t, "%* S%s ep.%e%*", res.MatchedPattern)
		require.Equal(t, "%* S%s ep.%e%*", res.EditablePattern)
		require.Empty(t, res.Warnings)
		require.Empty(t, res.Conflicts)
		require.Empty(t, res.MissingEpisodes)
		require.Empty(t, res.UnmatchedTracks)
		require.Empty(t, res.UnrecognizedMedia)

		// Poster, extra, fonts, non-media.
		require.Equal(t, "Frieren TV-1/a/poster.jpg", res.PosterFile)
		require.Len(t, res.ExtraFiles, 3)
		require.Len(t, res.FontFiles, 2)
		require.Equal(t, "Frieren TV-1/Fonts/a_font.ttf", res.FontFiles[0].Path)
		require.Equal(t, "Frieren TV-1/Fonts/z_font.otf", res.FontFiles[1].Path)
		require.Len(t, res.IgnoredNonMediaFiles, 2) // z/Poster.PNG + readme.txt
		require.Len(t, res.AllFiles, len(reader.files))

		// Deterministic case-insensitive ordering of groups and full coverage.
		require.Len(t, res.VoiceGroups, 2)
		require.Equal(t, domain.AnimeGroupSummary{
			Kind:          domain.AnimeTrackKindAudio,
			Name:          "anilibria",
			Enabled:       true,
			Order:         1,
			CoverageCount: 3,
			TotalEpisodes: 3,
		}, res.VoiceGroups[0])
		require.Equal(t, domain.AnimeGroupSummary{
			Kind:          domain.AnimeTrackKindAudio,
			Name:          "SHIZA Project",
			Enabled:       true,
			Order:         2,
			CoverageCount: 3,
			TotalEpisodes: 3,
		}, res.VoiceGroups[1])

		require.Len(t, res.SubtitleGroups, 2)
		require.Equal(t, "Cafesubs", res.SubtitleGroups[0].Name)
		require.Equal(t, 1, res.SubtitleGroups[0].Order)
		require.True(t, res.SubtitleGroups[0].Enabled)
		require.Equal(t, 3, res.SubtitleGroups[0].CoverageCount)
		require.Equal(t, 3, res.SubtitleGroups[0].TotalEpisodes)
		require.Empty(t, res.SubtitleGroups[0].MissingEpisodeNumbers)
		require.Equal(t, "Crunchyroll", res.SubtitleGroups[1].Name)
		require.Equal(t, 2, res.SubtitleGroups[1].Order)

		// Episode groups sorted ascending, no conflicts.
		require.Len(t, res.EpisodeGroups, 3)
		require.Empty(t, res.ConflictGroups)
		require.Equal(t, 1, res.EpisodeGroups[0].EpisodeNumber)
		require.Equal(t, "E01", res.EpisodeGroups[0].EpisodeCode)
		require.Equal(t, "Frieren - S01E01.mkv", res.EpisodeGroups[0].TargetName)
		require.False(t, res.EpisodeGroups[0].HasConflict)

		// Enrichment plan checks.
		require.NotNil(t, res.Plan)
		require.Empty(t, res.PlanUnavailableReason)
		require.False(t, res.Plan.PartialAssembly)
		require.Equal(t, domain.StrategyRemux, res.Plan.DefaultStrategy)
		require.Equal(t, "Frieren - S01E01.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Frieren - S01E03.mkv", res.Plan.LastTargetName)
		require.Equal(t, "Frieren - S01E01.mkv ... Frieren - S01E03.mkv", res.Plan.RangeSummary)
		require.Equal(t, []string{"anilibria", "SHIZA Project"}, res.Plan.SelectedVoiceGroups)
		require.Equal(t, []string{"Cafesubs", "Crunchyroll"}, res.Plan.SelectedSubtitleGroups)
		require.Equal(t, "Frieren TV-1/a/poster.jpg", res.Plan.PosterFile)
		require.Len(t, res.Plan.ExtraFiles, 3)
		require.Len(t, res.Plan.FontFiles, 2)
		require.Len(t, res.Plan.Episodes, 3)
		require.Empty(t, res.Plan.SkippedFiles)

		ep1 := res.Plan.Episodes[0]
		require.Equal(t, "Frieren - S01E01", ep1.BaseTargetName)
		require.Equal(t, "Frieren - S01E01.mkv", ep1.RemuxTargetName)
		require.Equal(t, "Frieren - S01E01.mkv", ep1.FlatVideoTarget)
		require.Len(t, ep1.Tracks, 4)
		require.Equal(t, "anilibria", ep1.Tracks[0].Group)
		require.Equal(t, "Frieren - S01E01.ru.anilibria.mka", ep1.Tracks[0].FlatTargetName)
		require.Equal(t, "SHIZA Project", ep1.Tracks[1].Group)
		require.Equal(t, "Cafesubs", ep1.Tracks[2].Group)
		require.Equal(t, "en", ep1.Tracks[2].Language)
		require.Equal(t, "Frieren - S01E01.en.Cafesubs.ass", ep1.Tracks[2].FlatTargetName)
		require.Equal(t, "Crunchyroll", ep1.Tracks[3].Group)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsBuild, ep1.RemuxStatus)
		require.False(t, ep1.ReuseReady)

		// Strictly read-only calls.
		require.Equal(t, []string{"GetDownload:h-clean", "GetFiles:h-clean"}, reader.calls)
		require.Empty(t, checker.calls)
	})

	t.Run("incomplete download adds non-blocking warning without failing success", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-inc",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 0.65,
				State:    "downloading",
			},
			files: []TorrentFile{
				{Name: "[SubsPlease] Frieren - S01E13.mp4", Size: 2000},
				{Name: "[SubsPlease] Frieren - S01E14.mp4", Size: 2000},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-inc"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.True(t, res.IsIncomplete)
		require.NotEmpty(t, res.Warnings)
		require.Empty(t, res.MissingEpisodes)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Frieren - S01E13.mp4", res.Plan.FirstTargetName)
		require.Equal(t, "Frieren - S01E14.mp4", res.Plan.LastTargetName)
	})

	t.Run("unrecognized falls back to first strategy pattern with nil plan and sample file", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-unrec",
				Name:     "Mystery Anime",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Mystery Anime/raw/ep_first_unparsed.mkv", Size: 3000},
				{Name: "Mystery Anime/RUS Sound/[Team]/track_01.mka", Size: 200},
				{Name: "Mystery Anime/notes.txt", Size: 15},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-unrec"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateUnrecognized, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.Empty(t, res.MatchedPattern)
		require.Equal(t, "%* S%s ep.%e%*", res.EditablePattern)
		require.Equal(t, "Mystery Anime/raw/ep_first_unparsed.mkv", res.SampleFile)
		require.NotEmpty(t, res.Warnings)
		require.Len(t, res.UnrecognizedMedia, 2)
		require.Len(t, res.IgnoredNonMediaFiles, 1)
		require.Len(t, res.AllFiles, 3)
	})

	t.Run("no video files transitions to unrecognized without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-no-video",
				Name:     "Audio Only",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "RUS Sound/[Team]/Show S1 ep.01.mka", Size: 200},
				{Name: "poster.png", Size: 20},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-no-video"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateUnrecognized, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.NotEmpty(t, res.Warnings)
		require.Equal(t, "poster.png", res.PosterFile)
		require.Equal(t, "RUS Sound/[Team]/Show S1 ep.01.mka", res.SampleFile)
	})
}

func TestService_AnalyzeAnime_ConflictsCoverageContinuityAndDroppedElements(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("distinguishes plan-preserving conflicts (gaps, video conflicts, incomplete coverage) from dropped elements", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-opm",
				Name:     "One Punch Man TV-2",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "One Punch Man S2 ep.01 creditless OP ver.[BDRemux].mkv", Size: 500},
				{Name: "One Punch Man S2 ep.01[BDRemux].mkv", Size: 3000},
				{Name: "One Punch Man S2 ep.01[WEBRip].mkv", Size: 1800},
				{Name: "One Punch Man S2 ep.02[BDRemux].a.mkv", Size: 2500},
				{Name: "One Punch Man S2 ep.02[BDRemux].b.mkv", Size: 2500},
				{Name: "One Punch Man S2 ep.04[BDRemux].mkv", Size: 2900},
				{Name: "One Punch Man random_unparsed.mkv", Size: 1000},
				{Name: "RUS Sound/[AniPlague]/One Punch Man S2 ep.01[BDRemux].AniPlague.mka", Size: 100},
				{Name: "RUS Sound/[AniPlague]/One Punch Man S2 ep.02[BDRemux].AniPlague.mka", Size: 100},
				{Name: "RUS Sound/[SHIZA Project]/One Punch Man S2 ep.01[BDRemux].SHIZA Project.mka", Size: 100},
				{Name: "RUS Sound/[SHIZA Project]/One Punch Man S2 ep.02[BDRemux].SHIZA Project.mka", Size: 100},
				{Name: "RUS Sound/[SHIZA Project]/One Punch Man S2 ep.04[BDRemux].SHIZA Project.mka", Size: 100},
				{Name: "RUS Sound/[SHIZA Project]/One Punch Man S2 ep.05[BDRemux].SHIZA Project.mka", Size: 100},
				{Name: "RUS Subs/[Cafesubs]/One Punch Man S2 ep.01[BDRemux].Cafesubs.ass", Size: 20},
				{Name: "RUS Subs/[Cafesubs]/One Punch Man S2 ep.02[BDRemux].Cafesubs.ass", Size: 20},
				{Name: "RUS Subs/[Cafesubs]/One Punch Man S2 ep.04[BDRemux].Cafesubs.ass", Size: 20},
				{Name: "RUS Subs/[Cafesubs]/broken_track_name.ass", Size: 20},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-opm"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Equal(t, "One Punch Man", res.Title)
		require.Equal(t, "2", res.Season)
		require.Equal(t, "S02", res.SeasonCode)
		require.Equal(t, []int{3}, res.MissingEpisodes)
		require.NotEmpty(t, res.SampleFile)

		// Video conflict preselection: largest size for ep.01, lexicographically first for tie in ep.02.
		require.Len(t, res.EpisodeGroups, 3)
		require.Len(t, res.ConflictGroups, 2)
		require.Equal(t, "One Punch Man S2 ep.01[BDRemux].mkv", res.EpisodeGroups[0].SelectedMain)
		require.Equal(t, domain.AnimeVideoRoleMain, res.EpisodeGroups[0].VideoRoles["One Punch Man S2 ep.01[BDRemux].mkv"])
		require.Equal(t, domain.AnimeVideoRoleSkip, res.EpisodeGroups[0].VideoRoles["One Punch Man S2 ep.01[WEBRip].mkv"])
		require.Equal(t, "One Punch Man S2 ep.02[BDRemux].a.mkv", res.EpisodeGroups[1].SelectedMain)
		require.Equal(t, domain.AnimeVideoRoleSkip, res.EpisodeGroups[1].VideoRoles["One Punch Man S2 ep.02[BDRemux].b.mkv"])

		// Dropped elements separated cleanly.
		require.Len(t, res.UnmatchedTracks, 1)
		require.Equal(t, "RUS Sound/[SHIZA Project]/One Punch Man S2 ep.05[BDRemux].SHIZA Project.mka", res.UnmatchedTracks[0].Path)
		require.Equal(t, domain.AnimeFileRoleUnmatchedTrack, res.UnmatchedTracks[0].Role)

		require.Len(t, res.UnrecognizedMedia, 2)
		require.Equal(t, domain.AnimeFileRoleUnrecognized, res.UnrecognizedMedia[0].Role)

		// Group coverage and unmatched counts.
		require.Len(t, res.VoiceGroups, 2)
		require.Equal(t, "AniPlague", res.VoiceGroups[0].Name)
		require.Equal(t, 2, res.VoiceGroups[0].CoverageCount)
		require.Equal(t, 3, res.VoiceGroups[0].TotalEpisodes)
		require.Equal(t, []int{4}, res.VoiceGroups[0].MissingEpisodeNumbers)
		require.Equal(t, 0, res.VoiceGroups[0].UnmatchedTrackCount)

		require.Equal(t, "SHIZA Project", res.VoiceGroups[1].Name)
		require.Equal(t, 3, res.VoiceGroups[1].CoverageCount)
		require.Equal(t, 3, res.VoiceGroups[1].TotalEpisodes)
		require.Empty(t, res.VoiceGroups[1].MissingEpisodeNumbers)
		require.Equal(t, 1, res.VoiceGroups[1].UnmatchedTrackCount)

		require.Len(t, res.SubtitleGroups, 1)
		require.Equal(t, "Cafesubs", res.SubtitleGroups[0].Name)
		require.Equal(t, 3, res.SubtitleGroups[0].CoverageCount)

		require.NotEmpty(t, res.Conflicts)
		require.NotEmpty(t, res.Warnings)

		// Partial plan is still generated with valid episodes and skipped files.
		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Equal(t, []int{3}, res.Plan.MissingEpisodes)
		require.Equal(t, "One Punch Man - S02E01.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "One Punch Man - S02E04.mkv", res.Plan.LastTargetName)
		require.ElementsMatch(t, []string{
			"One Punch Man S2 ep.01[WEBRip].mkv",
			"One Punch Man S2 ep.02[BDRemux].b.mkv",
			"RUS Sound/[SHIZA Project]/One Punch Man S2 ep.05[BDRemux].SHIZA Project.mka",
			"One Punch Man random_unparsed.mkv",
			"RUS Subs/[Cafesubs]/broken_track_name.ass",
		}, res.Plan.SkippedFiles)
	})

	t.Run("mixed seasons switches to conflicts without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-mixed",
				Name:     "Mixed Seasons",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "[Sub] Show - S01E01.mkv", Size: 2000},
				{Name: "[Sub] Show - S02E02.mkv", Size: 2000},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-mixed"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.NotEmpty(t, res.Conflicts)
		require.Equal(t, "[Sub] Show - S01E01.mkv", res.SampleFile)
		require.Equal(t, "[%g] %t - S%sE%e%*", res.EditablePattern)
	})

	t.Run("missing title or season blocks plan with PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		parser := mediaparse.NewAnimeParser(
			[]mediaparse.ParseStrategy{
				{Name: "EpOnly", FilePattern: "Episode %e.%*"},
			},
			mediaparse.MediaExtensions{Video: []string{".mkv"}},
			mediaparse.DefaultAnimeExtrasRules(),
		)
		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-missing-meta",
				Name:     "No Meta",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Episode 01.mkv", Size: 2000},
			},
		}
		svc := NewService(reader, nil, nil, parser, Options{}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-missing-meta"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.NotEmpty(t, res.Conflicts)
	})

	t.Run("case-insensitive tie-break preserves deterministic group order", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-case",
				Name:     "Show TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Show TV-1/Show S1 ep.01.mkv", Size: 2000},
				{Name: "Show TV-1/RUS Sound/[team]/Show S1 ep.01.mka", Size: 100},
				{Name: "Show TV-1/RUS Sound/[Team]/Show S1 ep.01.mka", Size: 100},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-case"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.Len(t, res.VoiceGroups, 2)
		require.Equal(t, "Team", res.VoiceGroups[0].Name)
		require.Equal(t, 1, res.VoiceGroups[0].Order)
		require.Equal(t, "team", res.VoiceGroups[1].Name)
		require.Equal(t, 2, res.VoiceGroups[1].Order)
	})

	t.Run("first matching strategy is used strictly for tracks and unrecognized tracks stay in conflicts", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-strategy",
				Name:     "Fallback Release",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "[SubsPlease] Frieren - S01E01 (1080p).mkv", Size: 3000},
				{Name: "RUS Subs/[SubsPlease]/[SubsPlease] Frieren - S01E01.ass", Size: 20},
				{Name: "RUS Sound/[Alt]/Frieren S1 ep.01.mka", Size: 100},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-strategy"})
		require.NoError(t, err)
		require.Equal(t, "Сизон пак с группой", res.MatchedStrategyName)
		require.Equal(t, "[%g] %t - S%sE%e%*", res.MatchedPattern)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Len(t, res.UnrecognizedMedia, 1)
		require.Equal(t, "RUS Sound/[Alt]/Frieren S1 ep.01.mka", res.UnrecognizedMedia[0].Path)
		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Equal(t, "Frieren - S01E01.mkv", res.Plan.FirstTargetName)
	})

	t.Run("unformattable target names leave plan nil with PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		parser := mediaparse.NewAnimeParser(
			[]mediaparse.ParseStrategy{
				{Name: "SlashTitle", FilePattern: "%t S%s ep.%e%*"},
			},
			mediaparse.MediaExtensions{Video: []string{".mkv"}},
			mediaparse.DefaultAnimeExtrasRules(),
		)
		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-bad-title",
				Name:     "Bad Title",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "--- S1 ep.01.mkv", Size: 2000},
			},
		}
		svc := NewService(reader, nil, nil, parser, Options{}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-bad-title"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
	})
}

func TestService_AnalyzeAnime_ValidationErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("manual recalculation with empty or whitespace pattern returns ErrAnalysisEmptyPattern before network calls", func(t *testing.T) {
		t.Parallel()

		for _, pattern := range []string{"", "   \t\n "} {
			reader := &fakeTorrentReader{
				download: TorrentDownload{Hash: "h1", Name: "Show TV-1", Progress: 1},
			}
			history := &fakeHistoryReader{}
			svc := NewService(reader, history, nil, testAnimeParser(), Options{}, nil)

			res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
				TorrentHash:     "h1",
				ManualSubmitted: true,
				Pattern:         pattern,
				Title:           "Show",
				Season:          "1",
			})
			require.ErrorIs(t, err, domain.ErrAnalysisEmptyPattern)
			require.Nil(t, res.Plan)
			require.Empty(t, reader.calls)
			require.Empty(t, history.calls)
		}
	})

	t.Run("multiple main videos selected for an episode returns ErrAnalysisMultipleMainVideos before network calls", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h1", Name: "Show TV-1", Progress: 1},
		}
		history := &fakeHistoryReader{}
		svc := NewService(reader, history, nil, testAnimeParser(), Options{}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h1",
			EpisodeSelections: []domain.AnimeEpisodeSelection{
				{
					EpisodeNumber: 1,
					Videos: []domain.AnimeVideoSelection{
						{Path: "Show S1 ep.01.a.mkv", Role: domain.AnimeVideoRoleMain},
						{Path: "Show S1 ep.01.b.mkv", Role: domain.AnimeVideoRoleMain},
					},
				},
			},
		})
		require.ErrorIs(t, err, domain.ErrAnalysisMultipleMainVideos)
		require.Nil(t, res.Plan)
		require.Empty(t, reader.calls)
		require.Empty(t, history.calls)
	})
}

func TestService_AnalyzeAnime_EpisodeConflictResolutionAndPartialAssembly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("supports main, extra, and skip roles in conflict episodes and updates ExtraFiles and SkippedFiles", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-roles",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.01 720p.mkv", Size: 1000},
				{Name: "Frieren TV-1/Frieren S1 ep.01 alt.mkv", Size: 2500},
				{Name: "Frieren TV-1/Frieren S1 ep.01 recut.mkv", Size: 2000},
				{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 3000},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.02.mka", Size: 100},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyRemux})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h-roles",
			EpisodeSelections: []domain.AnimeEpisodeSelection{
				{
					EpisodeNumber: 1,
					Videos: []domain.AnimeVideoSelection{
						{Path: "Frieren TV-1/Frieren S1 ep.01 720p.mkv", Role: domain.AnimeVideoRoleMain},
						{Path: "Frieren TV-1/Frieren S1 ep.01 alt.mkv", Role: domain.AnimeVideoRoleExtra},
						{Path: "Frieren TV-1/Frieren S1 ep.01 recut.mkv", Role: domain.AnimeVideoRoleSkip},
					},
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Len(t, res.AllFiles, len(reader.files))

		g1 := res.EpisodeGroups[0]
		require.Equal(t, "Frieren TV-1/Frieren S1 ep.01 720p.mkv", g1.SelectedMain)
		require.Equal(t, domain.AnimeVideoRoleMain, g1.VideoRoles["Frieren TV-1/Frieren S1 ep.01 720p.mkv"])
		require.Equal(t, domain.AnimeVideoRoleExtra, g1.VideoRoles["Frieren TV-1/Frieren S1 ep.01 alt.mkv"])
		require.Equal(t, domain.AnimeVideoRoleSkip, g1.VideoRoles["Frieren TV-1/Frieren S1 ep.01 recut.mkv"])

		require.Len(t, res.ExtraFiles, 1)
		require.Equal(t, "Frieren TV-1/Frieren S1 ep.01 alt.mkv", res.ExtraFiles[0].Path)
		require.Equal(t, domain.AnimeFileRoleExtra, res.ExtraFiles[0].Role)

		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Len(t, res.Plan.Episodes, 2)
		require.Equal(t, "Frieren TV-1/Frieren S1 ep.01 720p.mkv", res.Plan.Episodes[0].VideoSourcePath)
		require.Equal(t, []string{"Frieren TV-1/Frieren S1 ep.01 alt.mkv"}, res.Plan.ExtraFiles)
		require.Equal(t, []string{"Frieren TV-1/Frieren S1 ep.01 recut.mkv"}, res.Plan.SkippedFiles)
	})

	t.Run("moving all videos of an episode to extra or skip moves its tracks to UnmatchedTracks and builds partial plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-skip-ep",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.01 a.mkv", Size: 1000},
				{Name: "Frieren TV-1/Frieren S1 ep.01 b.mkv", Size: 2000},
				{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 2500},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.02.mka", Size: 100},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h-skip-ep",
			EpisodeSelections: []domain.AnimeEpisodeSelection{
				{
					EpisodeNumber: 1,
					Videos: []domain.AnimeVideoSelection{
						{Path: "Frieren TV-1/Frieren S1 ep.01 a.mkv", Role: domain.AnimeVideoRoleExtra},
						{Path: "Frieren TV-1/Frieren S1 ep.01 b.mkv", Role: domain.AnimeVideoRoleSkip},
					},
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Empty(t, res.EpisodeGroups[0].SelectedMain)
		require.Empty(t, res.EpisodeGroups[0].TargetName)
		require.Len(t, res.UnmatchedTracks, 1)
		require.Equal(t, "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", res.UnmatchedTracks[0].Path)
		require.Len(t, res.ExtraFiles, 1)
		require.Equal(t, "Frieren TV-1/Frieren S1 ep.01 a.mkv", res.ExtraFiles[0].Path)

		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Len(t, res.Plan.Episodes, 1)
		require.Equal(t, 2, res.Plan.Episodes[0].EpisodeNumber)
		require.Equal(t, "Frieren - S01E02.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Frieren - S01E02.mkv", res.Plan.LastTargetName)
		require.Equal(t, []string{"Frieren TV-1/Frieren S1 ep.01 a.mkv"}, res.Plan.ExtraFiles)
		require.ElementsMatch(t, []string{
			"Frieren TV-1/Frieren S1 ep.01 b.mkv",
			"Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka",
		}, res.Plan.SkippedFiles)
	})

	t.Run("skipping all episodes blocks plan with PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-skip-all",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.01 a.mkv", Size: 1000},
				{Name: "Frieren TV-1/Frieren S1 ep.01 b.mkv", Size: 2000},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h-skip-all",
			EpisodeSelections: []domain.AnimeEpisodeSelection{
				{
					EpisodeNumber: 1,
					Videos: []domain.AnimeVideoSelection{
						{Path: "Frieren TV-1/Frieren S1 ep.01 a.mkv", Role: domain.AnimeVideoRoleSkip},
						{Path: "Frieren TV-1/Frieren S1 ep.01 b.mkv", Role: domain.AnimeVideoRoleSkip},
					},
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
	})
}

func TestService_AnalyzeAnime_GroupPreferences(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("reorders voice and subtitle groups by Order and disables incomplete group to achieve clean success", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-groups",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000},
				{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 4000},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.02.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[Zeta]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Sound/[Zeta]/Frieren S1 ep.02.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Subs/[Alpha]/Frieren S1 ep.01.ass", Size: 20},
				{Name: "Frieren TV-1/RUS Subs/[Alpha]/Frieren S1 ep.02.ass", Size: 20},
				{Name: "Frieren TV-1/RUS Subs/[Beta]/Frieren S1 ep.01.ass", Size: 20},
				{Name: "Frieren TV-1/RUS Subs/[Beta]/Frieren S1 ep.02.ass", Size: 20},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyRemux})

		// Disable incomplete "anilibria", promote "Zeta" ahead of "SHIZA Project", and swap "Beta" ahead of "Alpha".
		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h-groups",
			VoiceGroups: []domain.AnimeGroupPreference{
				{Name: "Zeta", Enabled: true, Order: 1},
				{Name: "SHIZA Project", Enabled: true, Order: 2},
				{Name: "anilibria", Enabled: false, Order: 3},
			},
			SubtitleGroups: []domain.AnimeGroupPreference{
				{Name: "Beta", Enabled: true, Order: 1},
				{Name: "Alpha", Enabled: true, Order: 2},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.Empty(t, res.Conflicts)

		require.Len(t, res.VoiceGroups, 3)
		require.Equal(t, "Zeta", res.VoiceGroups[0].Name)
		require.True(t, res.VoiceGroups[0].Enabled)
		require.Equal(t, 1, res.VoiceGroups[0].Order)
		require.Equal(t, "SHIZA Project", res.VoiceGroups[1].Name)
		require.Equal(t, 2, res.VoiceGroups[1].Order)
		require.Equal(t, "anilibria", res.VoiceGroups[2].Name)
		require.False(t, res.VoiceGroups[2].Enabled)
		require.Equal(t, 3, res.VoiceGroups[2].Order)

		require.NotNil(t, res.Plan)
		require.False(t, res.Plan.PartialAssembly)
		require.Equal(t, []string{"Zeta", "SHIZA Project"}, res.Plan.SelectedVoiceGroups)
		require.Equal(t, []string{"Beta", "Alpha"}, res.Plan.SelectedSubtitleGroups)
		require.Equal(t, []string{"Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka"}, res.Plan.SkippedFiles)

		ep1Tracks := res.Plan.Episodes[0].Tracks
		require.Len(t, ep1Tracks, 4)
		require.Equal(t, "Zeta", ep1Tracks[0].Group)
		require.Equal(t, "SHIZA Project", ep1Tracks[1].Group)
		require.Equal(t, "Beta", ep1Tracks[2].Group)
		require.Equal(t, "Alpha", ep1Tracks[3].Group)
	})
}

func TestService_AnalyzeAnime_ManualRecalculation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("manual pattern, title, and season override extracted values without mutating parser", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-manual",
				Name:     "Custom Release",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Ep_01_1080p.mkv", Size: 4000},
				{Name: "Ep_02_1080p.mkv", Size: 4000},
				{Name: "RUS Sound/[anilibria]/Ep_01_1080p.mka", Size: 100},
				{Name: "RUS Sound/[anilibria]/Ep_02_1080p.mka", Size: 100},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyRemux})

		initial, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-manual"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateUnrecognized, initial.State)
		require.Nil(t, initial.Plan)

		recalc, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "h-manual",
			ManualSubmitted: true,
			Pattern:         "Ep_%e_%*",
			Title:           "Frieren",
			Season:          "1",
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, recalc.State)
		require.Equal(t, "Frieren", recalc.Title)
		require.Equal(t, "1", recalc.Season)
		require.Equal(t, "S01", recalc.SeasonCode)
		require.Equal(t, "Ep_%e_%*", recalc.EditablePattern)
		require.NotNil(t, recalc.Plan)
		require.Equal(t, "Frieren - S01E01.mkv", recalc.Plan.FirstTargetName)
		require.Equal(t, "Frieren - S01E02.mkv", recalc.Plan.LastTargetName)
		require.Equal(t, "Ep_%e_%*", recalc.Plan.MatchedPattern)
		require.Len(t, recalc.VoiceGroups, 1)
		require.Equal(t, "anilibria", recalc.VoiceGroups[0].Name)

		// Subsequent initial call must not retain the temporary manual pattern.
		after, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-manual"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateUnrecognized, after.State)
	})

	t.Run("manual season resolves mixed seasons conflict and manual without title/season blocks plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-mixed-manual",
				Name:     "Mixed Seasons",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "[Sub] Show - S01E01.mkv", Size: 2000},
				{Name: "[Sub] Show - S02E02.mkv", Size: 2000},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		resolved, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "h-mixed-manual",
			ManualSubmitted: true,
			Pattern:         "[%g] %t - S%sE%e%*",
			Title:           "Custom Show",
			Season:          "3",
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, resolved.State)
		require.NotNil(t, resolved.Plan)
		require.Equal(t, "Custom Show - S03E01.mkv", resolved.Plan.FirstTargetName)
		require.Equal(t, "Custom Show - S03E02.mkv", resolved.Plan.LastTargetName)

		// Pattern without %t and empty Title blocks plan with PlanUnavailableReason.
		blocked, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "h-mixed-manual",
			ManualSubmitted: true,
			Pattern:         "[%g] Show - S%sE%e%*",
			Title:           "",
			Season:          "3",
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, blocked.State)
		require.Nil(t, blocked.Plan)
		require.NotEmpty(t, blocked.PlanUnavailableReason)
	})

	t.Run("failed manual recalculation missing %e stays unrecognized with preserved inputs and warning", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-missing-e",
				Name:     "Unknown Show",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Episode 01.mkv", Size: 2000},
			},
		}
		svc := newTestService(reader, Options{})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "h-missing-e",
			ManualSubmitted: true,
			Pattern:         "  %t.%*  ",
			Title:           "  My Anime  ",
			Season:          " 2 ",
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateUnrecognized, res.State)
		require.Equal(t, "%t.%*", res.EditablePattern)
		require.Equal(t, "My Anime", res.Title)
		require.Equal(t, "2", res.Season)
		require.Equal(t, "S02", res.SeasonCode)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.Contains(t, res.Warnings, "Паттерн аниме должен содержать плейсхолдер номера серии %e.")
	})
}

func TestService_AnalyzeAnime_RemuxReuseVerification(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	baseFiles := []TorrentFile{
		{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000},
		{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 4000},
		{Name: "Frieren TV-1/Frieren S1 ep.03.mkv", Size: 4000},
		{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.02.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.03.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.02.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.03.mka", Size: 100},
		{Name: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass", Size: 20},
		{Name: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.02.ass", Size: 20},
		{Name: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.03.ass", Size: 20},
		{Name: "Frieren TV-1/Fonts/font_b.ttf", Size: 40},
		{Name: "Frieren TV-1/Fonts/font_a.ttf", Size: 40},
	}

	t.Run("history read error adds non-blocking warning without failing analysis", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-hist-err", Name: "Frieren TV-1", Progress: 1},
			files:    baseFiles,
		}
		history := &fakeHistoryReader{err: errors.New("sqlite busy")}
		checker := &fakeArtifactChecker{}
		svc := NewService(reader, history, checker, testAnimeParser(), Options{DefaultStrategy: domain.StrategyRemux}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-hist-err"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.NotNil(t, res.Plan)
		require.False(t, res.HasIncompleteRemuxHistory)
		require.Equal(t, 0, res.ReusableEpisodesCount)
		require.Equal(t, 3, res.BuildEpisodesCount)
		require.NotEmpty(t, res.Warnings)
		require.Empty(t, checker.calls)
	})

	t.Run("marks intact matching episodes reuse_ready, corrupted/missing needs_rebuild, and unbuilt needs_build", func(t *testing.T) {
		t.Parallel()

		mediaRoot := filepath.Join(string(filepath.Separator)+"media", "anime")
		targetDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
		reader := &fakeTorrentReader{
			download:         TorrentDownload{Hash: "h-reuse", Name: "Frieren TV-1", Progress: 1},
			files:            baseFiles,
			categorySavePath: map[string]string{"ani-ready": mediaRoot},
		}

		fonts := []string{"Frieren TV-1/Fonts/font_a.ttf", "Frieren TV-1/Fonts/font_b.ttf"}
		ep1FP := domain.BuildEpisodeFingerprint(
			"Frieren - S01E01.mkv",
			"Frieren TV-1/Frieren S1 ep.01.mkv",
			[]domain.AnimeEpisodeTrackPlan{
				{Kind: domain.AnimeTrackKindAudio, Group: "anilibria", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA Project", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindSubtitles, Group: "Cafesubs", Language: "ru", SourcePath: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass"},
			},
			fonts,
		)
		ep2FP := domain.BuildEpisodeFingerprint(
			"Frieren - S01E02.mkv",
			"Frieren TV-1/Frieren S1 ep.02.mkv",
			[]domain.AnimeEpisodeTrackPlan{
				{Kind: domain.AnimeTrackKindAudio, Group: "anilibria", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.02.mka"},
				{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA Project", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.02.mka"},
				{Kind: domain.AnimeTrackKindSubtitles, Group: "Cafesubs", Language: "ru", SourcePath: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.02.ass"},
			},
			fonts,
		)

		ep1Path := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		ep2FallbackPath := filepath.Join(targetDir, "Frieren - S01E02.mkv")

		history := &fakeHistoryReader{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-reuse",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       targetDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{
						EpisodeNumber:    1,
						TargetName:       "Frieren - S01E01.mkv",
						TargetFilePath:   ep1Path,
						VideoPath:        "Frieren TV-1/Frieren S1 ep.01.mkv",
						BuildFingerprint: ep1FP,
						FileSize:         5000,
					},
					{
						EpisodeNumber:    2,
						TargetName:       "Frieren - S01E02.mkv",
						TargetFilePath:   "", // falls back to filepath.Join(checkpoint.TargetPath, ep.RemuxTargetName)
						VideoPath:        "Frieren TV-1/Frieren S1 ep.02.mkv",
						BuildFingerprint: ep2FP,
						FileSize:         5000,
					},
				},
			},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				ep1Path:         domain.RemuxFileIntact,
				ep2FallbackPath: domain.RemuxFileCorrupted,
			},
		}
		svc := NewService(reader, history, checker, testAnimeParser(), Options{
			DefaultStrategy:  domain.StrategyRemux,
			EnrichedCategory: "ani-ready",
		}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-reuse"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.True(t, res.HasIncompleteRemuxHistory)
		require.Equal(t, 1, res.ReusableEpisodesCount)
		require.Equal(t, 2, res.BuildEpisodesCount)
		require.NotEmpty(t, res.Warnings) // E02 corrupted triggers rebuild warning
		require.Contains(t, checker.calls, "CheckDir:"+mediaRoot)

		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.HasIncompleteRemuxHistory)
		require.Equal(t, 1, res.Plan.ReusableEpisodesCount)
		require.Equal(t, 2, res.Plan.BuildEpisodesCount)

		ep1 := res.Plan.Episodes[0]
		require.True(t, ep1.ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusReuseReady, ep1.RemuxStatus)
		require.Equal(t, ep1Path, ep1.ExistingTargetPath)
		require.Equal(t, ep1FP, ep1.BuildFingerprint)

		ep2 := res.Plan.Episodes[1]
		require.False(t, ep2.ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsRebuild, ep2.RemuxStatus)
		require.Equal(t, ep2FallbackPath, ep2.ExistingTargetPath)

		ep3 := res.Plan.Episodes[2]
		require.False(t, ep3.ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsBuild, ep3.RemuxStatus)

		// Changing voice group order invalidates fingerprint -> E01 transitions from reuse_ready to needs_rebuild.
		reordered, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash: "h-reuse",
			VoiceGroups: []domain.AnimeGroupPreference{
				{Name: "SHIZA Project", Enabled: true, Order: 1},
				{Name: "anilibria", Enabled: true, Order: 2},
			},
		})
		require.NoError(t, err)
		require.True(t, reordered.HasIncompleteRemuxHistory)
		require.Equal(t, 0, reordered.ReusableEpisodesCount)
		require.Equal(t, 3, reordered.BuildEpisodesCount)
		require.False(t, reordered.Plan.Episodes[0].ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsRebuild, reordered.Plan.Episodes[0].RemuxStatus)
		require.NotEmpty(t, reordered.Warnings)
	})

	t.Run("category save path change invalidates reuse and resolves current target path", func(t *testing.T) {
		t.Parallel()

		oldRoot := filepath.Join(string(filepath.Separator)+"media", "anime-old")
		newRoot := filepath.Join(string(filepath.Separator)+"media", "anime-new")
		oldEP1 := filepath.Join(oldRoot, "Frieren", "Season 01", "Frieren - S01E01.mkv")
		newEP1 := filepath.Join(newRoot, "Frieren", "Season 01", "Frieren - S01E01.mkv")

		fonts := []string{"Frieren TV-1/Fonts/font_a.ttf", "Frieren TV-1/Fonts/font_b.ttf"}
		ep1FP := domain.BuildEpisodeFingerprint(
			"Frieren - S01E01.mkv",
			"Frieren TV-1/Frieren S1 ep.01.mkv",
			[]domain.AnimeEpisodeTrackPlan{
				{Kind: domain.AnimeTrackKindAudio, Group: "anilibria", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA Project", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindSubtitles, Group: "Cafesubs", Language: "ru", SourcePath: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass"},
			},
			fonts,
		)

		reader := &fakeTorrentReader{
			download:         TorrentDownload{Hash: "h-cat-moved", Name: "Frieren TV-1", Progress: 1},
			files:            baseFiles,
			categorySavePath: map[string]string{"ani-ready": newRoot},
		}
		history := &fakeHistoryReader{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-cat-moved",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       filepath.Join(oldRoot, "Frieren", "Season 01"),
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{
						EpisodeNumber:    1,
						TargetName:       "Frieren - S01E01.mkv",
						TargetFilePath:   oldEP1,
						VideoPath:        "Frieren TV-1/Frieren S1 ep.01.mkv",
						BuildFingerprint: ep1FP,
						FileSize:         5000,
					},
				},
			},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				oldEP1: domain.RemuxFileIntact,
				newEP1: domain.RemuxFileIntact, // must not reuse even if another file exists at new path
			},
		}
		svc := NewService(reader, history, checker, testAnimeParser(), Options{
			DefaultStrategy:  domain.StrategyRemux,
			EnrichedCategory: "ani-ready",
		}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-cat-moved"})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, 0, res.ReusableEpisodesCount)
		require.Equal(t, 3, res.BuildEpisodesCount)
		require.Equal(t, newEP1, res.Plan.Episodes[0].ExistingTargetPath)
		require.False(t, res.Plan.Episodes[0].ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsRebuild, res.Plan.Episodes[0].RemuxStatus)
		require.NotContains(t, checker.calls, "CheckMKV:"+oldEP1)
	})

	t.Run("unavailable target directory or category emits neutral warning without blocking plan or declaring files corrupted", func(t *testing.T) {
		t.Parallel()

		mediaRoot := filepath.Join(string(filepath.Separator)+"mnt", "nas-offline", "anime")
		ep1Path := filepath.Join(mediaRoot, "Frieren", "Season 01", "Frieren - S01E01.mkv")
		fonts := []string{"Frieren TV-1/Fonts/font_a.ttf", "Frieren TV-1/Fonts/font_b.ttf"}
		ep1FP := domain.BuildEpisodeFingerprint(
			"Frieren - S01E01.mkv",
			"Frieren TV-1/Frieren S1 ep.01.mkv",
			[]domain.AnimeEpisodeTrackPlan{
				{Kind: domain.AnimeTrackKindAudio, Group: "anilibria", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA Project", Language: "ru", SourcePath: "Frieren TV-1/RUS Sound/[SHIZA Project]/Frieren S1 ep.01.mka"},
				{Kind: domain.AnimeTrackKindSubtitles, Group: "Cafesubs", Language: "ru", SourcePath: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass"},
			},
			fonts,
		)

		history := &fakeHistoryReader{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-dir-down",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       filepath.Join(mediaRoot, "Frieren", "Season 01"),
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{
						EpisodeNumber:    1,
						TargetName:       "Frieren - S01E01.mkv",
						TargetFilePath:   ep1Path,
						VideoPath:        "Frieren TV-1/Frieren S1 ep.01.mkv",
						BuildFingerprint: ep1FP,
						FileSize:         5000,
					},
				},
			},
		}

		// Case 1: CheckDir returns permission/mount error.
		reader := &fakeTorrentReader{
			download:         TorrentDownload{Hash: "h-dir-down", Name: "Frieren TV-1", Progress: 1},
			files:            baseFiles,
			categorySavePath: map[string]string{"ani-ready": mediaRoot},
		}
		checker := &fakeArtifactChecker{
			dirErrs: map[string]error{mediaRoot: errors.New("permission denied")},
		}
		svc := NewService(reader, history, checker, testAnimeParser(), Options{
			DefaultStrategy:  domain.StrategyRemux,
			EnrichedCategory: "ani-ready",
		}, nil)

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-dir-down"})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeAnalysisStateSuccess, res.State)
		require.NotNil(t, res.Plan)
		require.Equal(t, 0, res.ReusableEpisodesCount)
		require.Equal(t, 3, res.BuildEpisodesCount)
		require.False(t, res.Plan.Episodes[0].ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsBuild, res.Plan.Episodes[0].RemuxStatus)
		require.Len(t, res.Warnings, 1)
		require.Contains(t, res.Warnings[0], "недоступен")
		require.NotContains(t, res.Warnings[0], "поврежд")
		require.NotContains(t, checker.calls, "CheckMKV:"+ep1Path)

		// Case 2: CheckMKV returns transient/permission error on specific episode file.
		checker2 := &fakeArtifactChecker{
			errs: map[string]error{ep1Path: errors.New("input/output error")},
		}
		svc2 := NewService(reader, history, checker2, testAnimeParser(), Options{
			DefaultStrategy:  domain.StrategyRemux,
			EnrichedCategory: "ani-ready",
		}, nil)
		res2, err := svc2.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-dir-down"})
		require.NoError(t, err)
		require.NotNil(t, res2.Plan)
		require.Equal(t, 0, res2.ReusableEpisodesCount)
		require.False(t, res2.Plan.Episodes[0].ReuseReady)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsBuild, res2.Plan.Episodes[0].RemuxStatus)
		require.Len(t, res2.Warnings, 1)
		require.Contains(t, res2.Warnings[0], "недоступен")
		require.NotContains(t, res2.Warnings[0], "поврежд")

		// Case 3: GetCategorySavePath fails (category not set / qBittorrent error).
		readerNoCat := &fakeTorrentReader{
			download:    TorrentDownload{Hash: "h-dir-down", Name: "Frieren TV-1", Progress: 1},
			files:       baseFiles,
			categoryErr: domain.ErrAnalysisTargetCategoryNotSet,
		}
		svc3 := NewService(readerNoCat, history, &fakeArtifactChecker{}, testAnimeParser(), Options{
			DefaultStrategy:  domain.StrategyRemux,
			EnrichedCategory: "ani-ready",
		}, nil)
		res3, err := svc3.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-dir-down"})
		require.NoError(t, err)
		require.NotNil(t, res3.Plan)
		require.Equal(t, 0, res3.ReusableEpisodesCount)
		require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsBuild, res3.Plan.Episodes[0].RemuxStatus)
		require.Len(t, res3.Warnings, 1)
		require.NotContains(t, res3.Warnings[0], "поврежд")
	})
}

func TestService_BuildAnimeSnapshot_ExcludesSecrets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("includes allowlisted rules, extras, groups, and files without qBittorrent secrets", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "deadbeef-anime",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Size:     8192,
				Progress: 0.75,
			},
			files: []TorrentFile{
				{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000},
				{Name: "Frieren TV-1/Frieren S1 ep.03.mkv", Size: 4000},
				{Name: "Frieren TV-1/Bonus/PV01.mp4", Size: 100},
				{Name: "Frieren TV-1/poster.jpg", Size: 20},
				{Name: "Frieren TV-1/Fonts/font.ttf", Size: 30},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 100},
				{Name: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass", Size: 20},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyRemux})
		fixedNow := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		svc.now = func() time.Time {
			return fixedNow
		}

		snap, err := svc.BuildAnimeSnapshot(ctx, domain.AnimeAnalysisRequest{TorrentHash: "deadbeef-anime"})
		require.NoError(t, err)
		require.Equal(t, domain.DiagnosticSnapshotSchemaVersion, snap.SchemaVersion)
		require.Equal(t, fixedNow, snap.GeneratedAt)
		require.Equal(t, "deadbeef-anime", snap.TorrentHash)
		require.Equal(t, "Frieren TV-1", snap.TorrentName)
		require.Equal(t, "ani-raw", snap.Category)
		require.Equal(t, domain.AnimeAnalysisStateConflicts, snap.State)
		require.Equal(t, "Frieren TV-1", snap.CommonRoot)
		require.Len(t, snap.Files, 6)
		for i := range snap.Files {
			require.NotEqual(t, domain.AnimeFileRoleFont, snap.Files[i].Role)
			require.NotContains(t, snap.Files[i].Path, "Frieren TV-1/")
		}
		require.Len(t, snap.Rules.Strategies, 2)
		require.Equal(t, []string{".mkv", ".mp4", ".avi"}, snap.Rules.Extensions.Video)
		require.NotEmpty(t, snap.Rules.Extras.Directories)
		require.NotEmpty(t, snap.Rules.Extras.Markers)
		require.NotEmpty(t, snap.Rules.Placeholders)
		require.NotEmpty(t, snap.Rules.PatternNotes)
		require.Equal(t, "%* S%s ep.%e%*", snap.Rules.ActivePattern)
		require.Equal(t, "%* S%s ep.%e%*", snap.Rules.MatchedPattern)
		require.Equal(t, "poster.jpg", snap.PosterFile)
		require.Equal(t, &domain.SnapshotFontsSummary{Count: 1, Directories: []string{"Fonts"}}, snap.Fonts)
		require.NotEmpty(t, snap.DirectorySamples)
		require.Equal(t, []int{2}, snap.MissingEpisodes)
		require.Len(t, snap.VoiceGroups, 1)
		require.Equal(t, "anilibria", snap.VoiceGroups[0].Name)
		require.Len(t, snap.SubtitleGroups, 1)
		require.Equal(t, "Cafesubs", snap.SubtitleGroups[0].Name)
		require.NotEmpty(t, snap.Warnings)
		require.NotEmpty(t, snap.Conflicts)

		raw, err := json.Marshal(snap)
		require.NoError(t, err)
		body := string(raw)
		rulesIdx := strings.Index(body, `"rules":`)
		samplesIdx := strings.Index(body, `"directory_samples":`)
		filesIdx := strings.Index(body, `"files":`)
		require.Greater(t, rulesIdx, 0)
		require.Greater(t, samplesIdx, rulesIdx)
		require.Greater(t, filesIdx, samplesIdx)
		require.Contains(t, body, `"Frieren S1 ep.01.mkv"`)
		require.Contains(t, body, "extras")
		require.Contains(t, body, "voice_groups")
		require.NotContains(t, body, "extra_files")
		require.NotContains(t, body, "font_files")
		require.NotContains(t, body, "password")
		require.NotContains(t, body, "username")
		require.NotContains(t, body, "address")
		require.NotContains(t, body, "cookie")
	})

	t.Run("propagates validation and reader errors", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			downloadErr: domain.ErrAnalysisDownloadNotFound,
		}
		svc := newTestService(reader, Options{})

		_, err := svc.BuildAnimeSnapshot(ctx, domain.AnimeAnalysisRequest{TorrentHash: "missing"})
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)

		_, err = svc.BuildAnimeSnapshot(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "empty-pat",
			ManualSubmitted: true,
			Pattern:         "   ",
		})
		require.ErrorIs(t, err, domain.ErrAnalysisEmptyPattern)
	})
}

func TestService_AnalyzeAnime_PopulatesPlanModeAndInputSnapshot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("auto mode builds versioned input snapshot across all classified files without side effects", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-anime-auto",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: `\Frieren TV-1\Fonts\font.ttf`, Size: 30},
				{Name: "Frieren TV-1/poster.jpg", Size: 20},
				{Name: "Frieren TV-1/Bonus/PV01.mp4", Size: 100},
				{Name: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass", Size: 25},
				{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 150},
				{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000},
				{Name: "Frieren TV-1/readme.txt", Size: 10},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyRemux})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-anime-auto"})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, []string{"GetDownload:h-anime-auto", "GetFiles:h-anime-auto"}, reader.calls)
		require.Equal(t, domain.ModeAuto, res.Plan.Mode)

		snap := res.Plan.Snapshot
		require.Equal(t, domain.InputSnapshotVersion, snap.Version)
		require.Equal(t, "h-anime-auto", snap.TorrentHash)
		require.NotEmpty(t, snap.ParserVersion)
		require.NotEmpty(t, snap.ConfigVersion)
		require.Len(t, snap.FilesFingerprint, 64)
		require.NoError(t, domain.ValidateInputSnapshot(&snap, "h-anime-auto"))
		require.Equal(t, []domain.InputSnapshotFile{
			{Path: "Frieren TV-1/Bonus/PV01.mp4", Size: 100, Kind: string(domain.AnimeFileRoleExtra)},
			{Path: "Frieren TV-1/Fonts/font.ttf", Size: 30, Kind: string(domain.AnimeFileRoleFont)},
			{Path: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 4000, Kind: string(domain.AnimeFileRoleMain)},
			{Path: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 150, Kind: string(domain.AnimeFileRoleAudio)},
			{Path: "Frieren TV-1/RUS Subs/[Cafesubs]/Frieren S1 ep.01.ass", Size: 25, Kind: string(domain.AnimeFileRoleSubtitles)},
			{Path: "Frieren TV-1/poster.jpg", Size: 20, Kind: string(domain.AnimeFileRolePoster)},
			{Path: "Frieren TV-1/readme.txt", Size: 10, Kind: string(domain.AnimeFileRoleIgnoredNonMedia)},
		}, snap.Files)
	})

	t.Run("manual mode sets ModeManual and ConfigVersion changes when parser rules change", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-anime-manual",
				Name:     "Frieren TV-1",
				Category: "ani-raw",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "[SubGroup] Frieren - S01E01.mkv", Size: 4000},
			},
		}
		svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

		res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
			TorrentHash:     "h-anime-manual",
			ManualSubmitted: true,
			Pattern:         "[%g] %t - S%sE%e",
			Title:           "Провожающая в последний путь Фрирен",
			Season:          "1",
		})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, domain.ModeManual, res.Plan.Mode)
		require.NoError(t, domain.ValidateInputSnapshot(&res.Plan.Snapshot, "h-anime-manual"))

		altParser := mediaparse.NewAnimeParser(
			[]mediaparse.ParseStrategy{
				{Name: "Alt", FilePattern: "[%g] %t - S%sE%e"},
			},
			mediaparse.MediaExtensions{
				Video: []string{".mkv"},
			},
			mediaparse.AnimeExtrasRules{
				Directories: []string{"specials"},
				Markers:     []string{"ncop"},
			},
		)
		svcAlt := NewService(reader, nil, nil, altParser, Options{DefaultStrategy: domain.StrategyFlatRename}, nil)
		resAlt, err := svcAlt.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-anime-manual"})
		require.NoError(t, err)
		require.NotNil(t, resAlt.Plan)
		require.NotEqual(t, res.Plan.Snapshot.ConfigVersion, resAlt.Plan.Snapshot.ConfigVersion)
	})
}

func TestAnalyzeAnime_NormalizesExtensionAndRejectsInvalidPathTitle(t *testing.T) {
	t.Parallel()

	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "h-ext",
			Name:     "Show TV-1",
			Category: "ani-raw",
			Progress: 1,
		},
		files: []TorrentFile{
			{Name: "Show TV-1/Show S1 ep.01.MKV", Size: 4000},
		},
	}
	svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

	res, err := svc.AnalyzeAnime(t.Context(), domain.AnimeAnalysisRequest{TorrentHash: "h-ext"})
	require.NoError(t, err)
	require.NotNil(t, res.Plan)
	require.Equal(t, "Show - S01E01.mkv", res.Plan.Episodes[0].FlatVideoTarget)

	badTitleRes, err := svc.AnalyzeAnime(t.Context(), domain.AnimeAnalysisRequest{
		TorrentHash:     "h-ext",
		ManualSubmitted: true,
		Pattern:         "%* S%s ep.%e%*",
		Title:           ":::",
		Season:          "1",
	})
	require.NoError(t, err)
	require.Nil(t, badTitleRes.Plan)
	require.NotEmpty(t, badTitleRes.PlanUnavailableReason)

	reZeroRes, err := svc.AnalyzeAnime(t.Context(), domain.AnimeAnalysisRequest{
		TorrentHash:     "h-ext",
		ManualSubmitted: true,
		Pattern:         "%* S%s ep.%e%*",
		Title:           "Re:Zero",
		Season:          "1",
	})
	require.NoError(t, err)
	require.NotNil(t, reZeroRes.Plan)
	require.Equal(t, "Re Zero - S01E01.mkv", reZeroRes.Plan.FirstTargetName)
	require.Equal(t, "Re Zero - S01E01.mkv", reZeroRes.Plan.Episodes[0].RemuxTargetName)
	require.Equal(t, "Re Zero - S01E01.mkv", reZeroRes.Plan.Episodes[0].FlatVideoTarget)
}

func TestAnalyzeAnime_RefinementPreservesStrategyContextAndModeAuto(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	parser := mediaparse.NewAnimeParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Папка задаёт название и сезон",
				FolderPattern: "%t S%s",
				FilePattern:   "ep.%e%*",
			},
		},
		mediaparse.MediaExtensions{
			Video:     []string{".mkv"},
			Audio:     []string{".mka"},
			Subtitles: []string{".ass"},
		},
		mediaparse.DefaultAnimeExtrasRules(),
	)

	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "h-folder-strategy",
			Name:     "Frieren S1",
			Category: "ani-raw",
			Progress: 1,
		},
		files: []TorrentFile{
			{Name: "Frieren S1/ep.01.mkv", Size: 5000},
			{Name: "Frieren S1/ep.01 alt.mkv", Size: 4000},
			{Name: "Frieren S1/RUS Sound/[AniLibria]/ep.01.mka", Size: 1000},
			{Name: "Frieren S1/RUS Sound/[SHIZA]/ep.01.mka", Size: 1000},
		},
	}
	svc := NewService(reader, &fakeHistoryReader{}, nil, parser, Options{DefaultStrategy: domain.StrategyRemux}, nil)

	initial, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-folder-strategy"})
	require.NoError(t, err)
	require.Equal(t, "Папка задаёт название и сезон", initial.MatchedStrategyName)
	require.Equal(t, "ep.%e%*", initial.MatchedPattern)
	require.Equal(t, "Frieren", initial.Title)
	require.Equal(t, "1", initial.Season)
	require.NotNil(t, initial.Plan)
	require.Equal(t, domain.ModeAuto, initial.Plan.Mode)

	// Уточнение групп, ролей спорных видео и названия без смены паттерна сохраняет folder_pattern, MatchedStrategyName и ModeAuto.
	refined, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash:     "h-folder-strategy",
		ManualSubmitted: false,
		Pattern:         "ep.%e%*",
		Title:           "Frieren Custom",
		Season:          "2",
		VoiceGroups: []domain.AnimeGroupPreference{
			{Name: "AniLibria", Enabled: true, Order: 1},
			{Name: "SHIZA", Enabled: false, Order: 2},
		},
		EpisodeSelections: []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "Frieren S1/ep.01.mkv", Role: domain.AnimeVideoRoleSkip},
					{Path: "Frieren S1/ep.01 alt.mkv", Role: domain.AnimeVideoRoleMain},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeAnalysisStateConflicts, refined.State)
	require.Equal(t, "Папка задаёт название и сезон", refined.MatchedStrategyName)
	require.Equal(t, "ep.%e%*", refined.MatchedPattern)
	require.Equal(t, "Frieren Custom", refined.Title)
	require.Equal(t, "2", refined.Season)
	require.NotNil(t, refined.Plan)
	require.Equal(t, domain.ModeAuto, refined.Plan.Mode)
	require.Equal(t, []string{"AniLibria"}, refined.Plan.SelectedVoiceGroups)
	require.Equal(t, "Frieren Custom - S02E01.mkv", refined.Plan.FirstTargetName)
	require.Equal(t, "Frieren S1/ep.01 alt.mkv", refined.Plan.Episodes[0].VideoSourcePath)

	// При неизменённых Title/Season пересчёт также сохраняет значения из folder_pattern.
	refinedAutoMeta, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash:     "h-folder-strategy",
		ManualSubmitted: false,
		VoiceGroups: []domain.AnimeGroupPreference{
			{Name: "AniLibria", Enabled: false, Order: 1},
			{Name: "SHIZA", Enabled: true, Order: 2},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "Папка задаёт название и сезон", refinedAutoMeta.MatchedStrategyName)
	require.Equal(t, "Frieren", refinedAutoMeta.Title)
	require.Equal(t, "1", refinedAutoMeta.Season)
	require.NotNil(t, refinedAutoMeta.Plan)
	require.Equal(t, domain.ModeAuto, refinedAutoMeta.Plan.Mode)

	// Изменение паттерна переводит разбор в ParseAnimeWithPattern (без folder_pattern) и ModeManual.
	manualRes, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash:     "h-folder-strategy",
		ManualSubmitted: true,
		Pattern:         "ep.%e%*",
		Title:           "Frieren",
		Season:          "1",
	})
	require.NoError(t, err)
	require.Empty(t, manualRes.MatchedStrategyName)
	require.NotNil(t, manualRes.Plan)
	require.Equal(t, domain.ModeManual, manualRes.Plan.Mode)
}

func TestAnalyzeAnime_FiltersExtraTracksByDisabledGroups(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "h-extra-groups",
			Name:     "Frieren TV-1",
			Category: "ani-raw",
			Progress: 1,
		},
		files: []TorrentFile{
			{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 5000},
			{Name: "Frieren TV-1/RUS Sound/[AniLibria]/Frieren S1 ep.01.mka", Size: 1000},
			{Name: "Frieren TV-1/RUS Sound/[AniLibria]/NCOP.mka", Size: 300},
			{Name: "Frieren TV-1/RUS Sound/[SHIZA]/Frieren S1 ep.01.mka", Size: 1000},
			{Name: "Frieren TV-1/RUS Sound/[SHIZA]/NCOP.mka", Size: 300},
			{Name: "Frieren TV-1/RUS Subs/[SubsA]/Frieren S1 ep.01.ass", Size: 100},
			{Name: "Frieren TV-1/RUS Subs/[SubsB]/Frieren S1 ep.01.ass", Size: 100},
			{Name: "Frieren TV-1/RUS Subs/[SubsB]/NCED.ass", Size: 50},
			{Name: "Frieren TV-1/RUS Sound/[SubsB]/NCOP.mka", Size: 250},
			{Name: "Frieren TV-1/Extras/NCOP1.mkv", Size: 1500},
			{Name: "Frieren TV-1/Extras/CommonOP.mka", Size: 200},
		},
	}
	svc := newTestService(reader, Options{DefaultStrategy: domain.StrategyFlatRename})

	initial, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-extra-groups"})
	require.NoError(t, err)
	require.NotNil(t, initial.Plan)
	require.ElementsMatch(t, []string{
		"Frieren TV-1/Extras/NCOP1.mkv",
		"Frieren TV-1/RUS Sound/[AniLibria]/NCOP.mka",
		"Frieren TV-1/RUS Sound/[SHIZA]/NCOP.mka",
		"Frieren TV-1/RUS Subs/[SubsB]/NCED.ass",
		"Frieren TV-1/RUS Sound/[SubsB]/NCOP.mka",
		"Frieren TV-1/Extras/CommonOP.mka",
	}, initial.Plan.ExtraFiles)
	require.Empty(t, initial.Plan.SkippedFiles)

	filtered, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash: "h-extra-groups",
		VoiceGroups: []domain.AnimeGroupPreference{
			{Name: "AniLibria", Enabled: true, Order: 1},
			{Name: "SHIZA", Enabled: false, Order: 2},
		},
		SubtitleGroups: []domain.AnimeGroupPreference{
			{Name: "SubsA", Enabled: true, Order: 1},
			{Name: "SubsB", Enabled: false, Order: 2},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, filtered.Plan)
	// Бонусные видео, общие бонусные дорожки без привязки к отключённой группе,
	// бонусы активных групп и аудио-бонус одноимённой несвязанной аудиогруппы сохраняются.
	require.ElementsMatch(t, []string{
		"Frieren TV-1/Extras/NCOP1.mkv",
		"Frieren TV-1/RUS Sound/[AniLibria]/NCOP.mka",
		"Frieren TV-1/RUS Sound/[SubsB]/NCOP.mka",
		"Frieren TV-1/Extras/CommonOP.mka",
	}, filtered.Plan.ExtraFiles)
	require.Len(t, filtered.ExtraFiles, 4)

	// Бонусные дорожки отключённых групп (SHIZA аудио и SubsB субтитры) попадают в SkippedFiles.
	require.Contains(t, filtered.Plan.SkippedFiles, "Frieren TV-1/RUS Sound/[SHIZA]/NCOP.mka")
	require.Contains(t, filtered.Plan.SkippedFiles, "Frieren TV-1/RUS Subs/[SubsB]/NCED.ass")

	roleByPath := make(map[string]domain.AnimeFileRole, len(filtered.AllFiles))
	for i := range filtered.AllFiles {
		roleByPath[filtered.AllFiles[i].Path] = filtered.AllFiles[i].Role
	}
	require.Equal(t, domain.AnimeFileRoleSkip, roleByPath["Frieren TV-1/RUS Sound/[SHIZA]/NCOP.mka"])
	require.Equal(t, domain.AnimeFileRoleSkip, roleByPath["Frieren TV-1/RUS Subs/[SubsB]/NCED.ass"])
	require.Equal(t, domain.AnimeFileRoleExtra, roleByPath["Frieren TV-1/RUS Sound/[AniLibria]/NCOP.mka"])
}

func TestAnalyzeAnime_WarnsOnSupersededCompletedMKVs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mediaRoot := t.TempDir()
	oldDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
	require.NoError(t, os.MkdirAll(filepath.Join(oldDir, "extras"), 0o750))
	oldEP1 := filepath.Join(oldDir, "Frieren - S01E01.mkv")
	oldEP2 := filepath.Join(oldDir, "Frieren - S01E02.mkv")
	legacyEP3 := filepath.Join(oldDir, "Frieren - S01E03.mkv")
	oldPoster := filepath.Join(oldDir, "poster.jpg")
	oldExtra := filepath.Join(oldDir, "extras", "NCOP.mkv")
	require.NoError(t, os.WriteFile(oldEP1, []byte("mkv-1"), 0o600))
	require.NoError(t, os.WriteFile(oldEP2, []byte("mkv-2"), 0o600))
	require.NoError(t, os.WriteFile(legacyEP3, []byte("mkv-3"), 0o600))
	require.NoError(t, os.WriteFile(oldPoster, []byte("img"), 0o600))
	require.NoError(t, os.WriteFile(oldExtra, []byte("extra"), 0o600))
	completeID := domain.FileIdentity{Size: 5, ModTimeUnixNano: 1700000000}

	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "h-superseded",
			Name:     "Frieren TV-1",
			Category: "ani-raw",
			Progress: 1,
		},
		files: []TorrentFile{
			{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 5000},
			{Name: "Frieren TV-1/Frieren S1 ep.01 alt.mkv", Size: 4000},
			{Name: "Frieren TV-1/Frieren S1 ep.02.mkv", Size: 5000},
			{Name: "Frieren TV-1/poster.jpg", Size: 100},
		},
		categorySavePath: map[string]string{"ani-ready": mediaRoot},
	}
	history := &fakeHistoryReader{
		checkpoint: &domain.AnimeRemuxCheckpoint{
			TorrentHash:      "h-superseded",
			ProcessingStatus: domain.StatusFailed,
			TargetPath:       oldDir,
			CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
				{EpisodeNumber: 1, TargetName: "Frieren - S01E01.mkv", TargetFilePath: oldEP1, FileSize: 5},
				{EpisodeNumber: 2, TargetName: "Frieren - S01E02.mkv", TargetFilePath: oldEP2, FileSize: 5},
				// Checkpoint-only запись без записи в external_files не должна обещать автоудаление.
				{EpisodeNumber: 3, TargetName: "Frieren - S01E03.mkv", TargetFilePath: legacyEP3, FileSize: 5},
			},
		},
		artifacts: []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "h-superseded", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEP1, Identity: completeID},
			{ContentType: domain.CategoryAnime, TorrentHash: "h-superseded", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEP2, Identity: completeID},
			{ContentType: domain.CategoryAnime, TorrentHash: "h-superseded", Kind: domain.ArtifactRemuxPoster, FilePath: oldPoster, Identity: completeID},
			{ContentType: domain.CategoryAnime, TorrentHash: "h-superseded", Kind: domain.ArtifactRemuxExtra, FilePath: oldExtra, Identity: completeID},
		},
	}
	checker := &fakeArtifactChecker{
		statuses: map[string]domain.RemuxFileStatus{
			oldEP1: domain.RemuxFileIntact,
			oldEP2: domain.RemuxFileIntact,
		},
	}
	svc := NewService(reader, history, checker, testAnimeParser(), Options{
		DefaultStrategy:  domain.StrategyRemux,
		EnrichedCategory: "ani-ready",
	}, nil)

	// 1. При исключении эпизода (skip) предупреждает о прежнем MKV и лишнем extra, сохраняя ep2 и poster; legacy checkpoint-only не обещает.
	skippedRes, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash: "h-superseded",
		EpisodeSelections: []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "Frieren TV-1/Frieren S1 ep.01.mkv", Role: domain.AnimeVideoRoleSkip},
					{Path: "Frieren TV-1/Frieren S1 ep.01 alt.mkv", Role: domain.AnimeVideoRoleSkip},
				},
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, skippedRes.Plan)
	skippedWarn := strings.Join(skippedRes.Warnings, "\n")
	require.Contains(t, skippedWarn, "Frieren - S01E01.mkv")
	require.Contains(t, skippedWarn, "NCOP.mkv")
	require.NotContains(t, skippedWarn, "Frieren - S01E02.mkv")
	require.NotContains(t, skippedWarn, "Frieren - S01E03.mkv")
	require.NotContains(t, skippedWarn, "poster.jpg")

	// 2. При смене названия предупреждает обо всех замещённых артефактах, кроме legacy checkpoint-only.
	renamedRes, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{
		TorrentHash:     "h-superseded",
		ManualSubmitted: true,
		Pattern:         "%* S%s ep.%e%*",
		Title:           "Sousou no Frieren",
		Season:          "1",
	})
	require.NoError(t, err)
	require.NotNil(t, renamedRes.Plan)
	joined := strings.Join(renamedRes.Warnings, "\n")
	require.Contains(t, joined, "Frieren - S01E01.mkv")
	require.Contains(t, joined, "Frieren - S01E02.mkv")
	require.Contains(t, joined, "poster.jpg")
	require.Contains(t, joined, "NCOP.mkv")
	require.NotContains(t, joined, "Frieren - S01E03.mkv")

	// 3. Даже без checkpoint (например, после ResetRemuxCompletion/перезаписи) предупреждает по external_files.
	noCheckpointSvc := NewService(reader, &fakeHistoryReader{
		artifacts: []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "h-superseded", Kind: domain.ArtifactRemuxExtra, FilePath: oldExtra, Identity: completeID},
		},
	}, checker, testAnimeParser(), Options{
		DefaultStrategy:  domain.StrategyRemux,
		EnrichedCategory: "ani-ready",
	}, nil)
	noCheckpointRes, err := noCheckpointSvc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-superseded"})
	require.NoError(t, err)
	require.NotNil(t, noCheckpointRes.Plan)
	require.Contains(t, strings.Join(noCheckpointRes.Warnings, "\n"), "NCOP.mkv")

	// 4. Ошибка чтения external_files не срывает анализ (мягкая деградация).
	errHistorySvc := NewService(reader, &fakeHistoryReader{
		artifactsErr: errors.New("db busy"),
	}, checker, testAnimeParser(), Options{
		DefaultStrategy:  domain.StrategyRemux,
		EnrichedCategory: "ani-ready",
	}, nil)
	errHistoryRes, err := errHistorySvc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-superseded"})
	require.NoError(t, err)
	require.NotNil(t, errHistoryRes.Plan)
}

func TestAnalyzeAnime_BlocksPlanWhenPreparedFinalizationExists(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "h-staged",
			Name:     "Frieren TV-1",
			Category: "ani-raw",
			Progress: 1,
		},
		files: []TorrentFile{
			{Name: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 5000},
			{Name: "Frieren TV-1/RUS Sound/[anilibria]/Frieren S1 ep.01.mka", Size: 1000},
		},
	}

	history := &fakeHistoryReader{
		staged: &domain.RemuxCompletion{
			ID:          "stage-1",
			TorrentHash: "h-staged",
		},
	}
	svc := NewService(reader, history, nil, testAnimeParser(), Options{DefaultStrategy: domain.StrategyRemux}, nil)

	res, err := svc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-staged"})
	require.NoError(t, err)
	require.True(t, res.HasPreparedFinalization)
	require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
	require.Nil(t, res.Plan)
	require.Equal(t, 0, res.BuildEpisodesCount)
	require.Contains(t, res.PlanUnavailableReason, "финализация переупаковки")
	require.Contains(t, strings.Join(res.Warnings, "\n"), "подтверждение нового плана заблокировано")
	require.NotEmpty(t, res.AllFiles)

	// Снимок по-прежнему доступен для диагностики без секретов.
	snap, err := svc.BuildAnimeSnapshot(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-staged"})
	require.NoError(t, err)
	require.Equal(t, "h-staged", snap.TorrentHash)
	require.Contains(t, snap.PlanUnavailableReason, "финализация переупаковки")

	// Если стадия повреждена (ErrHistoryRemuxStageConflict), план также блокируется.
	corruptSvc := NewService(reader, &fakeHistoryReader{stageErr: domain.ErrHistoryRemuxStageConflict}, nil, testAnimeParser(), Options{}, nil)
	corruptRes, err := corruptSvc.AnalyzeAnime(ctx, domain.AnimeAnalysisRequest{TorrentHash: "h-staged"})
	require.NoError(t, err)
	require.True(t, corruptRes.HasPreparedFinalization)
	require.Nil(t, corruptRes.Plan)
}
