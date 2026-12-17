package domain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestApplyDomainPlanAndEntityExtensions(t *testing.T) {
	snap := domain.BuildInputSnapshot("h1", []domain.InputSnapshotFile{
		{Path: "Movie/Matrix.1999.mkv", Size: 1024, Kind: "main"},
	}, "v1", "cfg1")

	moviePlan := domain.MovieRenamePlan{
		TorrentHash:    "h1",
		MainSourceFile: "Movie/Matrix.1999.mkv",
		TargetName:     "The Matrix (1999).mkv",
		Title:          "The Matrix",
		Year:           "1999",
		Mode:           domain.ModeAuto,
		MatchedPattern: "%t (%y)",
		DetectedParts:  []string{"1999"},
		Snapshot:       snap,
		Changes: []domain.MovieRenameChange{
			{SourcePath: "Movie/Matrix.1999.mkv", TargetPath: "Movie/The Matrix (1999).mkv"},
		},
	}
	rawMovie, err := json.Marshal(moviePlan)
	require.NoError(t, err)
	var decodedMovie domain.MovieRenamePlan
	require.NoError(t, json.Unmarshal(rawMovie, &decodedMovie))
	require.Equal(t, moviePlan, decodedMovie)

	seriesPlan := domain.SeriesRenamePlan{
		TorrentHash:    "h2",
		Title:          "Severance",
		Season:         "2",
		SeasonCode:     "S02",
		Mode:           domain.ModeManual,
		MatchedPattern: "%t S%sE%e",
		DetectedParts:  []string{"E01", "E02"},
		Snapshot:       snap,
	}
	rawSeries, err := json.Marshal(seriesPlan)
	require.NoError(t, err)
	var decodedSeries domain.SeriesRenamePlan
	require.NoError(t, json.Unmarshal(rawSeries, &decodedSeries))
	require.Equal(t, seriesPlan, decodedSeries)

	animePlan := domain.AnimeEnrichmentPlan{
		TorrentHash: "h3",
		Title:       "Frieren",
		SeasonCode:  "S01",
		Mode:        domain.ModeAuto,
		Snapshot:    snap,
	}
	rawAnime, err := json.Marshal(animePlan)
	require.NoError(t, err)
	var decodedAnime domain.AnimeEnrichmentPlan
	require.NoError(t, json.Unmarshal(rawAnime, &decodedAnime))
	require.Equal(t, animePlan, decodedAnime)

	kino := domain.Kino{
		TorrentHash:   "h1",
		CustomPattern: "%t (%y)",
		PlanJSON:      string(rawMovie),
		PlanDigest:    domain.ComputePlanDigest(rawMovie),
	}
	require.Equal(t, "%t (%y)", kino.CustomPattern)
	require.NotEmpty(t, kino.PlanJSON)
	require.Len(t, kino.PlanDigest, 64)

	serial := domain.Serial{
		TorrentHash: "h2",
		PlanJSON:    string(rawSeries),
		PlanDigest:  domain.ComputePlanDigest(rawSeries),
	}
	require.NotEmpty(t, serial.PlanJSON)
	require.Len(t, serial.PlanDigest, 64)

	anime := domain.Anime{
		TorrentHash: "h3",
		PlanJSON:    string(rawAnime),
		PlanDigest:  domain.ComputePlanDigest(rawAnime),
	}
	require.Len(t, anime.PlanDigest, 64)
}

func TestApplyProcessingDTOs(t *testing.T) {
	require.Equal(t, domain.ApplyState("dry_run"), domain.ApplyStateDryRun)
	require.Equal(t, domain.ApplyState("completed"), domain.ApplyStateCompleted)
	require.Equal(t, domain.ApplyOperationKind("rename"), domain.ApplyOperationRename)
	require.Equal(t, domain.ApplyOperationKind("category"), domain.ApplyOperationCategory)

	movieReq := &domain.MovieApplyRequest{
		Plan:   domain.MovieRenamePlan{TorrentHash: "h1"},
		DryRun: true,
	}
	seriesReq := &domain.SeriesApplyRequest{
		Plan:   domain.SeriesRenamePlan{TorrentHash: "h2"},
		DryRun: false,
	}
	animeReq := &domain.AnimeApplyRequest{
		Plan:     domain.AnimeEnrichmentPlan{TorrentHash: "h3"},
		Strategy: domain.StrategyRemux,
		DryRun:   true,
	}
	require.True(t, movieReq.DryRun)
	require.False(t, seriesReq.DryRun)
	require.Equal(t, domain.StrategyRemux, animeReq.Strategy)

	res := domain.ApplyResult{
		ContentType:    domain.CategorySerial,
		TorrentHash:    "h2",
		Title:          "Severance",
		Subtitle:       "S02",
		State:          domain.ApplyStateCompleted,
		DryRun:         false,
		SourcePath:     "/downloads/series-pending/Severance",
		TargetPath:     "/downloads/series-enriched/Severance",
		FromCategory:   "series-pending",
		TargetCategory: "series-enriched",
		Operations: []domain.ApplyOperation{
			{
				Kind:        domain.ApplyOperationRename,
				EpisodeCode: "E01",
				SourcePath:  "01.mkv",
				TargetPath:  "Severance - S02E01.mkv",
			},
			{
				Kind:       domain.ApplyOperationCategory,
				SourcePath: "series-pending",
				TargetPath: "series-enriched",
			},
		},
		Warnings: []string{"test warning"},
	}
	require.Equal(t, domain.CategorySerial, res.ContentType)
	require.Len(t, res.Operations, 2)
}

func TestApplyProcessingSentinelErrors(t *testing.T) {
	sentinels := []error{
		domain.ErrApplySnapshotMismatch,
		domain.ErrApplyPlanCorrupted,
		domain.ErrApplyInvalidSnapshot,
		domain.ErrApplyInvalidPlan,
		domain.ErrApplyDownloadNotFound,
		domain.ErrApplyQBittorrentUnavailable,
		domain.ErrApplyTargetCategoryNotSet,
		domain.ErrApplyPartialExecution,
		domain.ErrApplyHistorySaveFailed,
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

func TestApplyPartialError(t *testing.T) {
	require.Equal(t, domain.ApplyFailureStage("rename"), domain.ApplyStageRename)
	require.Equal(t, domain.ApplyFailureStage("set_category"), domain.ApplyStageSetCategory)
	require.Equal(t, domain.ApplyFailureStage("wait_move"), domain.ApplyStageWaitMove)
	require.Equal(t, domain.ApplyFailureStage("write_ignore"), domain.ApplyStageWriteIgnore)
	require.Equal(t, domain.ApplyFailureStage("save_history"), domain.ApplyStageSaveHistory)

	var nilErr *domain.ApplyPartialError
	require.Equal(t, "", nilErr.Error())
	require.Nil(t, nilErr.Unwrap())

	t.Run("partial execution failure before history", func(t *testing.T) {
		cause := fmt.Errorf("timeout: %w", domain.ErrApplyQBittorrentUnavailable)
		err := &domain.ApplyPartialError{
			ContentType:       domain.CategorySerial,
			TorrentHash:       "h-serial",
			FailedStage:       domain.ApplyStageSetCategory,
			FailedStepLabel:   "set category series-enriched",
			ExternalSucceeded: false,
			ExecutedSteps: []domain.ApplyExecutedStep{
				{Kind: domain.ApplyStepKindRename, Label: "rename E01", SourcePath: "01.mkv", TargetPath: "S01E01.mkv"},
			},
			RemainingSteps: []domain.ApplyExecutedStep{
				{Kind: domain.ApplyStepKindCategory, Label: "set category series-enriched", SourcePath: "series-pending", TargetPath: "series-enriched"},
			},
			Cause: cause,
		}

		var extracted *domain.ApplyPartialError
		require.ErrorAs(t, fmt.Errorf("apply: %w", err), &extracted)
		require.Equal(t, domain.ApplyStageSetCategory, extracted.FailedStage)
		require.Len(t, extracted.ExecutedSteps, 1)
		require.Len(t, extracted.RemainingSteps, 1)

		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		require.NotErrorIs(t, err, domain.ErrApplyHistorySaveFailed)

		msg := err.Error()
		require.NotEmpty(t, msg)
		require.False(t, strings.HasSuffix(msg, "."))
		require.Contains(t, msg, "set_category")
		require.Contains(t, msg, "set category series-enriched")
	})

	t.Run("history save failure after external success", func(t *testing.T) {
		dbCause := errors.New("sqlite locked")
		err := &domain.ApplyPartialError{
			ContentType:       domain.CategoryKino,
			TorrentHash:       "h-kino",
			FailedStage:       domain.ApplyStageSaveHistory,
			FailedStepLabel:   "save kino history",
			ExternalSucceeded: true,
			ExecutedSteps: []domain.ApplyExecutedStep{
				{Kind: domain.ApplyStepKindRename, Label: "rename movie", SourcePath: "film.mkv", TargetPath: "Matrix (1999).mkv"},
				{Kind: domain.ApplyStepKindCategory, Label: "set category movie-enriched", SourcePath: "movie-pending", TargetPath: "movie-enriched"},
			},
			Cause: dbCause,
		}

		require.ErrorIs(t, err, domain.ErrApplyHistorySaveFailed)
		require.ErrorIs(t, err, dbCause)
		require.NotErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.True(t, err.ExternalSucceeded)
		require.Contains(t, err.Error(), "save_history")
	})
}
