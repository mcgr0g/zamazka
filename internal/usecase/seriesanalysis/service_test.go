package seriesanalysis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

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

func testParser() *mediaparse.SeriesParser {
	return mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Jellyfin",
				FolderPattern: "%t S%s",
				FilePattern:   "%t S%sE%e.%*",
			},
			{
				Name:        "DotRelease",
				FilePattern: "%t.S%sE%e.%*",
			},
			{
				Name:          "AnimeFolder",
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* %e.%*",
			},
		},
		mediaparse.MediaExtensions{
			Video:     []string{".mkv", ".mp4"},
			Audio:     []string{".mka", ".ac3"},
			Subtitles: []string{".srt", ".ass"},
		},
	)
}

func TestService_AnalyzeSeries_ConnectionAndNotFoundErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil reader returns ErrAnalysisQBittorrentUnavailable without plan", func(t *testing.T) {
		t.Parallel()

		svc := NewService(nil, testParser())
		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "abc"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})

	t.Run("reader unavailable error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisQBittorrentUnavailable}
		svc := NewService(reader, testParser())
		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "abc"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})

	t.Run("download not found error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisDownloadNotFound}
		svc := NewService(reader, testParser())
		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "missing"})
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.Nil(t, res.Plan)
	})

	t.Run("files fetch error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h1", Name: "Show", Progress: 1},
			filesErr: domain.ErrAnalysisQBittorrentUnavailable,
		}
		svc := NewService(reader, testParser())
		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h1"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})
}

func TestService_AnalyzeSeries_ThreeStatesAndReadOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("success ignores non-media and auxiliary files and preserves subdirs", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h1",
				Name:     "Severance.S02",
				Category: "sonarr",
				Size:     9000,
				Progress: 1,
				State:    "uploading",
			},
			files: []TorrentFile{
				{Name: "Severance S02/Season 02/Severance.S02E02.1080p.mkv", Size: 3000},
				{Name: "Severance S02/Season 02/Severance.S02E01.1080p.mkv", Size: 3000},
				{Name: "Severance S02/Season 02/Severance.S02E03.1080p.mkv", Size: 2800},
				{Name: "Severance S02/Subs/ru.srt", Size: 50},
				{Name: "Severance S02/Audio/rus.mka", Size: 100},
				{Name: "Severance S02/poster.jpg", Size: 25},
				{Name: "Severance S02/info.nfo", Size: 25},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h1"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
		require.False(t, res.IsIncomplete)
		require.Empty(t, res.Warnings)
		require.Empty(t, res.Conflicts)
		require.Empty(t, res.MissingEpisodes)
		require.Equal(t, "Severance", res.Title)
		require.Equal(t, "02", res.Season)
		require.Equal(t, "S02", res.SeasonCode)
		require.Equal(t, "DotRelease", res.MatchedStrategyName)
		require.Equal(t, "%t.S%sE%e.%*", res.MatchedPattern)
		require.Equal(t, "%t.S%sE%e.%*", res.EditablePattern)
		require.Equal(t, "Severance S02/Season 02/Severance.S02E02.1080p.mkv", res.SampleFile)
		require.Len(t, res.EpisodeGroups, 3)
		require.Equal(t, 1, res.EpisodeGroups[0].EpisodeNumber)
		require.Equal(t, 2, res.EpisodeGroups[1].EpisodeNumber)
		require.Equal(t, 3, res.EpisodeGroups[2].EpisodeNumber)
		require.Len(t, res.AuxiliaryMediaFiles, 2)
		require.Len(t, res.IgnoredNonMediaFiles, 2)
		require.Len(t, res.AllFiles, 7)

		require.NotNil(t, res.Plan)
		require.Equal(t, "Severance", res.Plan.Title)
		require.Equal(t, "S02", res.Plan.SeasonCode)
		require.Equal(t, "Severance - S02E01.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Severance - S02E03.mkv", res.Plan.LastTargetName)
		require.NotEmpty(t, res.Plan.RangeSummary)
		require.False(t, res.Plan.PartialAssembly)
		require.Len(t, res.Plan.Changes, 3)
		require.Equal(t, "Severance S02/Season 02/Severance - S02E01.mkv", res.Plan.Changes[0].TargetPath)
		require.Equal(t, "Severance - S02E01.mkv", res.Plan.Changes[0].TargetName)
		require.Equal(t, []string{"GetDownload:h1", "GetFiles:h1"}, reader.calls)
	})

	t.Run("single ongoing episode is clean success", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-ongoing",
				Name:     "Andor.S02E05",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Andor.S02E05.1080p.mkv", Size: 2500},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-ongoing"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
		require.Empty(t, res.MissingEpisodes)
		require.NotNil(t, res.Plan)
		require.Len(t, res.Plan.Changes, 1)
		require.Equal(t, "Andor - S02E05.mkv", res.Plan.Changes[0].TargetPath)
		require.Equal(t, "Andor - S02E05.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Andor - S02E05.mkv", res.Plan.LastTargetName)
	})

	t.Run("second part of season E13..E15 is clean success without false gaps", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-part2",
				Name:     "Arcane.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Arcane.S01E13.mkv", Size: 1000},
				{Name: "Arcane.S01E14.mkv", Size: 1000},
				{Name: "Arcane.S01E15.mkv", Size: 1000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-part2"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
		require.Empty(t, res.MissingEpisodes)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Arcane - S01E13.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Arcane - S01E15.mkv", res.Plan.LastTargetName)
	})

	t.Run("incomplete download sets IsIncomplete and warning without breaking success", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-inc",
				Name:     "Silo.S02E01",
				Category: "sonarr",
				Progress: 0.45,
				State:    "downloading",
			},
			files: []TorrentFile{
				{Name: "Silo.S02E01.mkv", Size: 1500},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-inc"})
		require.NoError(t, err)
		require.True(t, res.IsIncomplete)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
		require.NotEmpty(t, res.Warnings)
		require.NotNil(t, res.Plan)
	})

	t.Run("unrecognized falls back to first strategy pattern with nil plan and sample file", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-unrec",
				Name:     "Unknown Show",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "episode_one_rip.mkv", Size: 1200},
				{Name: "readme.txt", Size: 10},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-unrec"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateUnrecognized, res.State)
		require.Equal(t, "%t S%sE%e.%*", res.EditablePattern)
		require.Empty(t, res.MatchedPattern)
		require.Equal(t, "episode_one_rip.mkv", res.SampleFile)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.NotEmpty(t, res.Warnings)
		require.Len(t, res.UnrecognizedVideos, 1)
		require.Len(t, res.IgnoredNonMediaFiles, 1)
		require.Len(t, res.AllFiles, 2)
	})
}

func TestService_AnalyzeSeries_ConflictsAndContinuity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("episode gap triggers conflicts state with MissingEpisodes", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-gap",
				Name:     "Fallout.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Fallout.S01E01.mkv", Size: 1000},
				{Name: "Fallout.S01E02.mkv", Size: 1000},
				{Name: "Fallout.S01E05.mkv", Size: 1000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-gap"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Equal(t, []int{3, 4}, res.MissingEpisodes)
		require.NotEmpty(t, res.Conflicts)
		require.NotNil(t, res.Plan)
		require.Equal(t, []int{3, 4}, res.Plan.MissingEpisodes)
		require.Len(t, res.Plan.Changes, 3)
	})

	t.Run("multiple videos per episode preselects largest or lexicographically first", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-dup",
				Name:     "Dark.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Dark.S01E01.720p.mkv", Size: 1000},
				{Name: "Dark.S01E01.1080p.mkv", Size: 2500},
				{Name: "Dark.S01E02.b.mkv", Size: 2000},
				{Name: "Dark.S01E02.a.mkv", Size: 2000},
				{Name: "Extras/BehindTheScenes.mp4", Size: 500},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-dup"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Len(t, res.EpisodeGroups, 2)

		g1 := res.EpisodeGroups[0]
		require.Equal(t, 1, g1.EpisodeNumber)
		require.Equal(t, "E01", g1.EpisodeCode)
		require.True(t, g1.HasConflict)
		require.Equal(t, "Dark.S01E01.1080p.mkv", g1.SelectedFile)

		g2 := res.EpisodeGroups[1]
		require.Equal(t, 2, g2.EpisodeNumber)
		require.True(t, g2.HasConflict)
		require.Equal(t, "Dark.S01E02.a.mkv", g2.SelectedFile)

		require.Len(t, res.UnrecognizedVideos, 1)
		require.Equal(t, "Extras/BehindTheScenes.mp4", res.UnrecognizedVideos[0].Path)

		require.NotNil(t, res.Plan)
		require.Len(t, res.Plan.Changes, 2)
		require.ElementsMatch(t, []string{
			"Dark.S01E01.720p.mkv",
			"Dark.S01E02.b.mkv",
			"Extras/BehindTheScenes.mp4",
		}, res.Plan.SkippedFiles)
	})

	t.Run("mixed seasons keeps plan nil with PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-mixed",
				Name:     "Mixed.Seasons",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Show.S01E01.mkv", Size: 1000},
				{Name: "Show.S02E02.mkv", Size: 1000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-mixed"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.NotEmpty(t, res.Conflicts)
		require.Equal(t, "%t.S%sE%e.%*", res.EditablePattern)
		require.Equal(t, "Show.S01E01.mkv", res.SampleFile)
	})
}

func TestService_AnalyzeSeries_ValidationErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("manual recalculation with empty or whitespace pattern returns ErrAnalysisEmptyPattern", func(t *testing.T) {
		t.Parallel()

		for _, pattern := range []string{"", "   \t\n "} {
			reader := &fakeTorrentReader{
				download: TorrentDownload{Hash: "h1", Name: "Show", Progress: 1},
			}
			svc := NewService(reader, testParser())

			res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
				TorrentHash:     "h1",
				ManualSubmitted: true,
				Pattern:         pattern,
				Title:           "Show",
				Season:          "1",
			})
			require.ErrorIs(t, err, domain.ErrAnalysisEmptyPattern)
			require.Nil(t, res.Plan)
			require.Empty(t, reader.calls)
		}
	})

	t.Run("multiple main videos selected for an episode returns ErrAnalysisMultipleMainVideos", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h1", Name: "Show", Progress: 1},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash: "h1",
			EpisodeSelections: []domain.SeriesEpisodeSelection{
				{
					EpisodeNumber: 1,
					SelectedFiles: []string{"Show.S01E01.720p.mkv", "Show.S01E01.1080p.mkv"},
				},
			},
		})
		require.ErrorIs(t, err, domain.ErrAnalysisMultipleMainVideos)
		require.Nil(t, res.Plan)
		require.Empty(t, reader.calls)
	})
}

func TestService_AnalyzeSeries_EpisodeConflictResolutionAndPartialAssembly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("explicit per-episode selection overrides default and builds partial plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-sel",
				Name:     "Dark.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Dark.S01E01.720p.mkv", Size: 1000},
				{Name: "Dark.S01E01.1080p.mkv", Size: 2500},
				{Name: "Dark.S01E02.mkv", Size: 2000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash: "h-sel",
			EpisodeSelections: []domain.SeriesEpisodeSelection{
				{
					EpisodeNumber: 1,
					SelectedFile:  "Dark.S01E01.720p.mkv",
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Len(t, res.EpisodeGroups, 2)

		g1 := res.EpisodeGroups[0]
		require.Equal(t, "Dark.S01E01.720p.mkv", g1.SelectedFile)
		require.Equal(t, "Dark - S01E01.mkv", g1.TargetName)
		require.Equal(t, domain.SeriesFileRoleMain, g1.Videos[0].Role)
		require.Equal(t, domain.SeriesFileRoleSkip, g1.Videos[1].Role)

		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Len(t, res.Plan.Changes, 2)
		require.Equal(t, "Dark.S01E01.720p.mkv", res.Plan.Changes[0].SourcePath)
		require.Equal(t, "Dark - S01E01.mkv", res.Plan.Changes[0].TargetName)
		require.Equal(t, []string{"Dark.S01E01.1080p.mkv"}, res.Plan.SkippedFiles)
	})

	t.Run("skip sentinel __none__ skips entire conflicting episode into SkippedFiles", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-skip-ep",
				Name:     "Dark.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Dark.S01E01.720p.mkv", Size: 1000},
				{Name: "Dark.S01E01.1080p.mkv", Size: 2500},
				{Name: "Dark.S01E02.mkv", Size: 2000},
				{Name: "Dark.S01E04.mkv", Size: 2100},
				{Name: "Extras/Trailer.mp4", Size: 300},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash: "h-skip-ep",
			EpisodeSelections: []domain.SeriesEpisodeSelection{
				{
					EpisodeNumber: 1,
					SelectedFile:  "__none__",
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Equal(t, []int{3}, res.MissingEpisodes)

		g1 := res.EpisodeGroups[0]
		require.Equal(t, "__none__", g1.SelectedFile)
		require.Empty(t, g1.TargetName)
		for _, v := range g1.Videos {
			require.Equal(t, domain.SeriesFileRoleSkip, v.Role)
		}
		require.Contains(t, res.Warnings, "Эпизод E01 пропущен пользователем.")

		require.NotNil(t, res.Plan)
		require.True(t, res.Plan.PartialAssembly)
		require.Equal(t, []int{3}, res.Plan.MissingEpisodes)
		require.Equal(t, "Dark - S01E02.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Dark - S01E04.mkv", res.Plan.LastTargetName)
		require.Equal(t, "Dark - S01E02.mkv ... Dark - S01E04.mkv", res.Plan.RangeSummary)
		require.Len(t, res.Plan.Changes, 2)
		require.Equal(t, 2, res.Plan.Changes[0].EpisodeNumber)
		require.Equal(t, 4, res.Plan.Changes[1].EpisodeNumber)
		require.ElementsMatch(t, []string{
			"Dark.S01E01.720p.mkv",
			"Dark.S01E01.1080p.mkv",
			"Extras/Trailer.mp4",
		}, res.Plan.SkippedFiles)
	})

	t.Run("skipping all episodes leaves plan nil with PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-skip-all",
				Name:     "Dark.S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Dark.S01E01.720p.mkv", Size: 1000},
				{Name: "Dark.S01E01.1080p.mkv", Size: 2500},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash: "h-skip-all",
			EpisodeSelections: []domain.SeriesEpisodeSelection{
				{
					EpisodeNumber: 1,
					SelectedFile:  "__none__",
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
	})
}

func TestService_AnalyzeSeries_ManualRecalculation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("manual title, season, and pattern override extracted values without mutating parser", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-manual",
				Name:     "Custom Release",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Ep_01_1080p.mkv", Size: 1000},
				{Name: "Ep_02_1080p.mkv", Size: 1000},
			},
		}
		svc := NewService(reader, testParser())

		// Первичный анализ без ручного паттерна -> полное нераспознавание.
		initial, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-manual"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateUnrecognized, initial.State)
		require.Nil(t, initial.Plan)

		// Ручной пересчёт с временным паттерном, названием и сезоном.
		recalc, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash:     "h-manual",
			ManualSubmitted: true,
			Pattern:         "Ep_%e_%*",
			Title:           "Frieren",
			Season:          "1",
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, recalc.State)
		require.Equal(t, "Frieren", recalc.Title)
		require.Equal(t, "1", recalc.Season)
		require.Equal(t, "S01", recalc.SeasonCode)
		require.Equal(t, "Ep_%e_%*", recalc.EditablePattern)
		require.NotNil(t, recalc.Plan)
		require.Equal(t, "Frieren - S01E01.mkv", recalc.Plan.FirstTargetName)
		require.Equal(t, "Frieren - S01E02.mkv", recalc.Plan.LastTargetName)
		require.Equal(t, "Ep_%e_%*", recalc.Plan.MatchedPattern)

		// Повторный вызов без ManualSubmitted не должен видеть временный паттерн.
		after, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-manual"})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateUnrecognized, after.State)
		require.Equal(t, "%t S%sE%e.%*", after.EditablePattern)
	})

	t.Run("manual season resolves mixed extracted seasons conflict", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-mixed-manual",
				Name:     "Mixed.Seasons",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Show.S01E01.mkv", Size: 1000},
				{Name: "Show.S02E02.mkv", Size: 1000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash:     "h-mixed-manual",
			ManualSubmitted: true,
			Pattern:         "%t.S%sE%e.%*",
			Title:           "Custom Show",
			Season:          "3",
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
		require.Equal(t, "Custom Show", res.Title)
		require.Equal(t, "3", res.Season)
		require.Equal(t, "S03", res.SeasonCode)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Custom Show - S03E01.mkv", res.Plan.FirstTargetName)
		require.Equal(t, "Custom Show - S03E02.mkv", res.Plan.LastTargetName)
	})

	t.Run("failed manual recalculation to unrecognized preserves input, sample file, and warns on missing %e", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-fail-manual",
				Name:     "Unknown Show",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Episode 01.mkv", Size: 1200},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash:     "h-fail-manual",
			ManualSubmitted: true,
			Pattern:         "  %t.%*  ",
			Title:           "  My Show  ",
			Season:          " 2 ",
		})
		require.NoError(t, err)
		require.Equal(t, domain.SeriesAnalysisStateUnrecognized, res.State)
		require.Equal(t, "%t.%*", res.EditablePattern)
		require.Equal(t, "My Show", res.Title)
		require.Equal(t, "2", res.Season)
		require.Equal(t, "S02", res.SeasonCode)
		require.Equal(t, "Episode 01.mkv", res.SampleFile)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
		require.Contains(t, res.Warnings, "Паттерн сериала должен содержать плейсхолдер номера серии %e.")
	})
}

func TestService_BuildSeriesSnapshot_ExcludesSecrets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("includes diagnostic details and excludes qBittorrent secrets", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "deadbeef-series",
				Name:     "Dark S01",
				Category: "sonarr",
				Size:     4096,
				Progress: 0.75,
			},
			files: []TorrentFile{
				{Name: "Dark S01/Dark S01E01.mkv", Size: 1000},
				{Name: "Dark S01/Dark S01E03.mkv", Size: 1200},
				{Name: "Dark S01/Dark S01E01.rus.mka", Size: 200},
				{Name: "Dark S01/readme.txt", Size: 24},
			},
		}
		svc := NewService(reader, testParser())
		fixedNow := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
		svc.now = func() time.Time {
			return fixedNow
		}

		snap, err := svc.BuildSeriesSnapshot(ctx, domain.SeriesAnalysisRequest{TorrentHash: "deadbeef-series"})
		require.NoError(t, err)
		require.Equal(t, domain.DiagnosticSnapshotSchemaVersion, snap.SchemaVersion)
		require.Equal(t, fixedNow, snap.GeneratedAt)
		require.Equal(t, "deadbeef-series", snap.TorrentHash)
		require.Equal(t, "Dark S01", snap.TorrentName)
		require.Equal(t, "sonarr", snap.Category)
		require.Equal(t, domain.SeriesAnalysisStateConflicts, snap.State)
		require.Equal(t, "Dark S01", snap.CommonRoot)
		require.Len(t, snap.Files, 4)
		for i := range snap.Files {
			require.NotContains(t, snap.Files[i].Path, "Dark S01/")
		}
		require.NotEmpty(t, snap.DirectorySamples)
		require.Len(t, snap.Rules.Strategies, 3)
		require.Equal(t, []string{".mkv", ".mp4"}, snap.Rules.Extensions.Video)
		require.Equal(t, []string{".mka", ".ac3"}, snap.Rules.Extensions.Audio)
		require.Equal(t, []string{".srt", ".ass"}, snap.Rules.Extensions.Subtitles)
		require.NotEmpty(t, snap.Rules.Placeholders)
		require.NotEmpty(t, snap.Rules.PatternNotes)
		require.Equal(t, "%t S%sE%e.%*", snap.Rules.ActivePattern)
		require.Equal(t, "%t S%sE%e.%*", snap.Rules.MatchedPattern)
		require.Equal(t, []int{2}, snap.MissingEpisodes)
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
		require.Contains(t, body, `"Dark S01E01.mkv"`)
		require.Contains(t, body, "missing_episodes")
		require.NotContains(t, body, "password")
		require.NotContains(t, body, "username")
		require.NotContains(t, body, "address")
	})

	t.Run("propagates error when AnalyzeSeries fails", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			downloadErr: domain.ErrAnalysisDownloadNotFound,
		}
		svc := NewService(reader, testParser())

		_, err := svc.BuildSeriesSnapshot(ctx, domain.SeriesAnalysisRequest{TorrentHash: "missing"})
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})
}

func TestService_AnalyzeSeries_PopulatesPlanMetadataAndInputSnapshot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("auto mode builds versioned input snapshot, season, mode and episode codes without side effects", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-series-auto",
				Name:     "Dark S01",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: `\Dark S01\readme.txt`, Size: 24},
				{Name: "Dark S01/Dark S01E03.mkv", Size: 1200},
				{Name: "Dark S01/Dark S01E01.rus.mka", Size: 200},
				{Name: "Dark S01/Dark S01E01.mkv", Size: 1000},
				{Name: "Dark S01/Trailer.mp4", Size: 150},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-series-auto"})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, []string{"GetDownload:h-series-auto", "GetFiles:h-series-auto"}, reader.calls)

		require.Equal(t, "01", res.Plan.Season)
		require.Equal(t, "S01", res.Plan.SeasonCode)
		require.Equal(t, domain.ModeAuto, res.Plan.Mode)
		require.Equal(t, "%t S%sE%e.%*", res.Plan.MatchedPattern)
		require.Equal(t, []string{"E01", "E03"}, res.Plan.DetectedParts)

		snap := res.Plan.Snapshot
		require.Equal(t, domain.InputSnapshotVersion, snap.Version)
		require.Equal(t, "h-series-auto", snap.TorrentHash)
		require.NotEmpty(t, snap.ParserVersion)
		require.NotEmpty(t, snap.ConfigVersion)
		require.Len(t, snap.FilesFingerprint, 64)
		require.NoError(t, domain.ValidateInputSnapshot(&snap, "h-series-auto"))
		require.Equal(t, []domain.InputSnapshotFile{
			{Path: "Dark S01/Dark S01E01.mkv", Size: 1000, Kind: string(domain.SeriesFileRoleMain)},
			{Path: "Dark S01/Dark S01E01.rus.mka", Size: 200, Kind: string(domain.SeriesFileRoleAuxiliaryMedia)},
			{Path: "Dark S01/Dark S01E03.mkv", Size: 1200, Kind: string(domain.SeriesFileRoleMain)},
			{Path: "Dark S01/Trailer.mp4", Size: 150, Kind: string(domain.SeriesFileRoleUnrecognized)},
			{Path: "Dark S01/readme.txt", Size: 24, Kind: string(domain.SeriesFileRoleIgnoredNonMedia)},
		}, snap.Files)
	})

	t.Run("manual mode sets ModeManual, overridden season and excludes skipped episodes from DetectedParts", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-series-manual",
				Name:     "Andor",
				Category: "sonarr",
				Progress: 1,
			},
			files: []TorrentFile{
				{Name: "Andor.S01E01.1080p.mkv", Size: 1000},
				{Name: "Andor.S01E02.1080p.mkv", Size: 1100},
				{Name: "Andor.S01E03.1080p.mkv", Size: 1200},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
			TorrentHash:     "h-series-manual",
			ManualSubmitted: true,
			Pattern:         "%t.S%sE%e.%*",
			Title:           "Андор",
			Season:          "2",
			EpisodeSelections: []domain.SeriesEpisodeSelection{
				{EpisodeNumber: 2, SelectedFile: skipAllSentinel},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, "2", res.Plan.Season)
		require.Equal(t, "S02", res.Plan.SeasonCode)
		require.Equal(t, domain.ModeManual, res.Plan.Mode)
		require.Equal(t, []string{"E01", "E03"}, res.Plan.DetectedParts)
		require.NoError(t, domain.ValidateInputSnapshot(&res.Plan.Snapshot, "h-series-manual"))
	})

	t.Run("ConfigVersion reflects parser rules and fingerprint is invariant to file order", func(t *testing.T) {
		t.Parallel()

		svcA := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-series-inv", Progress: 1},
			files: []TorrentFile{
				{Name: "Show.S01E01.mkv", Size: 1000},
				{Name: "Show.S01E02.mkv", Size: 1100},
			},
		}, testParser())
		svcB := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-series-inv", Progress: 1},
			files: []TorrentFile{
				{Name: `\Show.S01E02.mkv`, Size: 1100},
				{Name: "./Show.S01E01.mkv", Size: 1000},
			},
		}, testParser())

		resA, err := svcA.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-series-inv"})
		require.NoError(t, err)
		resB, err := svcB.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-series-inv"})
		require.NoError(t, err)
		require.NotNil(t, resA.Plan)
		require.NotNil(t, resB.Plan)
		require.Equal(t, resA.Plan.Snapshot.FilesFingerprint, resB.Plan.Snapshot.FilesFingerprint)
		require.Equal(t, resA.Plan.Snapshot.ConfigVersion, resB.Plan.Snapshot.ConfigVersion)

		altParser := mediaparse.NewSeriesParser(
			[]mediaparse.ParseStrategy{{Name: "Alt", FilePattern: "%t.S%sE%e.%*"}},
			mediaparse.MediaExtensions{Video: []string{".mkv"}},
		)
		svcAlt := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-series-inv", Progress: 1},
			files: []TorrentFile{
				{Name: "Show.S01E01.mkv", Size: 1000},
			},
		}, altParser)
		resAlt, err := svcAlt.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-series-inv"})
		require.NoError(t, err)
		require.NotNil(t, resAlt.Plan)
		require.NotEqual(t, resA.Plan.Snapshot.ConfigVersion, resAlt.Plan.Snapshot.ConfigVersion)
	})
}

func TestAnalyzeSeries_DetectsTargetPathCollisionWithExistingFile(t *testing.T) {
	ctx := context.Background()
	parser := mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{{Name: "Standard", FilePattern: "%t S%sE%e %*"}},
		mediaparse.MediaExtensions{Video: []string{".mkv"}},
	)
	svc := NewService(&fakeTorrentReader{
		download: TorrentDownload{Hash: "h-series-collide", Name: "Show", Category: "serial", Progress: 1},
		files: []TorrentFile{
			{Name: "Show S01E01 1080p.mkv", Size: 1000},
			{Name: "Show - S01E01.mkv", Size: 500},
		},
	}, parser)

	res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-series-collide"})
	require.NoError(t, err)
	require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
	require.Nil(t, res.Plan)
	require.Contains(t, res.PlanUnavailableReason, "конфликт итоговых путей")
	require.NotContains(t, res.PlanUnavailableReason, "invalid apply plan")
	require.NotEmpty(t, res.Conflicts)
}

func TestAnalyzeSeries_CapsHugeMissingEpisodesGap(t *testing.T) {
	ctx := context.Background()
	parser := mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{{Name: "Standard", FilePattern: "%t S%sE%e.%*"}},
		mediaparse.MediaExtensions{Video: []string{".mkv"}},
	)
	svc := NewService(&fakeTorrentReader{
		download: TorrentDownload{Hash: "h-huge-gap", Name: "Show", Category: "serial", Progress: 1},
		files: []TorrentFile{
			{Name: "Show S01E01.mkv", Size: 1000},
			{Name: "Show S01E999999.mkv", Size: 1000},
		},
	}, parser)

	res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{TorrentHash: "h-huge-gap"})
	require.NoError(t, err)
	require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
	require.True(t, res.MissingEpisodesTruncated)
	require.Equal(t, 999997, res.MissingEpisodesCount)
	require.Len(t, res.MissingEpisodes, maxDetailedMissingEpisodes)
	require.Equal(t, 2, res.MissingEpisodes[0])
	require.Equal(t, 101, res.MissingEpisodes[len(res.MissingEpisodes)-1])
	require.NotEmpty(t, res.Conflicts)
	require.Contains(t, res.Conflicts[0], "999997")
}

func TestAnalyzeSeries_InvalidManualSeasonAddsConflictAndKeepsMixedSeasons(t *testing.T) {
	ctx := context.Background()
	parser := mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{{Name: "Standard", FilePattern: "%t S%sE%e.%*"}},
		mediaparse.MediaExtensions{Video: []string{".mkv"}},
	)
	svc := NewService(&fakeTorrentReader{
		download: TorrentDownload{Hash: "h-bad-season", Name: "Show", Category: "serial", Progress: 1},
		files: []TorrentFile{
			{Name: "Show S01E01.mkv", Size: 1000},
			{Name: "Show S02E02.mkv", Size: 1000},
		},
	}, parser)

	res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
		TorrentHash:     "h-bad-season",
		ManualSubmitted: true,
		Pattern:         "%t S%sE%e.%*",
		Title:           "Show",
		Season:          "abc",
	})
	require.NoError(t, err)
	require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
	require.Nil(t, res.Plan)
	require.Equal(t, "abc", res.Season)
	require.Empty(t, res.SeasonCode)
	require.Contains(t, res.Conflicts, "Обнаружены файлы разных сезонов — укажите номер сезона вручную.")
	require.Contains(t, res.Conflicts, "Указан некорректный номер сезона — введите неотрицательное целое число.")
}

func TestAnalyzeSeries_PreservesStrategyContextWhenManualFalse(t *testing.T) {
	ctx := context.Background()
	parser := mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{{
			Name:          "RootFolderSeason",
			FolderPattern: "%t TV-%s",
			FilePattern:   "%* %e.%*",
		}},
		mediaparse.MediaExtensions{Video: []string{".mkv"}},
	)
	svc := NewService(&fakeTorrentReader{
		download: TorrentDownload{Hash: "h-keep-strategy", Name: "Show TV-2", Category: "serial", Progress: 1},
		files: []TorrentFile{
			{Name: "Show TV-2/ep 01.mkv", Size: 1000},
			{Name: "Show TV-2/ep 02.mkv", Size: 1000},
		},
	}, parser)

	res, err := svc.AnalyzeSeries(ctx, domain.SeriesAnalysisRequest{
		TorrentHash:     "h-keep-strategy",
		ManualSubmitted: false,
		Title:           "Custom Show",
	})
	require.NoError(t, err)
	require.Equal(t, domain.SeriesAnalysisStateSuccess, res.State)
	require.Equal(t, "RootFolderSeason", res.MatchedStrategyName)
	require.Equal(t, "Custom Show", res.Title)
	require.Equal(t, "2", res.Season)
	require.Equal(t, "S02", res.SeasonCode)
	require.NotNil(t, res.Plan)
	require.Equal(t, domain.ModeAuto, res.Plan.Mode)
}
