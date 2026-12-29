package domain_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestAnalysisSentinelErrors(t *testing.T) {
	sentinels := []error{
		domain.ErrAnalysisQBittorrentUnavailable,
		domain.ErrAnalysisDownloadNotFound,
		domain.ErrAnalysisEmptyPattern,
		domain.ErrAnalysisMultipleMainVideos,
	}

	for i, err := range sentinels {
		require.NotNil(t, err)
		require.NotEmpty(t, err.Error())
		wrapped := fmt.Errorf("context: %w", err)
		require.ErrorIs(t, wrapped, err)

		for j, other := range sentinels {
			if i != j {
				require.NotErrorIs(t, err, other)
			}
		}
	}
}

func TestSeriesAnalysisConstants(t *testing.T) {
	require.Equal(t, domain.SeriesAnalysisState("success"), domain.SeriesAnalysisStateSuccess)
	require.Equal(t, domain.SeriesAnalysisState("conflicts"), domain.SeriesAnalysisStateConflicts)
	require.Equal(t, domain.SeriesAnalysisState("unrecognized"), domain.SeriesAnalysisStateUnrecognized)

	require.Equal(t, domain.SeriesFileRole("main"), domain.SeriesFileRoleMain)
	require.Equal(t, domain.SeriesFileRole("skip"), domain.SeriesFileRoleSkip)
	require.Equal(t, domain.SeriesFileRole("unrecognized"), domain.SeriesFileRoleUnrecognized)
	require.Equal(t, domain.SeriesFileRole("ignored_non_media"), domain.SeriesFileRoleIgnoredNonMedia)
	require.Equal(t, domain.SeriesFileRole("auxiliary_media"), domain.SeriesFileRoleAuxiliaryMedia)
}

func TestSeriesAnalysisContracts(t *testing.T) {
	req := domain.SeriesAnalysisRequest{
		TorrentHash:     "abc123",
		ManualSubmitted: true,
		Pattern:         "%t - S%sE%e",
		Title:           "Show",
		Season:          "2",
		EpisodeSelections: []domain.SeriesEpisodeSelection{
			{
				EpisodeNumber: 1,
				SelectedFile:  "Show/ep01.mkv",
				SelectedFiles: []string{"Show/ep01.mkv"},
			},
			{
				EpisodeNumber: 2,
				SelectedFile:  "__none__",
			},
		},
	}
	require.Equal(t, "abc123", req.TorrentHash)
	require.Len(t, req.EpisodeSelections, 2)

	res := domain.SeriesAnalysisResult{
		State:                 domain.SeriesAnalysisStateConflicts,
		TorrentHash:           "abc123",
		TorrentName:           "Show S02",
		Category:              "serial",
		TotalSize:             1024,
		TotalFiles:            2,
		IsIncomplete:          true,
		Title:                 "Show",
		Season:                "2",
		SeasonCode:            "S02",
		MatchedStrategyName:   "default",
		MatchedPattern:        "%t - S%sE%e",
		EditablePattern:       "%t - S%sE%e",
		SampleFile:            "Show/ep01.mkv",
		Warnings:              []string{"incomplete"},
		Conflicts:             []string{"missing episode 3"},
		MissingEpisodes:       []int{3},
		PlanUnavailableReason: "",
		EpisodeGroups: []domain.SeriesEpisodeGroup{
			{
				EpisodeNumber: 1,
				EpisodeCode:   "E01",
				SelectedFile:  "Show/ep01.mkv",
				TargetName:    "Show - S02E01.mkv",
				HasConflict:   false,
				Videos: []domain.SeriesFileEntry{
					{
						Path:             "Show/ep01.mkv",
						Size:             1024,
						Role:             domain.SeriesFileRoleMain,
						RoleReason:       "matched",
						ExtractedTitle:   "Show",
						ExtractedSeason:  "02",
						ExtractedEpisode: "01",
						EpisodeNumber:    1,
						HasEpisode:       true,
					},
				},
			},
		},
		Plan: &domain.SeriesRenamePlan{
			TorrentHash:     "abc123",
			Title:           "Show",
			SeasonCode:      "S02",
			MatchedPattern:  "%t - S%sE%e",
			FirstTargetName: "Show - S02E01.mkv",
			LastTargetName:  "Show - S02E01.mkv",
			RangeSummary:    "S02E01",
			PartialAssembly: true,
			MissingEpisodes: []int{3},
			Changes: []domain.SeriesRenameChange{
				{
					EpisodeNumber: 1,
					SourcePath:    "Show/ep01.mkv",
					TargetPath:    "Show/Show - S02E01.mkv",
					TargetName:    "Show - S02E01.mkv",
				},
			},
			SkippedFiles: []string{"Show/ep02_extra.mkv"},
		},
	}
	require.NotNil(t, res.Plan)
	require.Equal(t, domain.SeriesAnalysisStateConflicts, res.State)
}

func TestSeriesDiagnosticSnapshotJSON(t *testing.T) {
	ts := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	snap := domain.SeriesDiagnosticSnapshot{
		SchemaVersion:   domain.DiagnosticSnapshotSchemaVersion,
		GeneratedAt:     ts,
		TorrentHash:     "abc123",
		TorrentName:     "Show S01",
		Category:        "serial",
		State:           domain.SeriesAnalysisStateConflicts,
		CommonRoot:      "Show",
		Warnings:        []string{"warn1"},
		Conflicts:       []string{"conflict1"},
		Errors:          []string{"err1"},
		MissingEpisodes: []int{2},
		Rules: domain.SeriesSnapshotRules{
			ActivePattern:  "%* %e.%*",
			MatchedPattern: "%* %e.%*",
			Strategies: []domain.SeriesSnapshotStrategy{
				{
					Name:          "strat1",
					FolderPattern: "%t S%s",
					FilePattern:   "%* %e.%*",
				},
			},
			Extensions: domain.SeriesSnapshotExtensions{
				Video:     []string{".mkv"},
				Audio:     []string{".mka"},
				Subtitles: []string{".ass"},
			},
			Placeholders: domain.SeriesSnapshotPlaceholders(),
			PatternNotes: domain.SeriesSnapshotPatternNotes(),
		},
		DirectorySamples: []domain.SnapshotDirectorySample{
			{
				Dir:     ".",
				Role:    "main",
				Ext:     ".mkv",
				Count:   1,
				Samples: []string{"ep01.mkv"},
			},
		},
		Files: []domain.SeriesSnapshotFile{
			{
				Path: "ep01.mkv",
				Size: 512,
				Role: domain.SeriesFileRoleMain,
			},
		},
	}

	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	rawStr := string(raw)

	rulesIdx := strings.Index(rawStr, `"rules":`)
	samplesIdx := strings.Index(rawStr, `"directory_samples":`)
	filesIdx := strings.Index(rawStr, `"files":`)
	require.Greater(t, rulesIdx, 0)
	require.Greater(t, samplesIdx, rulesIdx)
	require.Greater(t, filesIdx, samplesIdx)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))

	require.Equal(t, float64(domain.DiagnosticSnapshotSchemaVersion), decoded["schema_version"])
	require.Equal(t, "abc123", decoded["torrent_hash"])
	require.Equal(t, "Show S01", decoded["torrent_name"])
	require.Equal(t, "serial", decoded["category"])
	require.Equal(t, "conflicts", decoded["state"])
	require.Equal(t, "Show", decoded["common_root"])
	require.Contains(t, decoded, "generated_at")
	require.Contains(t, decoded, "files")
	require.Contains(t, decoded, "rules")
	require.Contains(t, decoded, "directory_samples")
	require.Contains(t, decoded, "warnings")
	require.Contains(t, decoded, "conflicts")
	require.Contains(t, decoded, "missing_episodes")
	require.Contains(t, decoded, "errors")
	require.NotContains(t, decoded, "plan_unavailable_reason")

	rulesMap, ok := decoded["rules"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, rulesMap, "placeholders")
	require.Contains(t, rulesMap, "pattern_notes")

	// Убедиться, что секреты и поля подключения не присутствуют в JSON.
	for _, forbidden := range []string{"password", "username", "url", "host", "token", "secret"} {
		require.NotContains(t, decoded, forbidden)
	}
}
