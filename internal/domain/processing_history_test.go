package domain_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestIsRemuxArtifactFiltersOnlyRemuxKinds(t *testing.T) {
	require.True(t, domain.IsRemuxArtifact(domain.ArtifactRemuxEpisode))
	require.True(t, domain.IsRemuxArtifact(domain.ArtifactRemuxPoster))
	require.True(t, domain.IsRemuxArtifact(domain.ArtifactRemuxExtra))
	require.False(t, domain.IsRemuxArtifact(domain.ArtifactIgnoreFile))
	require.False(t, domain.IsRemuxArtifact(domain.ArtifactPosterFile))
	require.False(t, domain.IsRemuxArtifact(domain.ArtifactNFOFile))
}

func TestHistoryKeyValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  domain.HistoryKey
		want bool
	}{
		{"serial", domain.HistoryKey{ContentType: domain.CategorySerial, ID: "018f"}, true},
		{"kino", domain.HistoryKey{ContentType: domain.CategoryKino, ID: "018f"}, true},
		{"anime", domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "018f"}, true},
		{"empty id", domain.HistoryKey{ContentType: domain.CategoryAnime}, false},
		{"unknown type", domain.HistoryKey{ContentType: "music", ID: "018f"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, tt.key.Valid())
		})
	}
}

func TestParseHistoryAction(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"delete", "delete-remux-files", "forget"} {
		action, err := domain.ParseHistoryAction(raw)
		require.NoError(t, err)
		require.Equal(t, domain.HistoryAction(raw), action)
	}

	_, err := domain.ParseHistoryAction("purge")
	require.ErrorIs(t, err, domain.ErrHistoryActionNotAllowed)
}

func TestHistoryActionProperties(t *testing.T) {
	t.Parallel()

	require.True(t, domain.HistoryActionDelete.TouchesExternalSystems())
	require.True(t, domain.HistoryActionDeleteRemuxFiles.TouchesExternalSystems())
	require.False(t, domain.HistoryActionForget.TouchesExternalSystems())
	require.True(t, domain.HistoryActionDeleteRemuxFiles.RemuxOnly())
	require.False(t, domain.HistoryActionDelete.RemuxOnly())
}

func TestFileIdentityMatches(t *testing.T) {
	t.Parallel()

	base := domain.FileIdentity{DeviceID: 7, Inode: 42, Size: 100, ModTimeUnixNano: 5}

	tests := []struct {
		name  string
		left  domain.FileIdentity
		right domain.FileIdentity
		want  bool
	}{
		{"identical", base, base, true},
		{"size changed", base, domain.FileIdentity{DeviceID: 7, Inode: 42, Size: 101, ModTimeUnixNano: 5}, false},
		{"mtime changed", base, domain.FileIdentity{DeviceID: 7, Inode: 42, Size: 100, ModTimeUnixNano: 6}, false},
		{"inode changed", base, domain.FileIdentity{DeviceID: 7, Inode: 43, Size: 100, ModTimeUnixNano: 5}, false},
		{"node identity lost", base, domain.FileIdentity{Size: 100, ModTimeUnixNano: 5}, false},
		{
			"platform without node identity",
			domain.FileIdentity{Size: 100, ModTimeUnixNano: 5},
			domain.FileIdentity{Size: 100, ModTimeUnixNano: 5},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, tt.left.Matches(tt.right))
		})
	}
}

func TestFileIdentityIsComplete(t *testing.T) {
	t.Parallel()

	require.False(t, (domain.FileIdentity{}).IsComplete())
	require.False(t, (domain.FileIdentity{Size: 100}).IsComplete())
	require.True(t, (domain.FileIdentity{Size: 100, ModTimeUnixNano: 5}).IsComplete())
	require.True(t, (domain.FileIdentity{DeviceID: 7, Inode: 42, Size: 100, ModTimeUnixNano: 5}).IsComplete())
}

func TestHistoryReportValidate(t *testing.T) {
	t.Parallel()

	require.NoError(t, (&domain.HistoryReport{Version: domain.HistoryReportVersion}).Validate())

	err := (&domain.HistoryReport{Version: 2}).Validate()
	require.ErrorIs(t, err, domain.ErrHistoryReportVersionUnsupported)

	err = (*domain.HistoryReport)(nil).Validate()
	require.ErrorIs(t, err, domain.ErrHistoryReportCorrupted)
}

func TestHistoryOutcomeFailed(t *testing.T) {
	t.Parallel()

	outcome := domain.HistoryOutcome{
		Steps: []domain.HistoryStep{
			{Kind: domain.HistoryStepTorrentDelete, Outcome: domain.HistoryStepDone},
			{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepAlreadyAbsent},
		},
	}
	require.False(t, outcome.Failed())

	outcome.AddStep(domain.HistoryStep{Kind: domain.HistoryStepTagRemove, Outcome: domain.HistoryStepUnknown})
	require.True(t, outcome.Failed())
}

func TestRemuxTagOutcomeValid(t *testing.T) {
	t.Parallel()

	require.True(t, domain.RemuxTagAssigned.Valid())
	require.True(t, domain.RemuxTagNotAssigned.Valid())
	require.True(t, domain.RemuxTagUnknown.Valid())
	require.False(t, domain.RemuxTagOutcome("maybe").Valid())
}

func TestHistorySentinelsDistinct(t *testing.T) {
	t.Parallel()

	all := []error{
		domain.ErrHistoryNotFound,
		domain.ErrHistoryRevisionConflict,
		domain.ErrHistoryActionNotAllowed,
		domain.ErrHistoryTorrentUnavailable,
		domain.ErrHistoryCleanupFailed,
	}
	for i := range all {
		for j := range all {
			if i == j {
				continue
			}
			require.False(t, errors.Is(all[i], all[j]))
		}
	}
}
