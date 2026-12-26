package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/revision"
)

func TestQBOrphanRevisionAdapterListAllTorrentHashesNormalizesAndSkipsEmpty(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{
			{Hash: "  ABC123  "},
			{Hash: "abc123"},
			{Hash: "DeF456"},
			{Hash: ""},
			{Hash: "   \t\n  "},
		},
	}
	adapter := newQBOrphanRevisionAdapter(client)
	require.NotNil(t, adapter)

	hashes, err := adapter.ListAllTorrentHashes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{""}, client.listCategories)
	require.Equal(t, map[string]struct{}{
		"abc123": {},
		"def456": {},
	}, hashes)
}

func TestQBOrphanRevisionAdapterListAllTorrentHashesEmptyList(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: nil}
	adapter := newQBOrphanRevisionAdapter(client)

	hashes, err := adapter.ListAllTorrentHashes(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{""}, client.listCategories)
	require.NotNil(t, hashes)
	require.Empty(t, hashes)
}

func TestQBOrphanRevisionAdapterListAllTorrentHashesMapsAuthError(t *testing.T) {
	authErr := &qbtypes.AuthError{Message: "expired-secret-token"}
	client := &fakeQBHistoryClient{listErr: authErr}
	adapter := newQBOrphanRevisionAdapter(client)

	hashes, err := adapter.ListAllTorrentHashes(t.Context())
	require.Nil(t, hashes)
	require.ErrorIs(t, err, domain.ErrOrphanScanQBAuthFailed)
	require.NotErrorIs(t, err, domain.ErrOrphanScanQBUnavailable)
	require.ErrorIs(t, err, authErr)
	require.NotContains(t, err.Error(), "expired-secret-token")
}

func TestQBOrphanRevisionAdapterListAllTorrentHashesMapsUnavailableErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		secret string
	}{
		{
			name: "network error",
			err:  &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork},
		},
		{
			name: "timeout error",
			err:  &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout},
		},
		{
			name: "tls error",
			err:  &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS},
		},
		{
			name: "deadline exceeded",
			err:  context.DeadlineExceeded,
		},
		{
			name: "canceled",
			err:  context.Canceled,
		},
		{
			name:   "http/api error without raw body leak",
			err:    errors.New("API error 500: raw-body-secret"),
			secret: "raw-body-secret",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBHistoryClient{listErr: tc.err}
			adapter := newQBOrphanRevisionAdapter(client)

			hashes, err := adapter.ListAllTorrentHashes(t.Context())
			require.Nil(t, hashes)
			require.ErrorIs(t, err, domain.ErrOrphanScanQBUnavailable)
			require.NotErrorIs(t, err, domain.ErrOrphanScanQBAuthFailed)
			require.ErrorIs(t, err, tc.err)
			if tc.secret != "" {
				require.NotContains(t, err.Error(), tc.secret)
			}
		})
	}
}

func TestQBOrphanRevisionAdapterNilClientGuard(t *testing.T) {
	require.Nil(t, newQBOrphanRevisionAdapter(nil))

	var nilAdapter *qbOrphanRevisionAdapter
	hashes, err := nilAdapter.ListAllTorrentHashes(t.Context())
	require.Nil(t, hashes)
	require.ErrorIs(t, err, domain.ErrOrphanScanQBUnavailable)

	emptyAdapter := &qbOrphanRevisionAdapter{}
	hashes, err = emptyAdapter.ListAllTorrentHashes(t.Context())
	require.Nil(t, hashes)
	require.ErrorIs(t, err, domain.ErrOrphanScanQBUnavailable)
}

type stubOrphanRevisionRepo struct {
	orphanedItems []domain.CompletedEnrichment
	orphanedByKey map[domain.HistoryKey]*domain.CompletedEnrichment
	removedKey    domain.HistoryKey
	removedRev    domain.HistoryRevision
}

func (*stubOrphanRevisionRepo) ListCompletedForRevision(context.Context) ([]domain.RevisionTarget, error) {
	return nil, nil
}

func (*stubOrphanRevisionRepo) ApplyOrphanStatusDiff(context.Context, []domain.HistoryKey, []domain.HistoryKey) error {
	return nil
}

func (s *stubOrphanRevisionRepo) ListOrphanedCompleted(context.Context) ([]domain.CompletedEnrichment, error) {
	return s.orphanedItems, nil
}

func (s *stubOrphanRevisionRepo) GetOrphanedCompleted(_ context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	return s.orphanedByKey[key], nil
}

func (s *stubOrphanRevisionRepo) RemoveCompleted(_ context.Context, key domain.HistoryKey, rev domain.HistoryRevision) error {
	s.removedKey = key
	s.removedRev = rev
	return nil
}

type stubOrphanRevisionTorrents struct{}

func (*stubOrphanRevisionTorrents) ListAllTorrentHashes(context.Context) (map[string]struct{}, error) {
	return map[string]struct{}{}, nil
}

func TestOrphanRevisionExecuteWithRealHistoryFSLeavesSiblingMediaUntouched(t *testing.T) {
	dir := t.TempDir()
	nfoPath := filepath.Join(dir, "movie.nfo")
	mediaPath := filepath.Join(dir, "movie.mkv")
	require.NoError(t, os.WriteFile(nfoPath, []byte("<movie/>"), 0o600))
	require.NoError(t, os.WriteFile(mediaPath, []byte("video"), 0o600))

	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-real"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-real", TorrentHash: "hash-real"},
		Fact: domain.EnrichmentFact{
			SourcePath: dir,
			Scopes:     []domain.HistoryScope{{Root: dir}},
		},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: nfoPath, Kind: domain.ArtifactNFOFile},
		},
	}
	repo := &stubOrphanRevisionRepo{
		orphanedItems: []domain.CompletedEnrichment{agg},
		orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg},
	}
	svc := revision.NewService(
		repo,
		&stubOrphanRevisionTorrents{},
		historyfs.New(),
		newTorrentMutationGuard(),
		0,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	items, err := svc.ListOrphans(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, domain.OrphanActionDeleteArtifacts, items[0].Action)

	outcome, err := svc.Execute(t.Context(), domain.OrphanCleanupCommand{
		Key:      key,
		Revision: "rev-real",
		Action:   domain.OrphanActionDeleteArtifacts,
	})
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Equal(t, key, repo.removedKey)
	require.Equal(t, domain.HistoryRevision("rev-real"), repo.removedRev)

	_, err = os.Stat(nfoPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(mediaPath)
	require.NoError(t, err)
}
