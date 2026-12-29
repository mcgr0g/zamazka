package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type fakeQBHistoryClient struct {
	qbtypes.Client
	downloads     []qbtypes.Download
	listErr       error
	deleteErr     error
	removeTagsErr error

	listCategories  []string
	requestedHashes [][]string
	deleteCalls     []deleteCall
	removeCalls     []removeTagsCall
}

type deleteCall struct {
	hash        string
	deleteFiles bool
}

type removeTagsCall struct {
	hash string
	tags []string
}

func (f *fakeQBHistoryClient) GetDownloads(_ context.Context, category string) ([]qbtypes.Download, error) {
	f.listCategories = append(f.listCategories, category)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.downloads, nil
}

func (f *fakeQBHistoryClient) GetDownloadsByHashes(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
	f.requestedHashes = append(f.requestedHashes, append([]string(nil), hashes...))
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.downloads, nil
}

func (f *fakeQBHistoryClient) Delete(_ context.Context, hash string, deleteFiles bool) error {
	f.deleteCalls = append(f.deleteCalls, deleteCall{hash: hash, deleteFiles: deleteFiles})
	return f.deleteErr
}

func (f *fakeQBHistoryClient) RemoveTags(_ context.Context, hash string, tags []string) error {
	f.removeCalls = append(f.removeCalls, removeTagsCall{hash: hash, tags: tags})
	return f.removeTagsErr
}

func TestQBHistoryAdapterInspectSearchesFullListAndFillsView(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{
		{Hash: "other", Name: "Other"},
		{
			Hash:        "abc",
			Name:        "Frieren",
			Category:    "ani-raw",
			SavePath:    "/dl/frieren",
			ContentPath: "/dl/frieren/Frieren.mkv",
			Tags:        "zamazano, subs",
		},
	}}
	adapter := newQBHistoryAdapter(client)

	view, err := adapter.Inspect(t.Context(), "abc")
	require.NoError(t, err)
	require.True(t, view.Present)
	require.Equal(t, "abc", view.Hash)
	require.Equal(t, "Frieren", view.Name)
	require.Equal(t, "ani-raw", view.Category)
	require.Equal(t, "/dl/frieren", view.SavePath)
	require.Equal(t, "/dl/frieren/Frieren.mkv", view.ContentPath)
	require.Equal(t, []string{"zamazano", "subs"}, view.Tags)
	require.Equal(t, [][]string{{"abc"}}, client.requestedHashes)
}

func TestQBHistoryAdapterInspectMissingHashIsAbsent(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "other"}}}
	adapter := newQBHistoryAdapter(client)

	view, err := adapter.Inspect(t.Context(), "abc")
	require.NoError(t, err)
	require.False(t, view.Present)
	require.Equal(t, "abc", view.Hash)
}

func TestQBHistoryAdapterInspectReadErrorIsNotAbsent(t *testing.T) {
	client := &fakeQBHistoryClient{listErr: errors.New("API error 500: raw-body-secret")}
	adapter := newQBHistoryAdapter(client)

	_, err := adapter.Inspect(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentRejected)
	require.NotContains(t, err.Error(), "raw-body-secret")
}

func TestQBHistoryAdapterInspectReadConnectionIsUnavailable(t *testing.T) {
	client := &fakeQBHistoryClient{listErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}}
	adapter := newQBHistoryAdapter(client)

	_, err := adapter.Inspect(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
}

func TestQBHistoryAdapterInspectReadTimeoutIsUnavailable(t *testing.T) {
	client := &fakeQBHistoryClient{listErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}}
	adapter := newQBHistoryAdapter(client)

	_, err := adapter.Inspect(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
}

func TestQBHistoryAdapterDeleteWithFilesDeletesWithFiles(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "abc"}}}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.NoError(t, err)
	require.Equal(t, []deleteCall{{hash: "abc", deleteFiles: true}}, client.deleteCalls)
}

func TestQBHistoryAdapterDeleteWithFilesSkipsAbsentTorrent(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "other"}}}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentAbsent)
	require.Empty(t, client.deleteCalls)
}

func TestQBHistoryAdapterDeleteWithFilesMapsTimeoutToOutcomeUnknown(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{{Hash: "abc"}},
		deleteErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout},
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
	require.NotErrorIs(t, err, domain.ErrHistoryTorrentRejected)
}

func TestQBHistoryAdapterDeleteWithFilesMapsDeadlineToOutcomeUnknown(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{{Hash: "abc"}},
		deleteErr: context.DeadlineExceeded,
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
}

func TestQBHistoryAdapterDeleteWithFilesMapsRejection(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{{Hash: "abc"}},
		deleteErr: errors.New("API error 500: raw-body-secret"),
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentRejected)
	require.NotContains(t, err.Error(), "raw-body-secret")
}

func TestQBHistoryAdapterDeleteWithFilesMapsAuthToUnavailable(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{{Hash: "abc"}},
		deleteErr: &qbtypes.AuthError{Message: "expired"},
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.DeleteWithFiles(t.Context(), "abc")
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
}

func TestQBHistoryAdapterRemoveTagSkipsAbsentTag(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "abc", Tags: "subs"}}}
	adapter := newQBHistoryAdapter(client)

	err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
	require.NoError(t, err)
	require.Empty(t, client.removeCalls)
}

func TestQBHistoryAdapterRemoveTagSkipsAbsentTorrent(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "other", Tags: "zamazano"}}}
	adapter := newQBHistoryAdapter(client)

	err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
	require.NoError(t, err)
	require.Empty(t, client.removeCalls)
}

func TestQBHistoryAdapterRemoveTagRemovesExistingTag(t *testing.T) {
	client := &fakeQBHistoryClient{downloads: []qbtypes.Download{{Hash: "abc", Tags: "subs, zamazano"}}}
	adapter := newQBHistoryAdapter(client)

	err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
	require.NoError(t, err)
	require.Equal(t, []removeTagsCall{{hash: "abc", tags: []string{"zamazano"}}}, client.removeCalls)
}

func TestQBHistoryAdapterRemoveTagRemovesActualCasingAndDuplicates(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads: []qbtypes.Download{{Hash: "abc", Tags: "subs, Zamazano, zamazano, ZAMAZANO"}},
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.RemoveTag(t.Context(), "abc", " zamazano ")
	require.NoError(t, err)
	require.Equal(t, []removeTagsCall{
		{hash: "abc", tags: []string{"Zamazano", "zamazano", "ZAMAZANO"}},
	}, client.removeCalls)
}

func TestQBHistoryAdapterRemoveTagMapsFailureWithoutRawResponse(t *testing.T) {
	client := &fakeQBHistoryClient{
		downloads:     []qbtypes.Download{{Hash: "abc", Tags: "zamazano"}},
		removeTagsErr: errors.New("qbittorrent: remove tags failed with status 500: raw-body-secret"),
	}
	adapter := newQBHistoryAdapter(client)

	err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
	require.ErrorIs(t, err, domain.ErrHistoryTagRemoveFailed)
	require.ErrorIs(t, err, domain.ErrHistoryTorrentRejected)
	require.NotContains(t, err.Error(), "raw-body-secret")
}

func TestQBHistoryAdapterRemoveTagMapsAuthAndNetworkToUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		removeErr error
		secret    string
	}{
		{name: "auth error", removeErr: &qbtypes.AuthError{Message: "expired-secret-token"}, secret: "expired-secret-token"},
		{name: "network error", removeErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}},
		{name: "tls error", removeErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBHistoryClient{
				downloads:     []qbtypes.Download{{Hash: "abc", Tags: "zamazano"}},
				removeTagsErr: tc.removeErr,
			}
			adapter := newQBHistoryAdapter(client)

			err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
			require.ErrorIs(t, err, domain.ErrHistoryTagRemoveFailed)
			require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
			require.NotErrorIs(t, err, domain.ErrHistoryTorrentRejected)
			if tc.secret != "" {
				require.NotContains(t, err.Error(), tc.secret)
			}
		})
	}
}

func TestQBHistoryAdapterRemoveTagMapsTimeoutAndDeadlineToOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		removeErr error
	}{
		{name: "connection timeout", removeErr: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}},
		{name: "context deadline exceeded", removeErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBHistoryClient{
				downloads:     []qbtypes.Download{{Hash: "abc", Tags: "zamazano"}},
				removeTagsErr: tc.removeErr,
			}
			adapter := newQBHistoryAdapter(client)

			err := adapter.RemoveTag(t.Context(), "abc", "zamazano")
			require.ErrorIs(t, err, domain.ErrHistoryTagRemoveFailed)
			require.ErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
			require.NotErrorIs(t, err, domain.ErrHistoryTorrentRejected)
		})
	}
}
