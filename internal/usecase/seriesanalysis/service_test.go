package seriesanalysis

import (
	"context"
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

func testParser() *mediaparse.SeriesParser {
	return mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Jellyfin",
				HasRootFolder: true,
				FolderPattern: "%t S%s",
				FilePattern:   "%t S%sE%e.%*",
			},
			{
				Name:        "DotRelease",
				FilePattern: "%t.S%sE%e.%*",
			},
			{
				Name:          "AnimeFolder",
				HasRootFolder: true,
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
