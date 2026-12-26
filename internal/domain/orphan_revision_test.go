package domain_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestOrphanActionValid(t *testing.T) {
	t.Parallel()

	require.True(t, domain.OrphanActionDeleteArtifacts.Valid())
	require.True(t, domain.OrphanActionDeleteRemux.Valid())
	require.True(t, domain.OrphanActionDeleteHistoryOnly.Valid())
	require.False(t, domain.OrphanAction("").Valid())
	require.False(t, domain.OrphanAction("ignore").Valid())
}

func TestOrphanCleanupOutcomeAddStep(t *testing.T) {
	t.Parallel()

	outcome := &domain.OrphanCleanupOutcome{
		Key:    domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"},
		Action: domain.OrphanActionDeleteArtifacts,
	}
	outcome.AddStep(domain.HistoryStep{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: "/media/a1"})
	outcome.AddStep(domain.HistoryStep{Kind: domain.HistoryStepHistoryDelete, Outcome: domain.HistoryStepDone, Target: "anime/a1"})
	require.Len(t, outcome.Steps, 2)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[0].Kind)
	require.Equal(t, domain.HistoryStepHistoryDelete, outcome.Steps[1].Kind)
}

func TestOrphanSentinelsDistinct(t *testing.T) {
	t.Parallel()

	all := []error{
		domain.ErrOrphanNotFound,
		domain.ErrOrphanNotOrphaned,
		domain.ErrOrphanInvalidRequest,
		domain.ErrOrphanRevisionConflict,
		domain.ErrOrphanActionMismatch,
		domain.ErrOrphanScanQBUnavailable,
		domain.ErrOrphanScanQBAuthFailed,
		domain.ErrOrphanCleanupFailed,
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

func TestBuildHistoryCleanupScopesMatchesDeepestRoot(t *testing.T) {
	t.Parallel()

	idA := domain.FileIdentity{Size: 100, ModTimeUnixNano: 10}
	idB := domain.FileIdentity{Size: 200, ModTimeUnixNano: 20}
	agg := &domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"}},
		Fact: domain.EnrichmentFact{
			Scopes: []domain.HistoryScope{
				{
					Root:        "/media/anime",
					MediaRoot:   "/media/anime",
					SharedPaths: []string{"/media/anime"},
				},
				{
					Root:        "/media/anime/frieren",
					MediaRoot:   "/media/anime/frieren",
					PrivateDirs: []string{"/media/anime/frieren/Season 1"},
				},
			},
		},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "", Kind: domain.ArtifactPosterFile, Identity: idA},
			{FilePath: "/media/anime/frieren/Season 1/ep01.mkv", Kind: domain.ArtifactRemuxEpisode, Identity: idA},
			{FilePath: "/media/anime/other/poster.jpg", Kind: domain.ArtifactPosterFile, Identity: idB},
		},
	}

	scopes, err := domain.BuildHistoryCleanupScopes(agg)
	require.NoError(t, err)
	require.Len(t, scopes, 2)
	require.Equal(t, []domain.HistoryPath{
		{Path: "/media/anime/other/poster.jpg", Kind: domain.ArtifactPosterFile, Identity: idB},
	}, scopes[0].Paths)
	require.Equal(t, []string{"/media/anime"}, scopes[0].SharedPaths)
	require.Equal(t, []domain.HistoryPath{
		{Path: "/media/anime/frieren/Season 1/ep01.mkv", Kind: domain.ArtifactRemuxEpisode, Identity: idA},
	}, scopes[1].Paths)
	require.Equal(t, []string{"/media/anime/frieren/Season 1"}, scopes[1].PrivateDirs)
}

func TestBuildHistoryCleanupScopesRejectsEmptyRoot(t *testing.T) {
	t.Parallel()

	agg := &domain.CompletedEnrichment{
		Fact: domain.EnrichmentFact{
			Scopes: []domain.HistoryScope{{Root: ""}},
		},
	}
	_, err := domain.BuildHistoryCleanupScopes(agg)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
}

func TestBuildHistoryCleanupScopesRejectsUncoveredAndTraversalPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
	}{
		{"same dir as root", "/media/anime/frieren"},
		{"dot path", "/media/anime/frieren/."},
		{"relative traversal", "/media/anime/frieren/../other/file.nfo"},
		{"sibling dir", "/media/anime/other/file.nfo"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			agg := &domain.CompletedEnrichment{
				Fact: domain.EnrichmentFact{
					Scopes: []domain.HistoryScope{{Root: "/media/anime/frieren"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: tt.path, Kind: domain.ArtifactNFOFile},
				},
			}
			_, err := domain.BuildHistoryCleanupScopes(agg)
			require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
		})
	}
}

func TestBuildRemuxCleanupScopeCollectsArtifactsAndMediaRootDirs(t *testing.T) {
	t.Parallel()

	idEp := domain.FileIdentity{Size: 1000, ModTimeUnixNano: 10}
	idPoster := domain.FileIdentity{Size: 200, ModTimeUnixNano: 20}
	idNFO := domain.FileIdentity{Size: 50, ModTimeUnixNano: 30}
	agg := &domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "r1"}},
		Fact: domain.EnrichmentFact{
			Scopes: []domain.HistoryScope{
				{
					Root:        "/downloads/frieren",
					MediaRoot:   "/media/anime/frieren",
					PrivateDirs: []string{"/downloads/frieren/tmp", "/media/anime/frieren/Season 1", "/media/anime/frieren/Season 1/"},
					SharedPaths: []string{"/downloads/frieren", "/media/anime/frieren", "/media/anime/frieren/Season 1", "/media/anime/frieren/."},
				},
				{
					Root:        "/media/anime/frieren",
					MediaRoot:   "/media/anime/frieren",
					PrivateDirs: []string{"/media/anime/frieren/Season 1", "/media/anime/frieren/extras"},
					SharedPaths: []string{"/media/anime/frieren/shared"},
				},
				{
					Root:        "/media/other",
					MediaRoot:   "/media/other",
					PrivateDirs: []string{"/media/other/ignored"},
					SharedPaths: []string{"/media/other/ignored-shared"},
				},
			},
		},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/media/anime/frieren/Season 1/ep01.mkv", Kind: domain.ArtifactRemuxEpisode, Identity: idEp},
			{FilePath: "/media/anime/frieren/poster.jpg", Kind: domain.ArtifactPosterFile, Identity: idPoster},
			{FilePath: "/media/anime/frieren/Season 1/ep01.nfo", Kind: domain.ArtifactNFOFile, Identity: idNFO},
			{FilePath: "/downloads/frieren/poster.jpg", Kind: domain.ArtifactPosterFile, Identity: idPoster},
			{FilePath: "/downloads/frieren/.ignore", Kind: domain.ArtifactIgnoreFile},
		},
	}

	scope, err := domain.BuildRemuxCleanupScope(agg)
	require.NoError(t, err)
	require.Equal(t, "/media/anime/frieren", scope.Root)
	require.Equal(t, "/media/anime/frieren", scope.MediaRoot)
	require.Equal(t, []string{
		"/media/anime/frieren/Season 1",
		"/media/anime/frieren/extras",
	}, scope.PrivateDirs)
	require.Equal(t, []string{
		"/media/anime/frieren",
		"/media/anime/frieren/Season 1",
		"/media/anime/frieren/shared",
	}, scope.SharedPaths)
	require.Equal(t, []domain.HistoryPath{
		{Path: "/media/anime/frieren/Season 1/ep01.mkv", Kind: domain.ArtifactRemuxEpisode, Identity: idEp},
		{Path: "/media/anime/frieren/poster.jpg", Kind: domain.ArtifactPosterFile, Identity: idPoster},
		{Path: "/media/anime/frieren/Season 1/ep01.nfo", Kind: domain.ArtifactNFOFile, Identity: idNFO},
	}, scope.Paths)
}

func TestBuildRemuxCleanupScopeErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing media root", func(t *testing.T) {
		t.Parallel()
		agg := &domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "r1"}},
			Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/downloads/r1"}}},
		}
		_, err := domain.BuildRemuxCleanupScope(agg)
		require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	})

	t.Run("no remux artifacts", func(t *testing.T) {
		t.Parallel()
		agg := &domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "r2"}},
			Fact: domain.EnrichmentFact{
				Scopes: []domain.HistoryScope{{Root: "/media/anime/r2", MediaRoot: "/media/anime/r2"}},
			},
			Artifacts: []domain.ExternalArtifact{
				{FilePath: "/downloads/r2/.ignore", Kind: domain.ArtifactIgnoreFile},
			},
		}
		_, err := domain.BuildRemuxCleanupScope(agg)
		require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	})

	t.Run("remux artifact outside media root", func(t *testing.T) {
		t.Parallel()
		agg := &domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "r3"}},
			Fact: domain.EnrichmentFact{
				Scopes: []domain.HistoryScope{{Root: "/media/anime/r3", MediaRoot: "/media/anime/r3"}},
			},
			Artifacts: []domain.ExternalArtifact{
				{FilePath: "/media/anime/r3/../other/ep01.mkv", Kind: domain.ArtifactRemuxEpisode},
			},
		}
		_, err := domain.BuildRemuxCleanupScope(agg)
		require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	})
}
