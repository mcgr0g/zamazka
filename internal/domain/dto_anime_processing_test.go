package domain_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestAnimeProcessingStatusAndEntityFields(t *testing.T) {
	require.Equal(t, domain.AnimeProcessingStatus("idle"), domain.StatusIdle)
	require.Equal(t, domain.AnimeProcessingStatus("processing"), domain.StatusProcessing)
	require.Equal(t, domain.AnimeProcessingStatus("completed"), domain.StatusCompleted)
	require.Equal(t, domain.AnimeProcessingStatus("failed"), domain.StatusFailed)

	anime := domain.Anime{
		ID:               "id-1",
		TorrentHash:      "hash-1",
		Title:            "Frieren",
		Season:           1,
		Strategy:         domain.StrategyRemux.String(),
		Mode:             domain.ModeManual.String(),
		ProcessingStatus: string(domain.StatusIdle),
		VoiceGroups:      []string{"AniDUB", "StudioBand"},
		SubtitleGroups:   []string{"Crunchyroll"},
		CustomPattern:    "[%g] %t - %e",
		PlanJSON:         `{"TorrentHash":"hash-1"}`,
	}

	require.Equal(t, "idle", anime.ProcessingStatus)
	require.Equal(t, []string{"AniDUB", "StudioBand"}, anime.VoiceGroups)
	require.Equal(t, []string{"Crunchyroll"}, anime.SubtitleGroups)
	require.Equal(t, "[%g] %t - %e", anime.CustomPattern)
	require.Equal(t, `{"TorrentHash":"hash-1"}`, anime.PlanJSON)
}

func TestExternalArtifactContracts(t *testing.T) {
	require.Equal(t, domain.ExternalArtifactKind("remux_episode"), domain.ArtifactRemuxEpisode)
	require.Equal(t, domain.ExternalArtifactKind("remux_poster"), domain.ArtifactRemuxPoster)
	require.Equal(t, domain.ExternalArtifactKind("remux_extra"), domain.ArtifactRemuxExtra)
	require.Equal(t, domain.ExternalArtifactKind("ignore_file"), domain.ArtifactIgnoreFile)
	require.Equal(t, domain.ExternalArtifactKind("poster_file"), domain.ArtifactPosterFile)
	require.Equal(t, domain.ExternalArtifactKind("nfo_file"), domain.ArtifactNFOFile)

	artifact := domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "deadbeef",
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    "/media/anime/Frieren/Season 01/Frieren - S01E01.mkv",
		SourcePath:  "/downloads/ani-raw/Frieren/01.mkv",
	}

	require.Equal(t, domain.CategoryAnime, artifact.ContentType)
	require.Equal(t, "deadbeef", artifact.TorrentHash)
	require.Equal(t, domain.ArtifactRemuxEpisode, artifact.Kind)
	require.NotEmpty(t, artifact.FilePath)
	require.NotEmpty(t, artifact.SourcePath)
}

func TestAnimeEnrichmentPlanEffectiveStrategy(t *testing.T) {
	tests := []struct {
		name     string
		plan     domain.AnimeEnrichmentPlan
		expected domain.AnimeStrategy
	}{
		{
			name: "selected overrides default flat_rename to remux",
			plan: domain.AnimeEnrichmentPlan{
				DefaultStrategy:  domain.StrategyFlatRename,
				SelectedStrategy: domain.StrategyRemux,
			},
			expected: domain.StrategyRemux,
		},
		{
			name: "selected overrides default remux to flat_rename",
			plan: domain.AnimeEnrichmentPlan{
				DefaultStrategy:  domain.StrategyRemux,
				SelectedStrategy: domain.StrategyFlatRename,
			},
			expected: domain.StrategyFlatRename,
		},
		{
			name: "empty selected falls back to default remux",
			plan: domain.AnimeEnrichmentPlan{
				DefaultStrategy: domain.StrategyRemux,
			},
			expected: domain.StrategyRemux,
		},
		{
			name: "empty selected falls back to default flat_rename",
			plan: domain.AnimeEnrichmentPlan{
				DefaultStrategy: domain.StrategyFlatRename,
			},
			expected: domain.StrategyFlatRename,
		},
		{
			name:     "both empty returns empty strategy",
			plan:     domain.AnimeEnrichmentPlan{},
			expected: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, tc.plan.EffectiveStrategy())
		})
	}

	var nilPlan *domain.AnimeEnrichmentPlan
	require.Equal(t, domain.AnimeStrategy(""), nilPlan.EffectiveStrategy())
}

func TestAnimeProcessingDTOs(t *testing.T) {
	require.Equal(t, domain.AnimeProcessState("dry_run"), domain.AnimeProcessStateDryRun)
	require.Equal(t, domain.AnimeProcessState("completed"), domain.AnimeProcessStateCompleted)
	require.Equal(t, domain.AnimeProcessState("started"), domain.AnimeProcessStateStarted)

	req := domain.AnimeProcessRequest{
		Plan: domain.AnimeEnrichmentPlan{
			TorrentHash:      "abc123",
			Title:            "One Punch Man",
			SeasonCode:       "S02",
			DefaultStrategy:  domain.StrategyFlatRename,
			SelectedStrategy: domain.StrategyRemux,
		},
		Strategy: domain.StrategyRemux,
		DryRun:   true,
	}
	require.True(t, req.DryRun)
	require.Equal(t, domain.StrategyRemux, req.Strategy)
	require.Equal(t, domain.StrategyRemux, req.Plan.EffectiveStrategy())

	res := domain.AnimeProcessResult{
		TorrentHash:         "abc123",
		Title:               "One Punch Man",
		SeasonCode:          "S02",
		Strategy:            domain.StrategyRemux,
		State:               domain.AnimeProcessStateDryRun,
		DryRun:              true,
		SourcePath:          "/downloads/ani-raw/OPM",
		TargetPath:          "/media/anime/One Punch Man/Season 02",
		TargetCategory:      "ani-ready",
		RemuxTag:            "zamazano",
		ReusedEpisodesCount: 1,
		BuildEpisodesCount:  2,
		Operations: []domain.AnimePlannedFileOp{
			{
				Kind:       "episode",
				SourcePath: "OPM/01.mkv",
				TargetPath: "/media/anime/One Punch Man/Season 02/One Punch Man - S02E01.mkv",
				ReuseReady: true,
			},
			{
				Kind:       "track",
				SourcePath: "OPM/RUS Sound/AniDUB/01.mka",
				TargetPath: "OPM/One Punch Man - S02E01.ru.AniDUB.mka",
				Language:   "ru",
				Group:      "AniDUB",
			},
			{
				Kind:       "poster",
				SourcePath: "OPM/poster.jpg",
				TargetPath: "/media/anime/One Punch Man/Season 02/poster.jpg",
			},
			{
				Kind:       "extra",
				SourcePath: "OPM/Extras/NCOP.mkv",
				TargetPath: "/media/anime/One Punch Man/Season 02/extras/NCOP.mkv",
			},
			{
				Kind:       "ignore",
				TargetPath: "/downloads/ani-raw/OPM/Fonts/.ignore",
			},
			{
				Kind:       "font",
				SourcePath: "OPM/Fonts/main.ttf",
				TargetPath: "attached",
			},
		},
		Warnings: []string{"tag assignment warning"},
	}

	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
	require.Equal(t, 1, res.ReusedEpisodesCount)
	require.Equal(t, 2, res.BuildEpisodesCount)
	require.Len(t, res.Operations, 6)
	require.True(t, res.Operations[0].ReuseReady)
	require.Equal(t, "AniDUB", res.Operations[1].Group)
	require.Equal(t, "ru", res.Operations[1].Language)
	require.Equal(t, []string{"tag assignment warning"}, res.Warnings)
}

func TestAnimeProcessingSentinelErrors(t *testing.T) {
	sentinels := []error{
		domain.ErrAnimeProcQBittorrentUnavailable,
		domain.ErrAnimeProcDownloadNotFound,
		domain.ErrAnimeProcAlreadyActive,
		domain.ErrAnimeProcSourcePathMissing,
		domain.ErrAnimeProcTargetCategoryNotSet,
		domain.ErrAnimeProcTargetOverlapsSource,
		domain.ErrAnimeProcTargetPathConflict,
		domain.ErrAnimeProcMKVMergeUnavailable,
		domain.ErrAnimeProcInsufficientDiskSpace,
		domain.ErrAnimeProcInsufficientInodes,
		domain.ErrAnimeProcNoRetryPlan,
		domain.ErrAnimeProcInvalidStrategy,
	}

	for i, err := range sentinels {
		require.NotNil(t, err)
		msg := err.Error()
		require.NotEmpty(t, msg)
		require.False(t, strings.HasSuffix(msg, "."), "error %q must not end with a period", msg)
		for _, r := range msg {
			if unicode.IsLetter(r) {
				require.True(t, unicode.IsLower(r), "error %q must be lowercase", msg)
			}
		}

		wrapped := fmt.Errorf("context: %w", err)
		require.ErrorIs(t, wrapped, err)

		for j, other := range sentinels {
			if i != j {
				require.NotErrorIs(t, err, other)
			}
		}
	}
}
