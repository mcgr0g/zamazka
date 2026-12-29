package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
	"zamazka/internal/syncguard"
	"zamazka/internal/usecase/processinghistory"
)

type stubHistoryRepo struct {
	agg     *domain.CompletedEnrichment
	removed bool
}

func (*stubHistoryRepo) ListCompleted(context.Context, domain.DownloadCategory) ([]domain.HistorySummary, error) {
	return nil, nil
}

func (r *stubHistoryRepo) GetCompleted(context.Context, domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	return r.agg, nil
}

func (r *stubHistoryRepo) RemoveCompleted(context.Context, domain.HistoryKey, domain.HistoryRevision) error {
	r.removed = true
	return nil
}

func TestProcessingHistoryDeleteAllowsIdentityMismatchAndMissingRoot(t *testing.T) {
	t.Run("deletes substituted file on explicit delete", func(t *testing.T) {
		root := t.TempDir()
		showDir := filepath.Join(root, "Show")
		seasonDir := filepath.Join(showDir, "Season 01")
		require.NoError(t, os.MkdirAll(seasonDir, 0o700))

		epPath := filepath.Join(seasonDir, "Show - S01E01.mkv")
		require.NoError(t, os.WriteFile(epPath, []byte("rewritten content"), 0o600))

		key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-sub"}
		rev := domain.HistoryRevision("rev-1")
		repo := &stubHistoryRepo{
			agg: &domain.CompletedEnrichment{
				Summary: domain.HistorySummary{
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Show",
						Strategy: domain.StrategyRemux,
					},
					Key:         key,
					TorrentHash: "hash-sub",
					Revision:    rev,
					CompletedAt: time.Now().UTC(),
				},
				Artifacts: []domain.ExternalArtifact{
					{
						ContentType: domain.CategoryAnime,
						TorrentHash: "hash-sub",
						Kind:        domain.ArtifactRemuxEpisode,
						FilePath:    epPath,
						Identity: domain.FileIdentity{
							Size:            99999,
							ModTimeUnixNano: 12345,
						},
					},
				},
				Fact: domain.EnrichmentFact{
					ReportVersion: domain.HistoryReportVersion,
					Revision:      rev,
					Category:      "ani-ready",
					TargetPath:    seasonDir,
					Scopes: []domain.HistoryScope{
						{
							Root:        root,
							MediaRoot:   root,
							PrivateDirs: []string{seasonDir, showDir},
						},
					},
				},
			},
		}

		svc, err := processinghistory.NewService(
			repo,
			noopHistoryTorrents{},
			historyfs.New(),
			syncguard.New(),
			nil,
		)
		require.NoError(t, err)

		outcome, err := svc.Execute(t.Context(), domain.HistoryCommand{
			Key:      key,
			Revision: rev,
			Action:   domain.HistoryActionDelete,
		})
		require.NoError(t, err)
		require.True(t, outcome.HistoryRemoved)
		require.True(t, repo.removed)
		_, statErr := os.Stat(epPath)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("completes with warning when scope root is already deleted", func(t *testing.T) {
		missingRoot := filepath.Join(t.TempDir(), "already-deleted")
		missingEp := filepath.Join(missingRoot, "Show", "Season 01", "Ep1.mkv")

		key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-miss"}
		rev := domain.HistoryRevision("rev-2")
		repo := &stubHistoryRepo{
			agg: &domain.CompletedEnrichment{
				Summary: domain.HistorySummary{
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Show",
						Strategy: domain.StrategyRemux,
					},
					Key:         key,
					TorrentHash: "hash-miss",
					Revision:    rev,
					CompletedAt: time.Now().UTC(),
				},
				Artifacts: []domain.ExternalArtifact{
					{
						ContentType: domain.CategoryAnime,
						TorrentHash: "hash-miss",
						Kind:        domain.ArtifactRemuxEpisode,
						FilePath:    missingEp,
					},
				},
				Fact: domain.EnrichmentFact{
					ReportVersion: domain.HistoryReportVersion,
					Revision:      rev,
					Category:      "ani-ready",
					Scopes: []domain.HistoryScope{
						{
							Root:      missingRoot,
							MediaRoot: missingRoot,
						},
					},
				},
			},
		}

		svc, err := processinghistory.NewService(
			repo,
			noopHistoryTorrents{},
			historyfs.New(),
			syncguard.New(),
			nil,
		)
		require.NoError(t, err)

		outcome, err := svc.Execute(t.Context(), domain.HistoryCommand{
			Key:      key,
			Revision: rev,
			Action:   domain.HistoryActionDelete,
		})
		require.NoError(t, err)
		require.True(t, outcome.HistoryRemoved)
		require.True(t, repo.removed)
		require.Contains(t, outcome.Warnings, "cleanup_path_absent")
	})
}
