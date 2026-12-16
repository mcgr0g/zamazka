package animeanalysis

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type fakeTorrentReader struct {
	download    TorrentDownload
	files       []TorrentFile
	downloadErr error
	filesErr    error
	calls       []string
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

type fakeHistoryReader struct {
	calls []string
}

func (f *fakeHistoryReader) GetIncompleteRemux(_ context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error) {
	f.calls = append(f.calls, "GetIncompleteRemux:"+hash)
	return nil, nil
}

type fakeArtifactChecker struct {
	calls []string
}

func (f *fakeArtifactChecker) CheckMKV(_ context.Context, path string, _ int64) (domain.RemuxFileStatus, error) {
	f.calls = append(f.calls, "CheckMKV:"+path)
	return domain.RemuxFileMissing, nil
}

func testAnimeParser() *mediaparse.AnimeParser {
	return mediaparse.NewAnimeParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Многопапочный релиз с внешними дорожками",
				HasRootFolder: true,
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* S%s ep.%e%*",
			},
			{
				Name:          "Сизон пак с группой",
				HasRootFolder: false,
				FilePattern:   "[%g] %t - S%sE%e%*",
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
