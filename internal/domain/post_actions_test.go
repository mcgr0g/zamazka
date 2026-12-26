package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestPostActionSentinelsNonEmptyAndDistinct(t *testing.T) {
	t.Parallel()

	all := []error{
		domain.ErrPostActionInvalidRequest,
		domain.ErrPostActionQBUnavailable,
		domain.ErrPostActionQBOutcomeUnknown,
		domain.ErrPostActionQBRejected,
		domain.ErrPostActionTorrentAbsent,
		domain.ErrPostActionFilesDiverged,
		domain.ErrPostActionRemuxMissing,
		domain.ErrPostActionInvalidPattern,
		domain.ErrPostActionInvalidInput,
		domain.ErrPostActionTargetConflict,
		domain.ErrPostActionInvalidPosterURL,
		domain.ErrPostActionPosterURLBlocked,
		domain.ErrPostActionPosterTooLarge,
		domain.ErrPostActionPosterInvalidImage,
		domain.ErrPostActionPosterFetchFailed,
		domain.ErrPostActionNFONotEligible,
		domain.ErrPostActionPartialFailure,
		domain.ErrPostActionHistorySaveFailed,
		domain.ErrPostActionFilesystemFailed,
	}

	seenMessages := make(map[string]struct{}, len(all))
	for i := range all {
		msg := all[i].Error()
		require.NotEmpty(t, msg)
		require.Equal(t, strings.ToLower(msg), msg, "sentinel error must be lowercase: %q", msg)
		require.False(t, strings.HasSuffix(msg, "."), "sentinel error must not end with dot: %q", msg)
		_, dup := seenMessages[msg]
		require.False(t, dup, "duplicate sentinel error message: %q", msg)
		seenMessages[msg] = struct{}{}

		for j := range all {
			if i == j {
				continue
			}
			require.False(t, errors.Is(all[i], all[j]))
		}
	}
}

func TestPostActionEnumValuesDistinct(t *testing.T) {
	t.Parallel()

	blockedCodes := []domain.PostActionBlockedCode{
		domain.PostActionBlockedNone,
		domain.PostActionBlockedQBUnavailable,
		domain.PostActionBlockedTorrentAbsent,
		domain.PostActionBlockedFilesDiverged,
		domain.PostActionBlockedRemuxMissing,
	}
	seenBlocked := make(map[domain.PostActionBlockedCode]struct{}, len(blockedCodes))
	for i := range blockedCodes {
		_, dup := seenBlocked[blockedCodes[i]]
		require.False(t, dup, "duplicate blocked code: %q", blockedCodes[i])
		seenBlocked[blockedCodes[i]] = struct{}{}
	}

	stepKinds := []domain.PostActionStepKind{
		domain.PostActionStepRenameFile,
		domain.PostActionStepMoveArtifact,
		domain.PostActionStepRenamePoster,
		domain.PostActionStepRecreateNFO,
		domain.PostActionStepRemoveOldNFO,
		domain.PostActionStepCleanupDir,
		domain.PostActionStepUpdateHistory,
	}
	seenKinds := make(map[domain.PostActionStepKind]struct{}, len(stepKinds))
	for i := range stepKinds {
		require.NotEmpty(t, stepKinds[i])
		_, dup := seenKinds[stepKinds[i]]
		require.False(t, dup, "duplicate step kind: %q", stepKinds[i])
		seenKinds[stepKinds[i]] = struct{}{}
	}

	stepOutcomes := []domain.PostActionStepOutcome{
		domain.PostActionStepDone,
		domain.PostActionStepAlreadyAbsent,
		domain.PostActionStepNotPerformed,
		domain.PostActionStepError,
		domain.PostActionStepUnknown,
	}
	seenOutcomes := make(map[domain.PostActionStepOutcome]struct{}, len(stepOutcomes))
	for i := range stepOutcomes {
		require.NotEmpty(t, stepOutcomes[i])
		_, dup := seenOutcomes[stepOutcomes[i]]
		require.False(t, dup, "duplicate step outcome: %q", stepOutcomes[i])
		seenOutcomes[stepOutcomes[i]] = struct{}{}
	}
}

func TestEnrichmentFactMovieVersionJSON(t *testing.T) {
	t.Parallel()

	withoutVersion := domain.EnrichmentFact{ReportVersion: domain.HistoryReportVersion}
	raw, err := json.Marshal(withoutVersion)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "movie_version")

	withVersion := domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		MovieVersion:  "Extended Cut",
	}
	raw, err = json.Marshal(withVersion)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"movie_version":"Extended Cut"`)

	var decoded domain.EnrichmentFact
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, "Extended Cut", decoded.MovieVersion)
}
