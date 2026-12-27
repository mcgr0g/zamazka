package redownload

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type stubPlannerTorrents struct {
	savePaths map[string]string
	catErr    error
}

func (*stubPlannerTorrents) GetAllDownloads(context.Context) ([]TorrentDownload, error) {
	return nil, nil
}

func (*stubPlannerTorrents) GetFiles(context.Context, string) ([]domain.InputSnapshotFile, error) {
	return nil, nil
}

func (s *stubPlannerTorrents) GetCategorySavePath(_ context.Context, cat string) (string, error) {
	if s.catErr != nil {
		return "", s.catErr
	}
	return s.savePaths[cat], nil
}

type stubMKVChecker struct {
	dirErr   error
	statuses map[string]domain.RemuxFileStatus
}

func (s *stubMKVChecker) CheckDir(context.Context, string) error { return s.dirErr }

func (s *stubMKVChecker) CheckMKV(_ context.Context, p string, _ int64) (domain.RemuxFileStatus, error) {
	if st, ok := s.statuses[p]; ok {
		return st, nil
	}
	return domain.RemuxFileMissing, nil
}

func testParsers() Parsers {
	ext := mediaparse.MediaExtensions{
		Video:     []string{"mkv", "mp4"},
		Audio:     []string{"mka"},
		Subtitles: []string{"ass", "srt"},
	}
	return Parsers{
		Movie: mediaparse.NewMovieParser([]mediaparse.ParseStrategy{
			{Name: "movie", FilePattern: "%t (%y)"},
		}, ext),
		Series: mediaparse.NewSeriesParser([]mediaparse.ParseStrategy{
			{Name: "series", FilePattern: "%t.S%sE%e.%*"},
		}, ext),
		Anime: mediaparse.NewAnimeParser([]mediaparse.ParseStrategy{
			{Name: "dash", FilePattern: "%t - %e %*"},
		}, ext, mediaparse.DefaultAnimeExtrasRules()),
	}
}

func newTestPlanner(torrents TorrentReader, mkv MKVChecker) *planner {
	return &planner{
		torrents: torrents,
		mkv:      mkv,
		parsers:  testParsers(),
		opts: Options{
			Categories: Categories{
				SeriesPending:  "sonarr",
				SeriesEnriched: "series",
				MoviePending:   "radarr",
				MovieEnriched:  "movie",
				AnimePending:   "ani-raw",
				AnimeEnriched:  "ani-ready",
			},
			ParserVersion: "p1",
			ConfigVersion: "c1",
		},
	}
}

func TestPlannerMovie(t *testing.T) {
	pl := newTestPlanner(&stubPlannerTorrents{}, nil)
	dl := &TorrentDownload{Hash: "new-m", SavePath: "/dl/movie"}
	cand := &domain.RedownloadHistoryCandidate{
		Key:         domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k1"},
		TorrentHash: "old-m",
		Revision:    "r1",
		Title:       "Dune",
		Year:        "2021",
		Fact:        domain.EnrichmentFact{MovieVersion: "IMAX"},
	}

	t.Run("single video builds plan preserving movie version", func(t *testing.T) {
		files := []domain.InputSnapshotFile{{Path: "Dune.2021.mkv", Size: 2000}}
		res, err := pl.buildPlanFromCandidate(t.Context(), domain.CategoryKino, dl, files, cand)
		require.NoError(t, err)
		require.Empty(t, res.BlockReason)
		require.NotNil(t, res.MoviePlan)
		require.Equal(t, "Dune (2021) - IMAX.mkv", res.MoviePlan.TargetName)
		require.NotNil(t, res.MoviePlan.ReplaceHistory)
		require.Equal(t, "old-m", res.MoviePlan.ReplaceHistory.OldHash)
	})

	t.Run("multiple videos trigger BlockMovieMultipleVideos", func(t *testing.T) {
		files := []domain.InputSnapshotFile{
			{Path: "Dune.Theatrical.mkv", Size: 2000},
			{Path: "Dune.Extended.mkv", Size: 2500},
		}
		res, err := pl.buildPlanFromCandidate(t.Context(), domain.CategoryKino, dl, files, cand)
		require.NoError(t, err)
		require.Equal(t, domain.BlockMovieMultipleVideos, res.BlockReason)
		require.Nil(t, res.MoviePlan)
	})
}

func TestPlannerSeries(t *testing.T) {
	pl := newTestPlanner(&stubPlannerTorrents{}, nil)
	dl := &TorrentDownload{Hash: "new-s", SavePath: "/dl/series"}
	cand := &domain.RedownloadHistoryCandidate{
		Key:           domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s1"},
		TorrentHash:   "old-s",
		Revision:      "r1",
		Title:         "Severance",
		CustomPattern: "%t_ep%e.mkv",
		Fact:          domain.EnrichmentFact{Summary: domain.HistorySummaryData{Title: "Severance", Subtitle: "S02"}},
	}

	t.Run("applies custom pattern from post-actions", func(t *testing.T) {
		files := []domain.InputSnapshotFile{
			{Path: "Show/sev_ep01.mkv", Size: 100},
			{Path: "Show/sev_ep02.mkv", Size: 200},
		}
		res, err := pl.buildPlanFromCandidate(t.Context(), domain.CategorySerial, dl, files, cand)
		require.NoError(t, err)
		require.Empty(t, res.BlockReason)
		require.NotNil(t, res.SeriesPlan)
		require.Equal(t, "S02", res.SeriesPlan.SeasonCode)
		require.Equal(t, "Severance - S02E01.mkv", res.SeriesPlan.FirstTargetName)
		require.Equal(t, "Severance - S02E02.mkv", res.SeriesPlan.LastTargetName)
		require.Equal(t, "Show/Severance - S02E01.mkv", res.SeriesPlan.Changes[0].TargetPath)
	})

	t.Run("unmatched new file blocks with BlockPatternMismatch", func(t *testing.T) {
		files := []domain.InputSnapshotFile{
			{Path: "Show/sev_ep01.mkv", Size: 100},
			{Path: "Show/weird_special.mkv", Size: 200},
		}
		res, err := pl.buildPlanFromCandidate(t.Context(), domain.CategorySerial, dl, files, cand)
		require.NoError(t, err)
		require.Equal(t, domain.BlockPatternMismatch, res.BlockReason)
	})
}

func TestPlannerAnimeFlatRenameAndRemux(t *testing.T) {
	mediaDir := filepath.FromSlash("/media/ani-ready")
	rawDir := filepath.FromSlash("/dl/ani-raw")
	torrents := &stubPlannerTorrents{savePaths: map[string]string{"ani-ready": mediaDir}}

	ep1Target := filepath.Join(mediaDir, "Frieren", "Season 01", "Frieren - S01E01.mkv")
	ep2Target := filepath.Join(mediaDir, "Frieren", "Season 01", "Frieren - S01E02.mkv")
	mkv := &stubMKVChecker{
		statuses: map[string]domain.RemuxFileStatus{
			ep1Target: domain.RemuxFileIntact,
			ep2Target: domain.RemuxFileCorrupted,
		},
	}
	pl := newTestPlanner(torrents, mkv)

	oldPlan := domain.AnimeEnrichmentPlan{
		TorrentHash:      "old-a",
		Title:            "Frieren",
		SeasonCode:       "S01",
		SelectedStrategy: domain.StrategyRemux,
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "Frieren [1-2]/Frieren - 01 [1080p].mkv",
				BaseTargetName: "Frieren - S01E01", RemuxTargetName: "Frieren - S01E01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka"},
				},
			},
			{
				EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: "Frieren [1-2]/Frieren - 02 [1080p].mkv",
				BaseTargetName: "Frieren - S01E02", RemuxTargetName: "Frieren - S01E02.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka"},
				},
			},
		},
		Snapshot: domain.BuildInputSnapshot("old-a", []domain.InputSnapshotFile{
			{Path: "Frieren [1-2]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
			{Path: "Frieren [1-2]/Frieren - 02 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
		}, "p1", "c1"),
	}
	oldPlanBytes, err := json.Marshal(oldPlan)
	require.NoError(t, err)

	cand := &domain.RedownloadHistoryCandidate{
		Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"},
		TorrentHash: "old-a",
		Revision:    "r1",
		Title:       "Frieren",
		Season:      1,
		Strategy:    domain.StrategyRemux,
		VoiceGroups: []string{"StudioBand"},
		PlanJSON:    string(oldPlanBytes),
		Artifacts: []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "old-a", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Target, Identity: domain.FileIdentity{Size: 5000}},
			{ContentType: domain.CategoryAnime, TorrentHash: "old-a", Kind: domain.ArtifactRemuxEpisode, FilePath: ep2Target, Identity: domain.FileIdentity{Size: 5000}},
		},
	}

	t.Run("remux reuses intact ep1, rebuilds size-changed ep2 and builds new ep3", func(t *testing.T) {
		files := []domain.InputSnapshotFile{
			{Path: "Frieren [1-3]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
			{Path: "Frieren [1-3]/Frieren - 02 [1080p].mkv", Size: 1200}, // size changed!
			{Path: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
			{Path: "Frieren [1-3]/Frieren - 03 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 03 [1080p].mka", Size: 100},
		}
		res, buildErr := pl.buildPlanFromCandidate(t.Context(), domain.CategoryAnime, &TorrentDownload{Hash: "new-a", SavePath: rawDir}, files, cand)
		require.NoError(t, buildErr)
		require.Empty(t, res.BlockReason)
		require.Equal(t, 1, res.RemuxReuseCount)
		require.Equal(t, 2, res.RemuxBuildCount)
		require.Equal(t, 1, res.RemuxSizeChanged)
		require.Equal(t, 1, res.RemuxNewEpisodes)
		require.True(t, res.AnimePlan.Episodes[0].ReuseReady)
		require.False(t, res.AnimePlan.Episodes[1].ReuseReady)
		require.False(t, res.AnimePlan.Episodes[2].ReuseReady)
	})

	t.Run("remux blocks when source directory overlaps target category", func(t *testing.T) {
		files := []domain.InputSnapshotFile{
			{Path: "Frieren [1-2]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
		}
		res, buildErr := pl.buildPlanFromCandidate(t.Context(), domain.CategoryAnime, &TorrentDownload{Hash: "new-a", SavePath: mediaDir}, files, cand)
		require.NoError(t, buildErr)
		require.Equal(t, domain.BlockRemuxTargetOverlap, res.BlockReason)
	})

	t.Run("missing selected voice group blocks with BlockMissingAnimeGroup", func(t *testing.T) {
		flatCand := *cand
		flatCand.Strategy = domain.StrategyFlatRename
		files := []domain.InputSnapshotFile{
			{Path: "Frieren [1-2]/Frieren - 01 [1080p].mkv", Size: 1000},
		}
		res, buildErr := pl.buildPlanFromCandidate(t.Context(), domain.CategoryAnime, &TorrentDownload{Hash: "new-a", SavePath: mediaDir}, files, &flatCand)
		require.NoError(t, buildErr)
		require.Equal(t, domain.BlockMissingAnimeGroup, res.BlockReason)
		require.Contains(t, res.BlockDetail, "StudioBand")
	})

	t.Run("flat rename keeps selected group and puts unselected tracks into SkippedFiles", func(t *testing.T) {
		flatCand := *cand
		flatCand.Strategy = domain.StrategyFlatRename
		flatCand.VoiceGroups = []string{"StudioBand"}
		flatCand.SubtitleGroups = nil
		files := []domain.InputSnapshotFile{
			{Path: "Frieren [1-2]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
			{Path: "Frieren [1-2]/RUS Sound/OtherGroup/Frieren - 01 [1080p].mka", Size: 120},
			{Path: "Frieren [1-2]/RUS Subs/FanSub/Frieren - 01 [1080p].ass", Size: 50},
		}
		res, buildErr := pl.buildPlanFromCandidate(t.Context(), domain.CategoryAnime, &TorrentDownload{Hash: "new-a", SavePath: mediaDir}, files, &flatCand)
		require.NoError(t, buildErr)
		require.Empty(t, res.BlockReason)
		require.NotNil(t, res.AnimePlan)
		require.Len(t, res.AnimePlan.Episodes, 1)
		require.Len(t, res.AnimePlan.Episodes[0].Tracks, 1)
		require.Equal(t, "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", res.AnimePlan.Episodes[0].Tracks[0].SourcePath)
		require.Equal(t, []string{
			"Frieren [1-2]/RUS Sound/OtherGroup/Frieren - 01 [1080p].mka",
			"Frieren [1-2]/RUS Subs/FanSub/Frieren - 01 [1080p].ass",
		}, res.AnimePlan.SkippedFiles)
	})
}
