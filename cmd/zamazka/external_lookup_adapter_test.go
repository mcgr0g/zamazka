package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type stubLookupNetError struct {
	msg string
}

func (e stubLookupNetError) Error() string { return e.msg }
func (stubLookupNetError) Timeout() bool   { return true }
func (stubLookupNetError) Temporary() bool { return true }

type stubPostActionEditLoader struct {
	loadFn  func(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error)
	lastKey domain.HistoryKey
}

func (s *stubPostActionEditLoader) LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
	s.lastKey = key
	if s.loadFn != nil {
		return s.loadFn(ctx, key)
	}
	return nil, nil
}

func TestQBExternalLookupAdapter(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("nil constructor and nil receiver", func(t *testing.T) {
		t.Parallel()

		require.Nil(t, newQBExternalLookupAdapter(nil))

		var nilAdapter *qbExternalLookupAdapter
		_, err := nilAdapter.GetLookupInput(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)

		zeroAdapter := &qbExternalLookupAdapter{}
		_, err = zeroAdapter.GetLookupInput(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
	})

	t.Run("reads complete download across all categories", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{
				{Hash: "other", Name: "Other Torrent", Category: "series-pending", Progress: 1},
				{Hash: "done-1", Name: "Frieren (2023)", Category: "anime-enriched", Progress: 1, State: "uploading"},
			},
			files: []qbtypes.File{
				{Name: "Frieren/Season 01/01.mkv", Size: 1024},
				{Name: "Frieren/Season 01/02.mkv", Size: 2048},
			},
		}
		adapter := newQBExternalLookupAdapter(client)

		input, err := adapter.GetLookupInput(ctx, " done-1 ")
		require.NoError(t, err)
		require.Equal(t, []string{"done-1"}, client.lastHashes)
		require.Equal(t, "done-1", client.lastFilesHash)
		require.Equal(t, domain.ExternalLookupTorrentInput{
			Name: "Frieren (2023)",
			FilePaths: []string{
				"Frieren/Season 01/01.mkv",
				"Frieren/Season 01/02.mkv",
			},
		}, input)
		require.Empty(t, client.mutations)
	})

	t.Run("reads incomplete download without completion check", func(t *testing.T) {
		t.Parallel()

		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{
				{Hash: "wip-1", Name: "Dune.Part.Two.2024", Category: "movies-pending", Progress: 0.25, State: "downloading"},
			},
			files: []qbtypes.File{
				{Name: "Dune.Part.Two.2024/movie.mkv", Size: 4096},
			},
		}
		adapter := newQBExternalLookupAdapter(client)

		input, err := adapter.GetLookupInput(ctx, "wip-1")
		require.NoError(t, err)
		require.Equal(t, []string{"wip-1"}, client.lastHashes)
		require.Equal(t, "wip-1", client.lastFilesHash)
		require.Equal(t, domain.ExternalLookupTorrentInput{
			Name:      "Dune.Part.Two.2024",
			FilePaths: []string{"Dune.Part.Two.2024/movie.mkv"},
		}, input)
	})

	t.Run("missing hash returns ErrAnalysisDownloadNotFound without fetching files", func(t *testing.T) {
		t.Parallel()

		filesCalled := false
		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{
				{Hash: "other", Name: "Other", Category: "movies-pending"},
			},
			filesFn: func(context.Context, string) ([]qbtypes.File, error) {
				filesCalled = true
				return nil, nil
			},
		}
		adapter := newQBExternalLookupAdapter(client)

		_, err := adapter.GetLookupInput(ctx, "missing-hash")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.False(t, filesCalled)
	})

	t.Run("404 from GetFiles maps to ErrAnalysisDownloadNotFound without raw body", func(t *testing.T) {
		t.Parallel()

		rawErr := &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "secret missing payload"}
		client := &fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "h1", Name: "Gone", Category: "series-pending"}},
			filesErr:  rawErr,
		}
		adapter := newQBExternalLookupAdapter(client)

		_, err := adapter.GetLookupInput(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisDownloadNotFound)
		require.ErrorIs(t, err, rawErr)
		require.NotContains(t, err.Error(), "secret missing payload")
	})

	t.Run("auth, network, timeout, and canceled errors map to ErrAnalysisQBittorrentUnavailable", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name string
			err  error
			leak string
		}{
			{name: "auth error", err: &qbtypes.AuthError{Message: "secret auth body"}, leak: "secret auth body"},
			{name: "connection error", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork, Cause: errors.New("secret dial body")}, leak: "secret dial body"},
			{name: "net error", err: stubLookupNetError{msg: "secret net body"}, leak: "secret net body"},
			{name: "deadline exceeded", err: context.DeadlineExceeded},
			{name: "canceled", err: context.Canceled},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				downloadsAdapter := newQBExternalLookupAdapter(&fakeQBAnalysisClient{
					downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
						return nil, tc.err
					},
				})
				_, err := downloadsAdapter.GetLookupInput(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				require.ErrorIs(t, err, tc.err)
				if tc.leak != "" {
					require.NotContains(t, err.Error(), tc.leak)
				}

				filesAdapter := newQBExternalLookupAdapter(&fakeQBAnalysisClient{
					downloads: []qbtypes.Download{{Hash: "h1", Name: "Item", Category: "series-pending"}},
					filesErr:  tc.err,
				})
				_, err = filesAdapter.GetLookupInput(ctx, "h1")
				require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentUnavailable)
				require.ErrorIs(t, err, tc.err)
				if tc.leak != "" {
					require.NotContains(t, err.Error(), tc.leak)
				}
			})
		}

		var netErr net.Error
		netAdapter := newQBExternalLookupAdapter(&fakeQBAnalysisClient{
			downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
				return nil, stubLookupNetError{msg: "secret timeout"}
			},
		})
		_, err := netAdapter.GetLookupInput(ctx, "h1")
		require.ErrorAs(t, err, &netErr)
	})

	t.Run("server rejection maps to ErrAnalysisQBittorrentRejected without raw body", func(t *testing.T) {
		t.Parallel()

		rawErr := errors.New("API error 500: secret internal body")

		downloadsAdapter := newQBExternalLookupAdapter(&fakeQBAnalysisClient{
			downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) {
				return nil, rawErr
			},
		})
		_, err := downloadsAdapter.GetLookupInput(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentRejected)
		require.ErrorIs(t, err, rawErr)
		require.NotContains(t, err.Error(), "secret internal body")

		filesAdapter := newQBExternalLookupAdapter(&fakeQBAnalysisClient{
			downloads: []qbtypes.Download{{Hash: "h1", Name: "Item", Category: "movies-pending"}},
			filesErr:  rawErr,
		})
		_, err = filesAdapter.GetLookupInput(ctx, "h1")
		require.ErrorIs(t, err, domain.ErrAnalysisQBittorrentRejected)
		require.ErrorIs(t, err, rawErr)
		require.NotContains(t, err.Error(), "secret internal body")
	})
}

func TestPostActionLookupAdapter(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "entry-123"}

	t.Run("nil constructor and nil receiver", func(t *testing.T) {
		t.Parallel()

		require.Nil(t, newPostActionLookupAdapter(nil))

		var nilAdapter *postActionLookupAdapter
		_, err := nilAdapter.GetLookupInput(ctx, key)
		require.ErrorIs(t, err, domain.ErrExternalLookupUnavailable)

		zeroAdapter := &postActionLookupAdapter{}
		_, err = zeroAdapter.GetLookupInput(ctx, key)
		require.ErrorIs(t, err, domain.ErrExternalLookupUnavailable)
	})

	t.Run("returns cloned original paths and empty RootFolder for available card", func(t *testing.T) {
		t.Parallel()

		original := []string{"OriginalShow/Season 01/ep01.mkv", "OriginalShow/Season 01/ep02.mkv"}
		loader := &stubPostActionEditLoader{
			loadFn: func(context.Context, domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:           key,
					ContentType:   domain.CategorySerial,
					Title:         "Edited Title",
					Available:     true,
					OriginalNames: original,
				}, nil
			},
		}
		adapter := newPostActionLookupAdapter(loader)

		input, err := adapter.GetLookupInput(ctx, key)
		require.NoError(t, err)
		require.Equal(t, key, loader.lastKey)
		require.Equal(t, domain.ExternalLookupPostActionInput{
			ContentType:   domain.CategorySerial,
			Available:     true,
			BlockedReason: "",
			RootFolder:    "",
			OriginalPaths: []string{"OriginalShow/Season 01/ep01.mkv", "OriginalShow/Season 01/ep02.mkv"},
		}, input)

		input.OriginalPaths[0] = "mutated"
		require.Equal(t, "OriginalShow/Season 01/ep01.mkv", original[0])
	})

	t.Run("preserves blocked card metadata", func(t *testing.T) {
		t.Parallel()

		loader := &stubPostActionEditLoader{
			loadFn: func(context.Context, domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:           key,
					ContentType:   domain.CategoryKino,
					Available:     false,
					BlockedReason: "torrent missing in qBittorrent",
					OriginalNames: []string{"Movie.2022/movie.mkv"},
				}, nil
			},
		}
		adapter := newPostActionLookupAdapter(loader)

		input, err := adapter.GetLookupInput(ctx, key)
		require.NoError(t, err)
		require.Equal(t, domain.ExternalLookupPostActionInput{
			ContentType:   domain.CategoryKino,
			Available:     false,
			BlockedReason: "torrent missing in qBittorrent",
			RootFolder:    "",
			OriginalPaths: []string{"Movie.2022/movie.mkv"},
		}, input)
	})

	t.Run("propagates loader error", func(t *testing.T) {
		t.Parallel()

		loadErr := errors.New("history load failed")
		adapter := newPostActionLookupAdapter(&stubPostActionEditLoader{
			loadFn: func(context.Context, domain.HistoryKey) (*domain.PostActionEditView, error) {
				return nil, loadErr
			},
		})

		_, err := adapter.GetLookupInput(ctx, key)
		require.ErrorIs(t, err, loadErr)
	})

	t.Run("nil view returns ErrExternalLookupUnavailable", func(t *testing.T) {
		t.Parallel()

		adapter := newPostActionLookupAdapter(&stubPostActionEditLoader{})

		_, err := adapter.GetLookupInput(ctx, key)
		require.ErrorIs(t, err, domain.ErrExternalLookupUnavailable)
	})
}
