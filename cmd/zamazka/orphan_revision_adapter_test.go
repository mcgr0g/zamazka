package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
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
