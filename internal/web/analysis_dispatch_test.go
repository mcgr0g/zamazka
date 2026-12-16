package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type fakeAnimeAnalysisService struct {
	analyzeFn  func(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error)
	snapshotFn func(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error)
}

//nolint:gocritic // hugeParam: реализация интерфейса AnimeAnalysisService
func (f *fakeAnimeAnalysisService) AnalyzeAnime(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
	if f.analyzeFn != nil {
		return f.analyzeFn(ctx, req)
	}
	return domain.AnimeAnalysisResult{
		State:       domain.AnimeAnalysisStateSuccess,
		TorrentHash: req.TorrentHash,
		TorrentName: "Frieren",
		Category:    "ani-raw",
		Plan: &domain.AnimeEnrichmentPlan{
			TorrentHash: req.TorrentHash,
		},
	}, nil
}

//nolint:gocritic // hugeParam: реализация интерфейса AnimeAnalysisService
func (f *fakeAnimeAnalysisService) BuildAnimeSnapshot(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
	if f.snapshotFn != nil {
		return f.snapshotFn(ctx, req)
	}
	return domain.AnimeDiagnosticSnapshot{
		TorrentHash: req.TorrentHash,
		TorrentName: "Frieren",
		Category:    "ani-raw",
		State:       domain.AnimeAnalysisStateSuccess,
	}, nil
}

func TestAnalysisDispatch_AnimeNilReturns501OrFallsBackToAnalysisHandler(t *testing.T) {
	t.Parallel()

	t.Run("nil AnimeAnalysis returns 501 for anime GET, POST, and snapshot", func(t *testing.T) {
		t.Parallel()

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
		})
		require.NoError(t, err)

		getRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis?type=anime&hash=a123")
		require.Equal(t, http.StatusNotImplemented, getRec.Code)
		require.Contains(t, getRec.Body.String(), `href="/zamazka/downloads?type=anime"`)

		postRec := doPostForm(t, h, "/zamazka/analysis", url.Values{
			"type": {"anime"},
			"hash": {"a123"},
		})
		require.Equal(t, http.StatusNotImplemented, postRec.Code)

		snapRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis/snapshot?type=anime&hash=a123")
		require.Equal(t, http.StatusNotImplemented, snapRec.Code)
	})

	t.Run("nil AnimeAnalysis delegates GET handoff to AnalysisHandler when set", func(t *testing.T) {
		t.Parallel()

		var gotSelection domain.DownloadSelection
		h, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			AnalysisHandler: func(w http.ResponseWriter, _ *http.Request, sel domain.DownloadSelection) {
				gotSelection = sel
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis?type=anime&hash=a42")
		require.Equal(t, http.StatusAccepted, rec.Code)
		require.Equal(t, domain.DownloadSelection{ContentType: domain.CategoryAnime, Hash: "a42"}, gotSelection)
	})
}

func TestAnalysisDispatch_AnimeServiceRoutesAndApplyCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("registers analysis routes when only AnimeAnalysis is provided", func(t *testing.T) {
		t.Parallel()

		var analyzeCalls []domain.AnimeAnalysisRequest
		var snapshotCalls []domain.AnimeAnalysisRequest
		var fallbackCalled bool

		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				analyzeCalls = append(analyzeCalls, req)
				return domain.AnimeAnalysisResult{
					State:       domain.AnimeAnalysisStateSuccess,
					TorrentHash: req.TorrentHash,
					TorrentName: "Dandadan",
					Category:    "ani-raw",
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash: req.TorrentHash,
					},
				}, nil
			},
			snapshotFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
				snapshotCalls = append(snapshotCalls, req)
				return domain.AnimeDiagnosticSnapshot{
					TorrentHash: req.TorrentHash,
					TorrentName: "Dandadan",
					Category:    "ani-raw",
					State:       domain.AnimeAnalysisStateSuccess,
				}, nil
			},
		}

		h, err := NewHandler("/zamazka", Dependencies{
			AnimeAnalysis: svc,
			AnalysisHandler: func(w http.ResponseWriter, _ *http.Request, _ domain.DownloadSelection) {
				fallbackCalled = true
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		getRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis?type=anime&hash=ani12345678")
		require.Equal(t, http.StatusOK, getRec.Code)
		require.False(t, fallbackCalled, "AnimeAnalysis should handle anime GET instead of AnalysisHandler")
		require.Len(t, analyzeCalls, 1)
		require.Equal(t, "ani12345678", analyzeCalls[0].TorrentHash)

		postRec := doPostForm(t, h, "/zamazka/analysis", url.Values{
			"type":    {"anime"},
			"hash":    {"ani12345678"},
			"pattern": {"%t - %e"},
		})
		require.Equal(t, http.StatusOK, postRec.Code)
		require.Len(t, analyzeCalls, 2)
		require.Equal(t, "ani12345678", analyzeCalls[1].TorrentHash)

		snapRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis/snapshot?type=anime&hash=ani12345678")
		require.Equal(t, http.StatusOK, snapRec.Code)
		require.Equal(t, "application/json; charset=utf-8", snapRec.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="snapshot-ani12345.json"`, snapRec.Header().Get("Content-Disposition"))
		require.Len(t, snapshotCalls, 1)
		var snap domain.AnimeDiagnosticSnapshot
		require.NoError(t, json.Unmarshal(snapRec.Body.Bytes(), &snap))
		require.Equal(t, "ani12345678", snap.TorrentHash)

		apply501Rec := doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
			"type": {"anime"},
			"hash": {"ani12345678"},
		})
		require.Equal(t, http.StatusNotImplemented, apply501Rec.Code)
	})

	t.Run("forwards anime apply and preserves empty type movie apply compatibility", func(t *testing.T) {
		t.Parallel()

		var gotAnimePlan domain.AnimeEnrichmentPlan
		var gotAnimeDryRun bool
		var animeApplyCalls int

		var gotMoviePlan domain.MovieRenamePlan
		var gotMovieDryRun bool
		var movieApplyCalls int

		h, err := NewHandler("/zamazka", Dependencies{
			MovieAnalysis: &fakeMovieAnalysisService{
				analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
					return domain.MovieAnalysisResult{TorrentHash: req.TorrentHash}, nil
				},
				snapshotFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
					return domain.MovieDiagnosticSnapshot{TorrentHash: req.TorrentHash}, nil
				},
			},
			SeriesAnalysis: &fakeSeriesAnalysisService{
				analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
					return domain.SeriesAnalysisResult{TorrentHash: req.TorrentHash}, nil
				},
				snapshotFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error) {
					return domain.SeriesDiagnosticSnapshot{TorrentHash: req.TorrentHash}, nil
				},
			},
			AnimeAnalysis: &fakeAnimeAnalysisService{},
			MovieApplyHandler: func(w http.ResponseWriter, _ *http.Request, plan domain.MovieRenamePlan, dryRun bool) {
				movieApplyCalls++
				gotMoviePlan = plan
				gotMovieDryRun = dryRun
				w.WriteHeader(http.StatusAccepted)
			},
			AnimeApplyHandler: func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, dryRun bool) {
				animeApplyCalls++
				gotAnimePlan = plan
				gotAnimeDryRun = dryRun
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		animeApplyRec := doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
			"type":    {"anime"},
			"hash":    {"a99"},
			"dry_run": {"1"},
		})
		require.Equal(t, http.StatusAccepted, animeApplyRec.Code)
		require.Equal(t, 1, animeApplyCalls)
		require.Equal(t, "a99", gotAnimePlan.TorrentHash)
		require.True(t, gotAnimeDryRun)

		// Пустой type на /analysis/apply сохраняет совместимость с формой фильма.
		movieApplyForm := url.Values{
			"hash":        {"m99"},
			"main_file":   {"movie.mkv"},
			"target_name": {"Movie (2024).mkv"},
			"dry_run":     {"0"},
		}
		movieReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(movieApplyForm.Encode()))
		movieReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		movieRec := httptest.NewRecorder()
		h.ServeHTTP(movieRec, movieReq)
		require.Equal(t, http.StatusAccepted, movieRec.Code)
		require.Equal(t, 1, movieApplyCalls)
		require.Equal(t, "Movie (2024).mkv", gotMoviePlan.TargetName)
		require.False(t, gotMovieDryRun)

		// Маршруты анализа и снимков для фильмов и сериалов продолжают работать при подключённом сервисе аниме.
		kinoPostRec := doPostForm(t, h, "/zamazka/analysis", url.Values{
			"type":    {"kino"},
			"hash":    {"m99"},
			"pattern": {"%t (%y)"},
		})
		require.Equal(t, http.StatusOK, kinoPostRec.Code)

		serialPostRec := doPostForm(t, h, "/zamazka/analysis", url.Values{
			"type":    {"serial"},
			"hash":    {"s99"},
			"pattern": {"%t S%sE%e"},
		})
		require.Equal(t, http.StatusOK, serialPostRec.Code)

		kinoSnapRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis/snapshot?type=kino&hash=m99")
		require.Equal(t, http.StatusOK, kinoSnapRec.Code)

		serialSnapRec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/analysis/snapshot?type=serial&hash=s99")
		require.Equal(t, http.StatusOK, serialSnapRec.Code)
	})
}
