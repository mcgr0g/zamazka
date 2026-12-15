package movieanalysis

import (
	"context"
	"encoding/json"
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
				HasRootFolder: true,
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
		require.Equal(t, []string{"GetDownload:h1", "GetFiles:h1"}, reader.calls)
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
	require.Equal(t, "deadbeef", snap.TorrentHash)
	require.Equal(t, "Alien (1979)", snap.TorrentName)
	require.Equal(t, "radarr", snap.Category)
	require.Len(t, snap.Files, 2)
	require.Len(t, snap.Rules.Strategies, 2)

	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	body := string(raw)
	require.NotContains(t, body, "password")
	require.NotContains(t, body, "username")
	require.NotContains(t, body, "address")
}
