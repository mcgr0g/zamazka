package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type timeoutNetError struct{ timeout bool }

func (timeoutNetError) Error() string   { return "net failure" }
func (e timeoutNetError) Timeout() bool { return e.timeout }
func (timeoutNetError) Temporary() bool { return false }

type stubRedownloadApplyDelegate struct {
	movieCalled  bool
	seriesCalled bool
	animeCalled  bool
}

func (s *stubRedownloadApplyDelegate) ApplyMovie(_ context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	s.movieCalled = true
	return domain.ApplyResult{ContentType: domain.CategoryKino, TorrentHash: req.Plan.TorrentHash}, nil
}

func (s *stubRedownloadApplyDelegate) ApplySeries(_ context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	s.seriesCalled = true
	return domain.ApplyResult{ContentType: domain.CategorySerial, TorrentHash: req.Plan.TorrentHash}, nil
}

func (s *stubRedownloadApplyDelegate) ApplyAnime(_ context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	s.animeCalled = true
	return domain.AnimeProcessResult{TorrentHash: req.Plan.TorrentHash}, nil
}

func TestRedownloadAdaptersNilReturnNil(t *testing.T) {
	require.Nil(t, newQBRedownloadAdapter(nil))
	require.Nil(t, newApplyRedownloadAdapter(nil))
}

func TestQBRedownloadAdapterMapsFields(t *testing.T) {
	client := &fakeQBAnalysisClient{
		downloads: []qbtypes.Download{
			{
				Hash:        "h1",
				Name:        "Frieren",
				Category:    "ani-raw",
				SavePath:    "/dl/ani-raw",
				ContentPath: "/dl/ani-raw/Frieren",
				Size:        4096,
				NumFiles:    12,
				AddedOn:     1700000999,
				State:       "stoppedUP",
				Progress:    1,
				AutoTMM:     true,
				Tags:        " subs , zamazano ",
			},
		},
		files: []qbtypes.File{
			{Name: "Frieren/01.mkv", Size: 2048},
		},
		categories: map[string]qbtypes.Category{
			"ani-ready": {Name: "ani-ready", SavePath: " /media/ani-ready "},
		},
	}

	adapter := newQBRedownloadAdapter(client)
	dls, err := adapter.GetAllDownloads(t.Context())
	require.NoError(t, err)
	require.Equal(t, "", client.lastCategory)
	require.Len(t, dls, 1)
	require.Equal(t, int64(1700000999), dls[0].AddedOn)
	require.Equal(t, "/dl/ani-raw/Frieren", dls[0].ContentPath)
	require.True(t, dls[0].AutoTMM)
	require.Equal(t, []string{"subs", "zamazano"}, dls[0].Tags)

	files, err := adapter.GetFiles(t.Context(), " h1 ")
	require.NoError(t, err)
	require.Equal(t, "h1", client.lastFilesHash)
	require.Equal(t, []domain.InputSnapshotFile{{Path: "Frieren/01.mkv", Size: 2048}}, files)

	sp, err := adapter.GetCategorySavePath(t.Context(), " ani-ready ")
	require.NoError(t, err)
	require.Equal(t, "/media/ani-ready", sp)
}

func TestQBRedownloadAdapterMapsErrors(t *testing.T) {
	cases := []struct {
		name string
		in   error
		want error
	}{
		{name: "auth", in: &qbtypes.AuthError{Message: "expired"}, want: domain.ErrRedownloadQBAuthFailed},
		{name: "conn timeout", in: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}, want: domain.ErrRedownloadQBTimeout},
		{name: "conn network", in: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, want: domain.ErrRedownloadQBUnavailable},
		{name: "deadline", in: context.DeadlineExceeded, want: domain.ErrRedownloadQBTimeout},
		{name: "canceled", in: context.Canceled, want: domain.ErrRedownloadQBUnavailable},
		{name: "net timeout", in: timeoutNetError{timeout: true}, want: domain.ErrRedownloadQBTimeout},
		{name: "net other", in: timeoutNetError{timeout: false}, want: domain.ErrRedownloadQBUnavailable},
		{name: "api 500 secret", in: errors.New("API error 500: secret body"), want: domain.ErrRedownloadQBRejected},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBAnalysisClient{
				downloadsFn: func(context.Context, string) ([]qbtypes.Download, error) { return nil, tc.in },
				filesErr:    tc.in,
			}
			client.categoriesErr = tc.in
			adapter := newQBRedownloadAdapter(client)

			_, err := adapter.GetAllDownloads(t.Context())
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "secret body")

			_, err = adapter.GetFiles(t.Context(), "h1")
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "secret body")

			_, err = adapter.GetCategorySavePath(t.Context(), "ani-ready")
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), "secret body")
		})
	}

	t.Run("GetFiles maps 404 to ErrRedownloadNotFound", func(t *testing.T) {
		adapter := newQBRedownloadAdapter(&fakeQBAnalysisClient{
			filesErr: &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "Not Found"},
		})
		_, err := adapter.GetFiles(t.Context(), "missing")
		require.ErrorIs(t, err, domain.ErrRedownloadNotFound)
	})

	t.Run("GetCategorySavePath rejects empty or missing categories", func(t *testing.T) {
		adapter := newQBRedownloadAdapter(&fakeQBAnalysisClient{
			categories: map[string]qbtypes.Category{
				"empty": {Name: "empty", SavePath: "  "},
			},
		})
		_, err := adapter.GetCategorySavePath(t.Context(), "  ")
		require.ErrorIs(t, err, domain.ErrRedownloadQBRejected)
		_, err = adapter.GetCategorySavePath(t.Context(), "unknown")
		require.ErrorIs(t, err, domain.ErrRedownloadQBRejected)
		_, err = adapter.GetCategorySavePath(t.Context(), "empty")
		require.ErrorIs(t, err, domain.ErrRedownloadQBRejected)
	})
}

func TestApplyRedownloadAdapterDelegates(t *testing.T) {
	delegate := &stubRedownloadApplyDelegate{}
	adapter := newApplyRedownloadAdapter(delegate)

	mRes, err := adapter.ApplyMovie(t.Context(), &domain.MovieApplyRequest{Plan: domain.MovieRenamePlan{TorrentHash: "m1"}})
	require.NoError(t, err)
	require.True(t, delegate.movieCalled)
	require.Equal(t, "m1", mRes.TorrentHash)

	sRes, err := adapter.ApplySeries(t.Context(), &domain.SeriesApplyRequest{Plan: domain.SeriesRenamePlan{TorrentHash: "s1"}})
	require.NoError(t, err)
	require.True(t, delegate.seriesCalled)
	require.Equal(t, "s1", sRes.TorrentHash)

	aRes, err := adapter.ApplyAnime(t.Context(), &domain.AnimeApplyRequest{Plan: domain.AnimeEnrichmentPlan{TorrentHash: "a1"}})
	require.NoError(t, err)
	require.True(t, delegate.animeCalled)
	require.Equal(t, "a1", aRes.TorrentHash)
}
