package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/app"
	"zamazka/internal/infra/config"
	"zamazka/internal/mediaparse"
)

type localSnapshotInput struct {
	TorrentName string `json:"torrent_name"`
	Category    string `json:"category"`
	CommonRoot  string `json:"common_root"`
	Files       []struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	} `json:"files"`
}

type localSnapshotExpected struct {
	Title          string   `json:"title"`
	Season         string   `json:"season"`
	Year           string   `json:"year"`
	Episodes       []int    `json:"episodes"`
	EpisodesCount  int      `json:"episodes_count"`
	VoiceGroups    []string `json:"voice_groups"`
	SubtitleGroups []string `json:"subtitle_groups"`
	AllowUnrec     bool     `json:"allow_unrecognized"`
}

func TestLocalSnapshots(t *testing.T) {
	localRoot, err := filepath.Abs(filepath.Join("..", "..", "testdata", "local"))
	require.NoError(t, err)

	cfg := loadLocalSnapshotConfig(t)
	runLocalSnapshotSuite(t, localRoot, cfg)
}

func TestLocalSnapshotRunner_AnimeWithAndWithoutExpected(t *testing.T) {
	root := t.TempDir()
	animeDir := filepath.Join(root, "anime")
	require.NoError(t, os.MkdirAll(animeDir, 0o700))

	snapshotJSON := `{
  "torrent_name": "Gamma Show [720p]",
  "category": "ani-raw",
  "state": "unrecognized",
  "files": [
    {"path": "Gamma Show [720p]/[rip] Gamma Show - 01 [720p].mkv", "size": 1000},
    {"path": "Gamma Show [720p]/[rip] Gamma Show - 08v2 [720p].mkv", "size": 1000},
    {"path": "Gamma Show [720p]/Sound TeamC/[rip] Gamma Show - 01 [720p].ogg", "size": 100},
    {"path": "Gamma Show [720p]/Sound TeamC/[rip] Gamma Show - 08v2 [720p].ogg", "size": 100},
    {"path": "Gamma Show [720p]/Sub TeamA/[rip] Gamma Show - 01 [720p].ass", "size": 10},
    {"path": "Gamma Show [720p]/Sub TeamA/[rip] Gamma Show - 08v2 [720p].ass", "size": 10}
  ],
  "warnings": ["ignored diagnostic field"]
}`
	expectedJSON := `{
  "title": "Gamma Show",
  "episodes": [1, 8],
  "voice_groups": ["Sound TeamC"],
  "subtitle_groups": ["Sub TeamA"]
}`

	// Snapshot without sidecar .expected.json (basic smoke check).
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "basic.json"), []byte(snapshotJSON), 0o600))
	// Snapshot with sidecar .expected.json (exact assertions).
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "strict.json"), []byte(snapshotJSON), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "strict.expected.json"), []byte(expectedJSON), 0o600))

	cfg := loadEmbeddedConfigForSnapshotTest(t)
	runLocalSnapshotSuite(t, root, cfg)
}

func TestLocalSnapshotRunner_V2CommonRootSnapshots(t *testing.T) {
	root := t.TempDir()
	animeDir := filepath.Join(root, "anime")
	require.NoError(t, os.MkdirAll(animeDir, 0o700))

	tvSeasonSnapshot := `{
  "schema_version": 2,
  "torrent_name": "Delta Show TV-2",
  "category": "ani-raw",
  "common_root": "Delta Show TV-2",
  "state": "success",
  "files": [
    {"path": "Delta Show TV-2 01.mkv", "size": 1000},
    {"path": "Delta Show TV-2 02.mkv", "size": 1000}
  ]
}`
	tvSeasonExpected := `{
  "title": "Delta Show",
  "season": "2",
  "episodes": [1, 2]
}`

	beatriceSnapshot := `{
  "schema_version": 2,
  "torrent_name": "[Beatrice-Raws] Slime [BDRip 1920x1080 HEVC FLAC]_rev",
  "category": "ani-raw",
  "common_root": "[Beatrice-Raws] Slime [BDRip 1920x1080 HEVC FLAC]_rev",
  "state": "conflicts",
  "files": [
    {"path": "[Beatrice-Raws] Slime 01 [BDRip 1920x1080 HEVC FLAC].mkv", "size": 1000},
    {"path": "RUS Sound/AniLibria/[Beatrice-Raws] Slime 01 [BDRip 1920x1080 HEVC FLAC].AniLibria.mka", "size": 100},
    {"path": "SP/[Beatrice-Raws] Slime SP Veldora [BDRip 1920x1080 HEVC FLAC].mkv", "size": 500}
  ]
}`
	beatriceExpected := `{
  "title": "Slime",
  "episodes": [1],
  "voice_groups": ["AniLibria"]
}`

	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "tv_v2.json"), []byte(tvSeasonSnapshot), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "tv_v2.expected.json"), []byte(tvSeasonExpected), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "beatrice_v2.json"), []byte(beatriceSnapshot), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(animeDir, "beatrice_v2.expected.json"), []byte(beatriceExpected), 0o600))

	cfg := loadEmbeddedConfigForSnapshotTest(t)
	runLocalSnapshotSuite(t, root, cfg)
}

func loadLocalSnapshotConfig(t *testing.T) *config.Config {
	t.Helper()

	repoConfigDir, err := filepath.Abs(filepath.Join("..", "..", "config"))
	require.NoError(t, err)
	if _, statErr := os.Stat(filepath.Join(repoConfigDir, "config.toml")); statErr == nil {
		t.Setenv("CONFIG_DIR", repoConfigDir)
		cfg, loadErr := config.Load()
		require.NoError(t, loadErr)
		return cfg
	}

	return loadEmbeddedConfigForSnapshotTest(t)
}

func loadEmbeddedConfigForSnapshotTest(t *testing.T) *config.Config {
	t.Helper()

	t.Chdir(t.TempDir())
	t.Setenv("CONFIG_DIR", "")
	cfg, err := config.Load()
	require.NoError(t, err)
	return cfg
}

func runLocalSnapshotSuite(t *testing.T, localRoot string, cfg *config.Config) {
	t.Helper()

	animeParser := app.NewAnimeParser(cfg)
	seriesParser := app.NewSeriesParser(cfg)
	movieParser := app.NewMovieParser(cfg)

	for _, kind := range []string{"anime", "series", "movie"} {
		dir := filepath.Join(localRoot, kind)
		snapshots := listLocalSnapshotFiles(t, dir)
		for _, path := range snapshots {
			relName := kind + "/" + filepath.Base(path)
			t.Run(relName, func(t *testing.T) {
				snap := readLocalSnapshot(t, path)
				exp := readOptionalLocalExpected(t, path)

				switch kind {
				case "anime":
					verifyAnimeLocalSnapshot(t, animeParser, snap, exp)
				case "series":
					verifySeriesLocalSnapshot(t, seriesParser, snap, exp)
				case "movie":
					verifyMovieLocalSnapshot(t, movieParser, snap, exp)
				}
			})
		}
	}
}

func listLocalSnapshotFiles(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)

	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".expected.json") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

func readLocalSnapshot(t *testing.T, path string) localSnapshotInput {
	t.Helper()

	//nolint:gosec // G304: путь к локальной тестовой фикстуре из testdata/local
	raw, err := os.ReadFile(path)
	require.NoError(t, err)

	var snap localSnapshotInput
	require.NoError(t, json.Unmarshal(raw, &snap))
	return snap
}

func readOptionalLocalExpected(t *testing.T, snapshotPath string) *localSnapshotExpected {
	t.Helper()

	expectedPath := strings.TrimSuffix(snapshotPath, ".json") + ".expected.json"
	//nolint:gosec // G304: путь к локальной тестовой фикстуре ожиданий из testdata/local
	raw, err := os.ReadFile(expectedPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)

	var exp localSnapshotExpected
	require.NoError(t, json.Unmarshal(raw, &exp))
	return &exp
}

func snapshotPaths(snap localSnapshotInput) []string {
	commonRoot := strings.Trim(strings.ReplaceAll(strings.TrimSpace(snap.CommonRoot), "\\", "/"), "/")
	prefix := ""
	if commonRoot != "" {
		prefix = commonRoot + "/"
	}

	paths := make([]string, 0, len(snap.Files))
	for _, f := range snap.Files {
		p := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/"), "/")
		if prefix != "" && !strings.HasPrefix(p, prefix) {
			p = prefix + p
		}
		paths = append(paths, p)
	}
	return paths
}

func verifyAnimeLocalSnapshot(t *testing.T, parser *mediaparse.AnimeParser, snap localSnapshotInput, exp *localSnapshotExpected) {
	t.Helper()

	classified := parser.ClassifyAnimeFiles(snapshotPaths(snap))
	outcome := parser.ParseAnimeWithStrategies(classified, snap.TorrentName)

	title, season := "", ""
	episodes := make([]int, 0, len(outcome.MatchedVideos))
	for _, v := range outcome.MatchedVideos {
		if title == "" && v.Title != "" {
			title = v.Title
		}
		if season == "" && v.HasSeason {
			season = v.Season
		}
		episodes = append(episodes, v.EpisodeNum)
	}
	sort.Ints(episodes)

	voiceGroups := uniqueSortedGroups(outcome.MatchedAudio)
	subGroups := uniqueSortedGroups(outcome.MatchedSubtitles)

	t.Logf("anime %q: strategy=%q pattern=%q title=%q season=%q videos=%d audio_groups=%v sub_groups=%v extra_v=%d unrec=%d",
		snap.TorrentName, outcome.MatchedStrategyName, outcome.MatchedPattern, title, season,
		len(outcome.MatchedVideos), voiceGroups, subGroups, len(classified.ExtraVideos), len(outcome.UnrecognizedMedia))

	require.NotEmpty(t, outcome.MatchedVideos, "expected at least one matched anime video")
	if exp == nil || !exp.AllowUnrec {
		require.Empty(t, outcome.UnrecognizedMedia, "unexpected unrecognized anime media: %v", outcome.UnrecognizedMedia)
	}
	if exp == nil {
		return
	}
	if exp.Title != "" {
		require.Equal(t, exp.Title, title)
	}
	if exp.Season != "" {
		require.Equal(t, exp.Season, season)
	}
	if len(exp.Episodes) > 0 {
		require.Equal(t, exp.Episodes, episodes)
	}
	if exp.EpisodesCount > 0 {
		require.Len(t, outcome.MatchedVideos, exp.EpisodesCount)
	}
	if len(exp.VoiceGroups) > 0 {
		require.Equal(t, exp.VoiceGroups, voiceGroups)
	}
	if len(exp.SubtitleGroups) > 0 {
		require.Equal(t, exp.SubtitleGroups, subGroups)
	}
}

func verifySeriesLocalSnapshot(t *testing.T, parser *mediaparse.SeriesParser, snap localSnapshotInput, exp *localSnapshotExpected) {
	t.Helper()

	classified := parser.ClassifyFiles(snapshotPaths(snap))
	outcome := parser.ParseSeriesWithStrategies(classified.VideoFiles)

	title, season := "", ""
	episodes := make([]int, 0, len(outcome.MatchedVideos))
	for _, v := range outcome.MatchedVideos {
		if title == "" && v.Title != "" {
			title = v.Title
		}
		if season == "" && v.HasSeason {
			season = v.Season
		}
		episodes = append(episodes, v.EpisodeNum)
	}
	sort.Ints(episodes)

	t.Logf("series %q: strategy=%q pattern=%q title=%q season=%q videos=%d unrec=%d",
		snap.TorrentName, outcome.MatchedStrategyName, outcome.MatchedPattern, title, season,
		len(outcome.MatchedVideos), len(outcome.UnrecognizedVideos))

	require.NotEmpty(t, outcome.MatchedVideos, "expected at least one matched series video")
	if exp == nil || !exp.AllowUnrec {
		require.Empty(t, outcome.UnrecognizedVideos, "unexpected unrecognized series videos: %v", outcome.UnrecognizedVideos)
	}
	if exp == nil {
		return
	}
	if exp.Title != "" {
		require.Equal(t, exp.Title, title)
	}
	if exp.Season != "" {
		require.Equal(t, exp.Season, season)
	}
	if len(exp.Episodes) > 0 {
		require.Equal(t, exp.Episodes, episodes)
	}
	if exp.EpisodesCount > 0 {
		require.Len(t, outcome.MatchedVideos, exp.EpisodesCount)
	}
}

func verifyMovieLocalSnapshot(t *testing.T, parser *mediaparse.MovieParser, snap localSnapshotInput, exp *localSnapshotExpected) {
	t.Helper()

	classified := parser.ClassifyMovieFiles(snapshotPaths(snap))
	outcome := parser.ParseMovieWithStrategies(classified.VideoFiles)

	title, year := "", ""
	for _, v := range outcome.MatchedVideos {
		if title == "" && v.Title != "" {
			title = v.Title
		}
		if year == "" && v.Year != "" {
			year = v.Year
		}
	}

	t.Logf("movie %q: strategy=%q pattern=%q title=%q year=%q videos=%d unrec=%d",
		snap.TorrentName, outcome.MatchedStrategyName, outcome.MatchedPattern, title, year,
		len(outcome.MatchedVideos), len(outcome.UnrecognizedVideos))

	require.NotEmpty(t, outcome.MatchedVideos, "expected at least one matched movie video")
	if exp == nil || !exp.AllowUnrec {
		require.Empty(t, outcome.UnrecognizedVideos, "unexpected unrecognized movie videos: %v", outcome.UnrecognizedVideos)
	}
	if exp == nil {
		return
	}
	if exp.Title != "" {
		require.Equal(t, exp.Title, title)
	}
	if exp.Year != "" {
		require.Equal(t, exp.Year, year)
	}
}

func uniqueSortedGroups(matches []mediaparse.AnimeMediaMatch) []string {
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if m.GroupName == "" {
			continue
		}
		if _, ok := seen[m.GroupName]; ok {
			continue
		}
		seen[m.GroupName] = struct{}{}
		out = append(out, m.GroupName)
	}
	sort.Strings(out)
	return out
}
