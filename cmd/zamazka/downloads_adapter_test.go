package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/downloads"
)

type stubQBClient struct {
	qbtypes.Client
	downloads []qbtypes.Download
	listErr   error
	deleteErr error
}

func (s *stubQBClient) GetDownloads(_ context.Context, _ string) ([]qbtypes.Download, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.downloads, nil
}

func (s *stubQBClient) Delete(_ context.Context, _ string, _ bool) error {
	return s.deleteErr
}

func (*stubQBClient) GetCategories(_ context.Context) (map[string]qbtypes.Category, error) {
	return nil, nil
}

func (*stubQBClient) CreateTags(_ context.Context, _ []string) error {
	return nil
}

func (*stubQBClient) AddTags(_ context.Context, _ string, _ []string) error {
	return nil
}

func (*stubQBClient) RemoveTags(_ context.Context, _ string, _ []string) error {
	return nil
}

func TestNewQBDownloadsAdapterNilReturnsNil(t *testing.T) {
	require.Nil(t, newQBDownloadsAdapter(nil))
}

func TestQBDownloadsAdapterParsesTags(t *testing.T) {
	adapter := newQBDownloadsAdapter(&stubQBClient{
		downloads: []qbtypes.Download{
			{Hash: "h1", Name: "Show", AddedOn: 1700000100, Tags: " subs , , zamazano ,  "},
			{Hash: "h2", Name: "Empty", AddedOn: 1700000200, Tags: "   "},
		},
	})

	items, err := adapter.ListByCategory(t.Context(), "ani-raw")
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Equal(t, []string{"subs", "zamazano"}, items[0].Tags)
	require.Equal(t, int64(1700000100), items[0].AddedOn)
	require.Nil(t, items[1].Tags)
	require.Equal(t, int64(1700000200), items[1].AddedOn)
}

func TestQBDownloadsAdapterMapsErrors(t *testing.T) {
	t.Run("list errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   error
			want error
		}{
			{name: "auth", in: &qbtypes.AuthError{Message: "expired"}, want: downloads.ErrQBittorrentAuth},
			{name: "connection", in: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, want: downloads.ErrQBittorrentUnavailable},
			{name: "deadline", in: context.DeadlineExceeded, want: downloads.ErrQBittorrentUnavailable},
			{name: "canceled", in: context.Canceled, want: downloads.ErrQBittorrentUnavailable},
			{name: "other", in: errors.New("API error 500: secret body"), want: downloads.ErrQBittorrentRejected},
		} {
			t.Run(tc.name, func(t *testing.T) {
				adapter := newQBDownloadsAdapter(&stubQBClient{listErr: tc.in})
				_, err := adapter.ListByCategory(t.Context(), "sonarr")
				require.ErrorIs(t, err, tc.want)
				require.NotContains(t, err.Error(), "secret body")
			})
		}
	})

	t.Run("delete errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   error
			want error
		}{
			{name: "auth", in: &qbtypes.AuthError{Message: "expired"}, want: downloads.ErrQBittorrentAuth},
			{name: "connection timeout", in: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}, want: downloads.ErrDeleteOutcomeUnknown},
			{name: "connection network", in: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, want: downloads.ErrQBittorrentUnavailable},
			{name: "deadline", in: context.DeadlineExceeded, want: downloads.ErrDeleteOutcomeUnknown},
			{name: "canceled", in: context.Canceled, want: downloads.ErrQBittorrentUnavailable},
			{name: "api failure", in: errors.New("API error 500: secret body"), want: downloads.ErrDeleteFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				adapter := newQBDownloadsAdapter(&stubQBClient{deleteErr: tc.in})
				err := adapter.Delete(t.Context(), "h1", true)
				require.ErrorIs(t, err, tc.want)
				require.NotContains(t, err.Error(), "secret body")
			})
		}
	})
}
