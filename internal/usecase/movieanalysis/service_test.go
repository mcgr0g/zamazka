package movieanalysis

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

func testParser() *mediaparse.MovieParser {
	return mediaparse.NewMovieParser(
		[]mediaparse.ParseStrategy{
			{
				Name:          "Jellyfin",
				FolderPattern: "%t (%y)",
				FilePattern:   "%t (%y)",
			},
			{
				Name:        "DotRelease",
				FilePattern: "%t.%y.%v.%*",
			},
		},
		mediaparse.MediaExtensions{
			Video:     []string{".mkv", ".mp4"},
			Audio:     []string{".ac3"},
			Subtitles: []string{".srt"},
		},
	)
}

func TestService_AnalyzeMovie_ConnectionAndNotFoundErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil reader returns domain.ErrAnalysisQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		svc := NewService(nil, testParser())
		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "abc"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})

	t.Run("reader unavailable error propagates without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisQBittorrentUnavailable}
		svc := NewService(reader, testParser())
		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "abc"})
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
		require.Nil(t, res.Plan)
	})

	t.Run("download not found error propagates", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{downloadErr: domain.ErrAnalysisDownloadNotFound}
		svc := NewService(reader, testParser())
		_, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "missing"})
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
	})
}

func TestService_AnalyzeMovie_ThreeStatesAndReadOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("success ignores non-media and builds jellyfin plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h1",
				Name:     "Dune (2021)",
				Category: "radarr",
				Size:     5000,
			},
			files: []TorrentFile{
				{Name: "Dune (2021)/Dune (2021).mkv", Size: 4800},
				{Name: "Dune (2021)/ru.srt", Size: 100},
				{Name: "Dune (2021)/poster.jpg", Size: 50},
				{Name: "Dune (2021)/info.nfo", Size: 50},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h1"})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateSuccess, res.State)
		require.Equal(t, "Dune", res.Title)
		require.Equal(t, "2021", res.Year)
		require.Equal(t, "%t (%y)", res.MatchedPattern)
		require.Equal(t, "%t (%y)", res.EditablePattern)
		require.Len(t, res.AuxiliaryMediaFiles, 1)
		require.Len(t, res.IgnoredNonMediaFiles, 2)
		require.Len(t, res.AllFiles, 4)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Dune (2021).mkv", res.Plan.TargetName)
		require.Len(t, res.Plan.Changes, 1)
		require.Equal(t, "Dune (2021)/Dune (2021).mkv", res.Plan.Changes[0].SourcePath)
		require.Equal(t, "Dune (2021)/Dune (2021).mkv", res.Plan.Changes[0].TargetPath)
		require.Equal(t, []string{"GetDownload:h1", "GetFiles:h1"}, reader.calls)
	})

	t.Run("single-file torrent keeps rootless TargetPath", func(t *testing.T) {
		t.Parallel()

		singleParser := mediaparse.NewMovieParser(
			[]mediaparse.ParseStrategy{
				{Name: "SingleFile", FilePattern: "%t (%y)"},
			},
			mediaparse.MediaExtensions{Video: []string{".mkv"}},
		)
		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-single", Name: "Dune (2021).mkv", Category: "radarr", Size: 4800},
			files: []TorrentFile{
				{Name: "Dune (2021).mkv", Size: 4800},
			},
		}
		svc := NewService(reader, singleParser)

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-single"})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateSuccess, res.State)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Dune (2021).mkv", res.Plan.TargetName)
		require.Len(t, res.Plan.Changes, 1)
		require.Equal(t, "Dune (2021).mkv", res.Plan.Changes[0].TargetPath)
	})

	t.Run("MetadataSubmitted clears auto-extracted version and year", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-clear", Name: "Blade.Runner.1982.Final", Category: "radarr"},
			files:    []TorrentFile{{Name: "Blade.Runner.1982.Final.BDRip.mkv", Size: 4000}},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:       "h-clear",
			MetadataSubmitted: true,
			Title:             "Blade Runner",
			Year:              "1982",
			Version:           "",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateSuccess, res.State)
		require.Equal(t, "", res.Version)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Blade Runner (1982).mkv", res.Plan.TargetName)
	})

	t.Run("incomplete download sets IsIncomplete and warning without breaking success", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-inc", Name: "Dune (2021)", Category: "radarr", Progress: 0.42, State: "downloading"},
			files:    []TorrentFile{{Name: "Dune (2021)/Dune (2021).mkv", Size: 4800}},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-inc"})
		require.NoError(t, err)
		require.True(t, res.IsIncomplete)
		require.Equal(t, domain.MovieAnalysisStateSuccess, res.State)
		require.NotEmpty(t, res.Warnings)
		require.NotNil(t, res.Plan)
	})

	t.Run("equal-sized competing videos pick lexicographically first path", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-tie", Name: "Blade.Runner", Category: "radarr"},
			files: []TorrentFile{
				{Name: "Blade.Runner.1982.Theatrical.BDRip.mkv", Size: 3000},
				{Name: "Blade.Runner.1982.Final.BDRip.mkv", Size: 3000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-tie"})
		require.NoError(t, err)
		require.Equal(t, "Blade.Runner.1982.Final.BDRip.mkv", res.SelectedMainFile)
	})

	t.Run("collision with existing file blocks plan generation", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-col", Name: "Movie", Category: "radarr"},
			files: []TorrentFile{
				{Name: "Movie.2021.mkv", Size: 4000},
				{Name: "Movie (2021).mkv", Size: 2000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:      "h-col",
			ManualSubmitted:  true,
			Pattern:          "%t.%y",
			Title:            "Movie",
			Year:             "2021",
			SelectedMainFile: "Movie.2021.mkv",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.Contains(t, res.PlanUnavailableReason, "конфликтует")
		require.NotEmpty(t, res.Conflicts)
	})

	t.Run("invalid year and symbol-only title report conflicts without plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-val", Name: "Movie", Category: "radarr"},
			files:    []TorrentFile{{Name: "Movie (2021).mkv", Size: 4000}},
		}
		svc := NewService(reader, testParser())

		resBadYear, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:     "h-val",
			ManualSubmitted: true,
			Pattern:         "%t (%y)",
			Title:           "Movie",
			Year:            "abc",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, resBadYear.State)
		require.Nil(t, resBadYear.Plan)
		require.NotEmpty(t, resBadYear.Conflicts)

		resBadTitle, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:     "h-val",
			ManualSubmitted: true,
			Pattern:         "%t (%y)",
			Title:           ":::",
			Year:            "2021",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, resBadTitle.State)
		require.Nil(t, resBadTitle.Plan)
		require.NotEmpty(t, resBadTitle.Conflicts)
	})

	t.Run("conflicts when multiple recognized and unrecognized videos exist", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h2", Name: "Blade.Runner", Category: "radarr"},
			files: []TorrentFile{
				{Name: "Blade.Runner.1982.Theatrical.BDRip.mkv", Size: 2000},
				{Name: "Blade.Runner.1982.Final.BDRip.mkv", Size: 4500},
				{Name: "Extras/Trailer.mp4", Size: 300},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h2"})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, res.State)
		require.Len(t, res.RecognizedVideos, 2)
		require.Len(t, res.UnrecognizedVideos, 1)
		require.Equal(t, "Blade.Runner.1982.Final.BDRip.mkv", res.SelectedMainFile)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Blade Runner (1982) - Final.mkv", res.Plan.TargetName)
		require.Equal(t, []string{
			"Blade.Runner.1982.Theatrical.BDRip.mkv",
			"Extras/Trailer.mp4",
		}, res.Plan.SkippedFiles)
	})

	t.Run("unrecognized falls back to first strategy pattern with nil plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h3", Name: "Mystery", Category: "radarr"},
			files: []TorrentFile{
				{Name: "random_rip_file.mkv", Size: 3000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h3"})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateUnrecognized, res.State)
		require.Equal(t, "%t (%y)", res.EditablePattern)
		require.Empty(t, res.MatchedPattern)
		require.Equal(t, "random_rip_file.mkv", res.SampleFile)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
	})

	t.Run("incomplete recognition without year enters conflicts with warning and plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h-noyear", Name: "Alien - Directors Cut", Category: "radarr"},
			files: []TorrentFile{
				{Name: "Alien - Directors Cut.mkv", Size: 3000},
			},
		}
		parser := mediaparse.NewMovieParser(
			[]mediaparse.ParseStrategy{{Name: "TitleAndVersion", FilePattern: "%t - %v"}},
			mediaparse.MediaExtensions{Video: []string{".mkv"}},
		)
		svc := NewService(reader, parser)

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-noyear"})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, res.State)
		require.Equal(t, "Alien", res.Title)
		require.Empty(t, res.Year)
		require.Equal(t, "Directors Cut", res.Version)
		require.NotEmpty(t, res.Warnings)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Alien - Directors Cut.mkv", res.Plan.TargetName)
	})
}

func TestService_AnalyzeMovie_ManualRecalculationAndConflictSelection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	newSvc := func() *Service {
		reader := &fakeTorrentReader{
			download: TorrentDownload{Hash: "h4", Name: "The Matrix", Category: "radarr"},
			files: []TorrentFile{
				{Name: "The Matrix - 1999 - Remastered.mkv", Size: 4000},
				{Name: "The Matrix - 1999 - Theatrical.mkv", Size: 3500},
			},
		}
		return NewService(reader, testParser())
	}

	t.Run("rejects empty pattern on manual submit", func(t *testing.T) {
		t.Parallel()

		_, err := newSvc().AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:     "h4",
			ManualSubmitted: true,
			Pattern:         "   ",
		})
		require.ErrorIs(t, err, domain.ErrAnalysisEmptyPattern)
	})

	t.Run("rejects multiple main videos", func(t *testing.T) {
		t.Parallel()

		_, err := newSvc().AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:       "h4",
			ManualSubmitted:   true,
			Pattern:           "%t - %y - %v",
			SelectedMainFiles: []string{"a.mkv", "b.mkv"},
		})
		require.ErrorIs(t, err, domain.ErrAnalysisMultipleMainVideos)
	})

	t.Run("skips all videos when __none__ is selected", func(t *testing.T) {
		t.Parallel()

		res, err := newSvc().AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:      "h4",
			ManualSubmitted:  true,
			Pattern:          "%t - %y - %v",
			SelectedMainFile: skipAllSentinel,
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, res.State)
		require.Nil(t, res.Plan)
		require.NotEmpty(t, res.PlanUnavailableReason)
	})

	t.Run("applies manual pattern and metadata override", func(t *testing.T) {
		t.Parallel()

		res, err := newSvc().AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:      "h4",
			ManualSubmitted:  true,
			Pattern:          "%t - %y - %v",
			Title:            "Матрица",
			Year:             "1999",
			Version:          "Ремастер",
			SelectedMainFile: "The Matrix - 1999 - Theatrical.mkv",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateConflicts, res.State)
		require.NotNil(t, res.Plan)
		require.Equal(t, "The Matrix - 1999 - Theatrical.mkv", res.Plan.MainSourceFile)
		require.Equal(t, "Матрица (1999) - Ремастер.mkv", res.Plan.TargetName)
		require.Equal(t, []string{"The Matrix - 1999 - Remastered.mkv"}, res.Plan.SkippedFiles)
	})

	t.Run("failed manual pattern leaves MatchedPattern empty and keeps EditablePattern", func(t *testing.T) {
		t.Parallel()

		res, err := newSvc().AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:     "h4",
			ManualSubmitted: true,
			Pattern:         "%t [%y]",
		})
		require.NoError(t, err)
		require.Equal(t, domain.MovieAnalysisStateUnrecognized, res.State)
		require.Empty(t, res.MatchedPattern)
		require.Equal(t, "%t [%y]", res.EditablePattern)
		require.Nil(t, res.Plan)
	})
}

func TestService_BuildMovieSnapshot_ExcludesSecrets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	reader := &fakeTorrentReader{
		download: TorrentDownload{
			Hash:     "deadbeef",
			Name:     "Alien (1979)",
			Category: "radarr",
			Size:     1024,
		},
		files: []TorrentFile{
			{Name: "Alien (1979)/Alien (1979).mkv", Size: 1000},
			{Name: "Alien (1979)/readme.txt", Size: 24},
		},
	}
	svc := NewService(reader, testParser())
	svc.now = func() time.Time {
		return time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	}

	snap, err := svc.BuildMovieSnapshot(ctx, domain.MovieAnalysisRequest{TorrentHash: "deadbeef"})
	require.NoError(t, err)
	require.Equal(t, domain.DiagnosticSnapshotSchemaVersion, snap.SchemaVersion)
	require.Equal(t, "deadbeef", snap.TorrentHash)
	require.Equal(t, "Alien (1979)", snap.TorrentName)
	require.Equal(t, "radarr", snap.Category)
	require.Equal(t, "Alien (1979)", snap.CommonRoot)
	require.Len(t, snap.Files, 2)
	for i := range snap.Files {
		require.NotContains(t, snap.Files[i].Path, "Alien (1979)/")
	}
	require.Len(t, snap.Rules.Strategies, 2)
	require.NotEmpty(t, snap.Rules.Placeholders)
	require.NotEmpty(t, snap.Rules.PatternNotes)

	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	body := string(raw)
	rulesIdx := strings.Index(body, `"rules":`)
	filesIdx := strings.Index(body, `"files":`)
	require.Greater(t, rulesIdx, 0)
	require.Greater(t, filesIdx, rulesIdx)
	require.NotContains(t, body, "password")
	require.NotContains(t, body, "username")
	require.NotContains(t, body, "address")
}

func TestService_AnalyzeMovie_PopulatesPlanMetadataAndInputSnapshot(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("auto mode builds versioned input snapshot and movie plan metadata without side effects", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-movie-auto",
				Name:     "Blade.Runner",
				Category: "radarr",
			},
			files: []TorrentFile{
				{Name: `\Blade\info.nfo`, Size: 50},
				{Name: "Blade/ru.srt", Size: 120},
				{Name: "Blade/Blade.Runner.1982.Final.BDRip.mkv", Size: 4500},
				{Name: "Blade/Trailer.mp4", Size: 300},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-movie-auto"})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, []string{"GetDownload:h-movie-auto", "GetFiles:h-movie-auto"}, reader.calls)

		require.Equal(t, "Blade Runner", res.Plan.Title)
		require.Equal(t, "1982", res.Plan.Year)
		require.Equal(t, domain.ModeAuto, res.Plan.Mode)
		require.Equal(t, "%t.%y.%v.%*", res.Plan.MatchedPattern)
		require.Equal(t, []string{"Blade.Runner.1982.Final.BDRip.mkv", "Final"}, res.Plan.DetectedParts)

		snap := res.Plan.Snapshot
		require.Equal(t, domain.InputSnapshotVersion, snap.Version)
		require.Equal(t, "h-movie-auto", snap.TorrentHash)
		require.NotEmpty(t, snap.ParserVersion)
		require.NotEmpty(t, snap.ConfigVersion)
		require.Len(t, snap.FilesFingerprint, 64)
		require.NoError(t, domain.ValidateInputSnapshot(&snap, "h-movie-auto"))
		require.Equal(t, []domain.InputSnapshotFile{
			{Path: "Blade/Blade.Runner.1982.Final.BDRip.mkv", Size: 4500, Kind: string(domain.MovieFileRoleMain)},
			{Path: "Blade/Trailer.mp4", Size: 300, Kind: string(domain.MovieFileRoleUnrecognized)},
			{Path: "Blade/info.nfo", Size: 50, Kind: string(domain.MovieFileRoleIgnoredNonMedia)},
			{Path: "Blade/ru.srt", Size: 120, Kind: string(domain.MovieFileRoleAuxiliaryMedia)},
		}, snap.Files)
	})

	t.Run("manual mode sets ModeManual and preserves overridden metadata in plan", func(t *testing.T) {
		t.Parallel()

		reader := &fakeTorrentReader{
			download: TorrentDownload{
				Hash:     "h-movie-manual",
				Name:     "The Matrix",
				Category: "radarr",
			},
			files: []TorrentFile{
				{Name: "The Matrix - 1999 - Theatrical.mkv", Size: 3500},
				{Name: "The Matrix - 1999 - Remastered.mkv", Size: 4000},
			},
		}
		svc := NewService(reader, testParser())

		res, err := svc.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{
			TorrentHash:      "h-movie-manual",
			ManualSubmitted:  true,
			Pattern:          "%t - %y - %v",
			Title:            "Матрица",
			Year:             "1999",
			Version:          "Ремастер",
			SelectedMainFile: "The Matrix - 1999 - Theatrical.mkv",
		})
		require.NoError(t, err)
		require.NotNil(t, res.Plan)
		require.Equal(t, "Матрица", res.Plan.Title)
		require.Equal(t, "1999", res.Plan.Year)
		require.Equal(t, domain.ModeManual, res.Plan.Mode)
		require.Equal(t, "%t - %y - %v", res.Plan.MatchedPattern)
		require.Equal(t, []string{"The Matrix - 1999 - Theatrical.mkv", "Ремастер"}, res.Plan.DetectedParts)
		require.NoError(t, domain.ValidateInputSnapshot(&res.Plan.Snapshot, "h-movie-manual"))
	})

	t.Run("fingerprint is invariant to order and separators while ConfigVersion reflects parser rules", func(t *testing.T) {
		t.Parallel()

		svcA := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-inv"},
			files: []TorrentFile{
				{Name: "Dune (2021)/Dune (2021).mkv", Size: 4800},
				{Name: "Dune (2021)/info.nfo", Size: 50},
			},
		}, testParser())
		svcB := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-inv"},
			files: []TorrentFile{
				{Name: `\Dune (2021)\info.nfo`, Size: 50},
				{Name: "///Dune (2021)/Dune (2021).mkv", Size: 4800},
			},
		}, testParser())

		resA, err := svcA.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-inv"})
		require.NoError(t, err)
		resB, err := svcB.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-inv"})
		require.NoError(t, err)
		require.NotNil(t, resA.Plan)
		require.NotNil(t, resB.Plan)
		require.Equal(t, resA.Plan.Snapshot.FilesFingerprint, resB.Plan.Snapshot.FilesFingerprint)
		require.Equal(t, resA.Plan.Snapshot.ConfigVersion, resB.Plan.Snapshot.ConfigVersion)
		require.Equal(t, []string{"Dune (2021).mkv"}, resA.Plan.DetectedParts)

		altParser := mediaparse.NewMovieParser(
			[]mediaparse.ParseStrategy{{Name: "Custom", FilePattern: "%t (%y)"}},
			mediaparse.MediaExtensions{Video: []string{".mkv"}, Audio: []string{".flac"}},
		)
		svcAlt := NewService(&fakeTorrentReader{
			download: TorrentDownload{Hash: "h-inv"},
			files: []TorrentFile{
				{Name: "Dune (2021)/Dune (2021).mkv", Size: 4800},
			},
		}, altParser)
		resAlt, err := svcAlt.AnalyzeMovie(ctx, domain.MovieAnalysisRequest{TorrentHash: "h-inv"})
		require.NoError(t, err)
		require.NotNil(t, resAlt.Plan)
		require.NotEqual(t, resA.Plan.Snapshot.ConfigVersion, resAlt.Plan.Snapshot.ConfigVersion)
	})
}
