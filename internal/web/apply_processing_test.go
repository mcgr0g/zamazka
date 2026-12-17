package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type stubApplyProcessingService struct {
	applyMovieFn  func(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	applySeriesFn func(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	applyAnimeFn  func(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
	retryAnimeFn  func(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}

func (s *stubApplyProcessingService) ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	if s.applyMovieFn != nil {
		return s.applyMovieFn(ctx, req)
	}
	return domain.ApplyResult{}, nil
}

func (s *stubApplyProcessingService) ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	if s.applySeriesFn != nil {
		return s.applySeriesFn(ctx, req)
	}
	return domain.ApplyResult{}, nil
}

func (s *stubApplyProcessingService) ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	if s.applyAnimeFn != nil {
		return s.applyAnimeFn(ctx, req)
	}
	return domain.AnimeProcessResult{}, nil
}

func (s *stubApplyProcessingService) RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error) {
	if s.retryAnimeFn != nil {
		return s.retryAnimeFn(ctx, hash)
	}
	return domain.AnimeProcessResult{}, nil
}

func extractHiddenFormValues(form *goquery.Selection) url.Values {
	values := url.Values{}
	form.Find(`input[type="hidden"]`).Each(func(_ int, sel *goquery.Selection) {
		name, ok := sel.Attr("name")
		if ok && name != "" {
			values.Add(name, sel.AttrOr("value", ""))
		}
	})
	return values
}

func TestAnalysisForms_CarryPlanMetadataAndSerializedSnapshots(t *testing.T) {
	t.Parallel()

	t.Run("movie analysis form includes extended metadata and snapshot_json", func(t *testing.T) {
		t.Parallel()

		snap := domain.BuildInputSnapshot("m-snap-1", []domain.InputSnapshotFile{
			{Path: "Dune.2021.mkv", Size: 2048, Kind: "video"},
			{Path: "readme.txt", Size: 48, Kind: "ignored"},
		}, "movie-v1", "cfg-movie-1")

		svc := &fakeMovieAnalysisService{
			analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
				return domain.MovieAnalysisResult{
					State:          domain.MovieAnalysisStateSuccess,
					TorrentHash:    req.TorrentHash,
					TorrentName:    "Dune (2021)",
					Category:       "radarr",
					Title:          "Dune",
					Year:           "2021",
					MatchedPattern: "%t (%y)",
					Plan: &domain.MovieRenamePlan{
						TorrentHash:    req.TorrentHash,
						MainSourceFile: "Dune.2021.mkv",
						TargetName:     "Dune (2021).mkv",
						Title:          "Dune",
						Year:           "2021",
						Mode:           domain.ModeManual,
						MatchedPattern: "%t (%y)",
						DetectedParts:  []string{"Dune.2021.mkv", "Director's Cut"},
						Snapshot:       snap,
						Changes: []domain.MovieRenameChange{
							{SourcePath: "Dune.2021.mkv", TargetPath: "Dune (2021).mkv"},
						},
						SkippedFiles: []string{"extra.mkv"},
					},
				}, nil
			},
		}

		h := newMovieTestHandler(t, svc, nil)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=m-snap-1", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, applyForm.Length())
		vals := extractHiddenFormValues(applyForm)
		require.Equal(t, "m-snap-1", vals.Get("hash"))
		require.Equal(t, "Dune.2021.mkv", vals.Get("main_file"))
		require.Equal(t, "Dune (2021).mkv", vals.Get("target_name"))
		require.Equal(t, "Dune", vals.Get("title"))
		require.Equal(t, "2021", vals.Get("year"))
		require.Equal(t, "manual", vals.Get("mode"))
		require.Equal(t, "%t (%y)", vals.Get("matched_pattern"))
		require.Equal(t, []string{"Dune.2021.mkv", "Director's Cut"}, vals["detected_parts"])
		require.Equal(t, []string{"extra.mkv"}, vals["skipped"])

		var gotSnap domain.InputSnapshot
		require.NoError(t, json.Unmarshal([]byte(vals.Get("snapshot_json")), &gotSnap))
		require.Equal(t, snap, gotSnap)
	})

	t.Run("series analysis form includes season, mode, detected_parts, and snapshot_json", func(t *testing.T) {
		t.Parallel()

		snap := domain.BuildInputSnapshot("s-snap-1", []domain.InputSnapshotFile{
			{Path: "Andor.S01E01.mkv", Size: 4000, Kind: "video"},
			{Path: "Andor.S01E02.mkv", Size: 4100, Kind: "video"},
		}, "series-v1", "cfg-series-1")

		svc := &fakeSeriesAnalysisService{
			analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
				return domain.SeriesAnalysisResult{
					State:          domain.SeriesAnalysisStateSuccess,
					TorrentHash:    req.TorrentHash,
					TorrentName:    "Andor S01",
					Category:       "sonarr",
					Title:          "Andor",
					Season:         "1",
					SeasonCode:     "S01",
					MatchedPattern: "%t S%sE%e.%*",
					Plan: &domain.SeriesRenamePlan{
						TorrentHash:     req.TorrentHash,
						Title:           "Andor",
						Season:          "1",
						SeasonCode:      "S01",
						Mode:            domain.ModeAuto,
						MatchedPattern:  "%t S%sE%e.%*",
						DetectedParts:   []string{"E01", "E02"},
						FirstTargetName: "Andor - S01E01.mkv",
						LastTargetName:  "Andor - S01E02.mkv",
						RangeSummary:    "2 серии",
						Snapshot:        snap,
						Changes: []domain.SeriesRenameChange{
							{EpisodeNumber: 1, SourcePath: "Andor.S01E01.mkv", TargetPath: "Andor - S01E01.mkv", TargetName: "Andor - S01E01.mkv"},
							{EpisodeNumber: 2, SourcePath: "Andor.S01E02.mkv", TargetPath: "Andor - S01E02.mkv", TargetName: "Andor - S01E02.mkv"},
						},
					},
				}, nil
			},
		}

		h := newSeriesTestHandler(t, svc, nil)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=s-snap-1", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, applyForm.Length())
		vals := extractHiddenFormValues(applyForm)
		require.Equal(t, "serial", vals.Get("type"))
		require.Equal(t, "s-snap-1", vals.Get("hash"))
		require.Equal(t, "Andor", vals.Get("title"))
		require.Equal(t, "1", vals.Get("season"))
		require.Equal(t, "S01", vals.Get("season_code"))
		require.Equal(t, "auto", vals.Get("mode"))
		require.Equal(t, "%t S%sE%e.%*", vals.Get("matched_pattern"))
		require.Equal(t, []string{"E01", "E02"}, vals["detected_parts"])

		var gotSnap domain.InputSnapshot
		require.NoError(t, json.Unmarshal([]byte(vals.Get("snapshot_json")), &gotSnap))
		require.Equal(t, snap, gotSnap)
	})

	t.Run("anime analysis form includes serialized plan_json with snapshot", func(t *testing.T) {
		t.Parallel()

		snap := domain.BuildInputSnapshot("a-snap-1", []domain.InputSnapshotFile{
			{Path: "ep.01.mkv", Size: 5000, Kind: "video"},
			{Path: "poster.jpg", Size: 120, Kind: "poster"},
		}, "anime-v1", "cfg-anime-1")

		expectedPlan := domain.AnimeEnrichmentPlan{
			TorrentHash:            "a-snap-1",
			Title:                  "Frieren",
			SeasonCode:             "S01",
			Mode:                   domain.ModeManual,
			DefaultStrategy:        domain.StrategyRemux,
			MatchedPattern:         "[%g] %t - %e",
			FirstTargetName:        "Frieren - S01E01.mkv",
			LastTargetName:         "Frieren - S01E01.mkv",
			RangeSummary:           "Frieren - S01E01.mkv",
			PosterFile:             "poster.jpg",
			SelectedVoiceGroups:    []string{"AniLiberty"},
			SelectedSubtitleGroups: []string{"Crunchyroll"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "ep.01.mkv",
					RemuxTargetName: "Frieren - S01E01.mkv",
					FlatVideoTarget: "Frieren - S01E01.mkv",
				},
			},
			Snapshot: snap,
		}

		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				planCopy := expectedPlan
				return domain.AnimeAnalysisResult{
					State:           domain.AnimeAnalysisStateSuccess,
					TorrentHash:     req.TorrentHash,
					TorrentName:     "Frieren",
					Category:        "ani-raw",
					DefaultStrategy: domain.StrategyRemux,
					Plan:            &planCopy,
				}, nil
			},
		}

		h := newAnimeTestHandler(t, svc, nil)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=a-snap-1", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, applyForm.Length())
		vals := extractHiddenFormValues(applyForm)
		rawPlan := vals.Get("plan_json")
		require.NotEmpty(t, rawPlan)

		var gotPlan domain.AnimeEnrichmentPlan
		require.NoError(t, json.Unmarshal([]byte(rawPlan), &gotPlan))
		require.Equal(t, expectedPlan, gotPlan)
	})
}

func TestAnimeApply_PlanJSONRoundTripWithoutReAnalysisAndPriority(t *testing.T) {
	t.Parallel()

	t.Run("GET analysis -> DryRun -> Apply uses ApplyProcessing without calling AnalyzeAnime on POST", func(t *testing.T) {
		t.Parallel()

		snap := domain.BuildInputSnapshot("a-rt-1", []domain.InputSnapshotFile{
			{Path: "ep.01.mkv", Size: 5000, Kind: "video"},
			{Path: "audio/ep.01.mka", Size: 800, Kind: "audio"},
		}, "anime-v1", "cfg-anime-1")

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:            "a-rt-1",
			Title:                  "Frieren",
			SeasonCode:             "S01",
			Mode:                   domain.ModeManual,
			DefaultStrategy:        domain.StrategyFlatRename,
			MatchedPattern:         "[%g] %t - %e",
			RangeSummary:           "Frieren - S01E01.mkv",
			SelectedVoiceGroups:    []string{"AniLiberty"},
			SelectedSubtitleGroups: []string{"Crunchyroll"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "ep.01.mkv",
					RemuxTargetName: "Frieren - S01E01.mkv",
					FlatVideoTarget: "Frieren - S01E01.mkv",
				},
			},
			Snapshot: snap,
		}

		var analyzeCalls int
		analysisSvc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				analyzeCalls++
				planCopy := plan
				return domain.AnimeAnalysisResult{
					State:           domain.AnimeAnalysisStateSuccess,
					TorrentHash:     req.TorrentHash,
					TorrentName:     "Frieren",
					Category:        "ani-raw",
					DefaultStrategy: domain.StrategyFlatRename,
					Plan:            &planCopy,
				}, nil
			},
		}

		var applyReqs []*domain.AnimeApplyRequest
		applySvc := &stubApplyProcessingService{
			applyAnimeFn: func(_ context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
				applyReqs = append(applyReqs, req)
				state := domain.AnimeProcessStateStarted
				if req.DryRun {
					state = domain.AnimeProcessStateDryRun
				}
				return domain.AnimeProcessResult{
					TorrentHash:        req.Plan.TorrentHash,
					Title:              req.Plan.Title,
					SeasonCode:         req.Plan.SeasonCode,
					Strategy:           req.Strategy,
					State:              state,
					DryRun:             req.DryRun,
					SourcePath:         "/downloads/ani-raw/frieren",
					TargetPath:         "/media/anime/Frieren/Season 01",
					TargetCategory:     "ani-raw",
					RemuxTag:           "zamazano",
					BuildEpisodesCount: 1,
					Operations: []domain.AnimePlannedFileOp{
						{Kind: "episode", SourcePath: "ep.01.mkv", TargetPath: "/media/anime/Frieren/Season 01/Frieren - S01E01.mkv"},
					},
				}, nil
			},
		}

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:        sampleWelcomeInfo(),
			Downloads:       &stubDownloadsService{},
			AnimeAnalysis:   analysisSvc,
			ApplyProcessing: applySvc,
		})
		require.NoError(t, err)

		// 1. Load analysis page once.
		getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=a-rt-1", http.NoBody)
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, getReq)
		require.Equal(t, http.StatusOK, getRec.Code)
		require.Equal(t, 1, analyzeCalls)

		analysisDoc, err := goquery.NewDocumentFromReader(getRec.Body)
		require.NoError(t, err)
		analysisForm := analysisDoc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, analysisForm.Length())

		// 2. Submit DryRun with switched strategy "remux".
		dryForm := extractHiddenFormValues(analysisForm)
		dryForm.Set("strategy", "remux")
		dryForm.Set("dry_run", "1")

		dryRec := doPostForm(t, h, "/zamazka/analysis/apply", dryForm)
		require.Equal(t, http.StatusOK, dryRec.Code)
		require.Equal(t, 1, analyzeCalls, "POST DryRun with plan_json must not re-run AnalyzeAnime")
		require.Len(t, applyReqs, 1)
		require.True(t, applyReqs[0].DryRun)
		require.Equal(t, domain.StrategyRemux, applyReqs[0].Strategy)
		require.Equal(t, snap, applyReqs[0].Plan.Snapshot)

		dryDoc, err := goquery.NewDocumentFromReader(dryRec.Body)
		require.NoError(t, err)
		require.Contains(t, dryDoc.Find(`[data-state="dry_run"]`).Text(), "Пробный запуск (DryRun)")
		dryApplyForm := dryDoc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, dryApplyForm.Length())
		require.NotEmpty(t, dryApplyForm.Find(`input[name="plan_json"]`).AttrOr("value", ""))

		// 3. Submit Apply from DryRun result screen.
		finalForm := extractHiddenFormValues(dryApplyForm)
		finalForm.Set("dry_run", "0")

		applyRec := doPostForm(t, h, "/zamazka/analysis/apply", finalForm)
		require.Equal(t, http.StatusAccepted, applyRec.Code)
		require.Equal(t, 1, analyzeCalls, "POST Apply from DryRun must not re-run AnalyzeAnime")
		require.Len(t, applyReqs, 2)
		require.False(t, applyReqs[1].DryRun)
		require.Equal(t, domain.StrategyRemux, applyReqs[1].Strategy)
		require.Equal(t, domain.StrategyRemux, applyReqs[1].Plan.SelectedStrategy)
		require.Equal(t, snap, applyReqs[1].Plan.Snapshot)
	})

	t.Run("missing or malformed plan_json returns 400 when ApplyProcessing is wired without calling AnalyzeAnime", func(t *testing.T) {
		t.Parallel()

		var analyzeCalls int
		var applyCalls int
		h, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			AnimeAnalysis: &fakeAnimeAnalysisService{
				analyzeFn: func(_ context.Context, _ domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
					analyzeCalls++
					return domain.AnimeAnalysisResult{}, nil
				},
			},
			ApplyProcessing: &stubApplyProcessingService{
				applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
					applyCalls++
					return domain.AnimeProcessResult{}, nil
				},
			},
		})
		require.NoError(t, err)

		for _, tc := range []struct {
			name string
			form url.Values
		}{
			{
				name: "missing plan_json",
				form: url.Values{
					"type":     {"anime"},
					"hash":     {"h-missing"},
					"strategy": {"remux"},
					"dry_run":  {"0"},
				},
			},
			{
				name: "invalid plan_json",
				form: url.Values{
					"type":      {"anime"},
					"hash":      {"h-missing"},
					"plan_json": {"{not-json"},
					"strategy":  {"remux"},
					"dry_run":   {"0"},
				},
			},
			{
				name: "mismatched hash in form vs plan_json",
				form: url.Values{
					"type":      {"anime"},
					"hash":      {"h-other"},
					"plan_json": {`{"TorrentHash":"h-missing"}`},
					"dry_run":   {"0"},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := doPostForm(t, h, "/zamazka/analysis/apply", tc.form)
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Zero(t, analyzeCalls)
				require.Zero(t, applyCalls)

				doc, docErr := goquery.NewDocumentFromReader(rec.Body)
				require.NoError(t, docErr)
				require.NotEmpty(t, doc.Find(`[role="alert"]`).Text())
			})
		}
	})

	t.Run("interceptor priority: AnimeApplyHandler > ApplyProcessing > AnimeProcessing", func(t *testing.T) {
		t.Parallel()

		planPayload, err := json.Marshal(domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-prio",
			Title:           "Frieren",
			DefaultStrategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)

		var interceptorCalled bool
		var applySvcCalled bool
		var legacySvcCalled bool

		hInterceptor, err := NewHandler("/zamazka", Dependencies{
			ApplyProcessing: &stubApplyProcessingService{
				applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
					applySvcCalled = true
					return domain.AnimeProcessResult{}, nil
				},
			},
			AnimeProcessing: &stubAnimeProcessingService{
				processFn: func(_ context.Context, _ domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
					legacySvcCalled = true
					return domain.AnimeProcessResult{}, nil
				},
			},
			AnimeApplyHandler: func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, _ bool) {
				interceptorCalled = true
				require.Equal(t, domain.StrategyRemux, plan.SelectedStrategy)
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		rec := doPostForm(t, hInterceptor, "/zamazka/analysis/apply", url.Values{
			"type":      {"anime"},
			"hash":      {"h-prio"},
			"strategy":  {"remux"},
			"plan_json": {string(planPayload)},
		})
		require.Equal(t, http.StatusAccepted, rec.Code)
		require.True(t, interceptorCalled)
		require.False(t, applySvcCalled)
		require.False(t, legacySvcCalled)

		var applyCount int
		hApply, err := NewHandler("/zamazka", Dependencies{
			ApplyProcessing: &stubApplyProcessingService{
				applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
					applyCount++
					return domain.AnimeProcessResult{
						TorrentHash: "h-prio",
						Strategy:    domain.StrategyRemux,
						State:       domain.AnimeProcessStateStarted,
					}, nil
				},
			},
			AnimeProcessing: &stubAnimeProcessingService{
				processFn: func(_ context.Context, _ domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
					legacySvcCalled = true
					return domain.AnimeProcessResult{}, nil
				},
			},
		})
		require.NoError(t, err)

		recApply := doPostForm(t, hApply, "/zamazka/analysis/apply", url.Values{
			"type":      {"anime"},
			"hash":      {"h-prio"},
			"strategy":  {"remux"},
			"plan_json": {string(planPayload)},
		})
		require.Equal(t, http.StatusAccepted, recApply.Code)
		require.Equal(t, 1, applyCount)
		require.False(t, legacySvcCalled)
	})
}

func TestAnimeApplyAndRetry_ApplyProcessingErrorsAndDiagnostics(t *testing.T) {
	t.Parallel()

	planPayload, err := json.Marshal(domain.AnimeEnrichmentPlan{
		TorrentHash:     "h-err-1",
		Title:           "One Punch Man",
		SeasonCode:      "S02",
		DefaultStrategy: domain.StrategyFlatRename,
		Snapshot: domain.BuildInputSnapshot("h-err-1", []domain.InputSnapshotFile{
			{Path: "ep.01.mkv", Size: 1000, Kind: "video"},
		}, "anime-v1", "cfg-1"),
	})
	require.NoError(t, err)

	t.Run("snapshot mismatch renders 409 with repeat analysis button under base_path", func(t *testing.T) {
		t.Parallel()

		h, hErr := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			ApplyProcessing: &stubApplyProcessingService{
				applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
					return domain.AnimeProcessResult{}, domain.ErrApplySnapshotMismatch
				},
				retryAnimeFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
					return domain.AnimeProcessResult{}, domain.ErrApplySnapshotMismatch
				},
			},
		})
		require.NoError(t, hErr)

		for _, rec := range []*httptest.ResponseRecorder{
			doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
				"type":      {"anime"},
				"hash":      {"h-err-1"},
				"strategy":  {"flat_rename"},
				"plan_json": {string(planPayload)},
				"dry_run":   {"0"},
			}),
			doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-err-1"}}),
		} {
			require.Equal(t, http.StatusConflict, rec.Code)
			doc, docErr := goquery.NewDocumentFromReader(rec.Body)
			require.NoError(t, docErr)
			alert := doc.Find(`[role="alert"]`)
			require.Contains(t, alert.Text(), "Файлы изменились")
			retryLink := alert.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err-1"]`)
			require.Equal(t, 1, retryLink.Length())
			require.Contains(t, retryLink.Text(), "Повторить анализ")
			require.Equal(t, 0, doc.Find(`[data-state="completed"]`).Length())
		}
	})

	t.Run("corrupted plan on retry renders 422 with repeat analysis button", func(t *testing.T) {
		t.Parallel()

		h, hErr := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			ApplyProcessing: &stubApplyProcessingService{
				retryAnimeFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
					return domain.AnimeProcessResult{}, domain.ErrApplyPlanCorrupted
				},
			},
		})
		require.NoError(t, hErr)

		rec := doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-err-1"}})
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, docErr := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, docErr)
		alert := doc.Find(`[role="alert"]`)
		require.Contains(t, alert.Text(), "поврежд")
		retryLink := alert.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err-1"]`)
		require.Equal(t, 1, retryLink.Length())
		require.Contains(t, retryLink.Text(), "Повторить анализ")
	})

	t.Run("partial failure renders failed step, executed steps, and remaining steps with 500 or 503", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name       string
			cause      error
			wantStatus int
		}{
			{
				name:       "generic failure returns 500",
				cause:      errors.New("permission denied"),
				wantStatus: http.StatusInternalServerError,
			},
			{
				name:       "qBittorrent unavailable mid-apply returns 503",
				cause:      fmt.Errorf("wrapped: %w", domain.ErrApplyQBittorrentUnavailable),
				wantStatus: http.StatusServiceUnavailable,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				partialErr := &domain.ApplyPartialError{
					ContentType:     domain.CategoryAnime,
					TorrentHash:     "h-err-1",
					FailedStage:     domain.ApplyStageRename,
					FailedStepLabel: "rename episode: ep.02.mkv -> One Punch Man - S02E02.mkv",
					ExecutedSteps: []domain.ApplyExecutedStep{
						{
							Kind:       domain.ApplyStepKindRename,
							Label:      "rename episode: ep.01.mkv -> One Punch Man - S02E01.mkv",
							SourcePath: "ep.01.mkv",
							TargetPath: "One Punch Man - S02E01.mkv",
						},
					},
					RemainingSteps: []domain.ApplyExecutedStep{
						{
							Kind:       domain.ApplyStepKindRename,
							Label:      "rename episode: ep.02.mkv -> One Punch Man - S02E02.mkv",
							SourcePath: "ep.02.mkv",
							TargetPath: "One Punch Man - S02E02.mkv",
						},
						{
							Kind:       domain.ApplyStepKindCategory,
							Label:      "set category ani-ready",
							SourcePath: "ani-raw",
							TargetPath: "ani-ready",
						},
					},
					Cause: tc.cause,
				}

				h, hErr := NewHandler("/zamazka", Dependencies{
					Overview:  sampleWelcomeInfo(),
					Downloads: &stubDownloadsService{},
					ApplyProcessing: &stubApplyProcessingService{
						applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
							return domain.AnimeProcessResult{}, partialErr
						},
					},
				})
				require.NoError(t, hErr)

				rec := doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
					"type":      {"anime"},
					"hash":      {"h-err-1"},
					"strategy":  {"flat_rename"},
					"plan_json": {string(planPayload)},
					"dry_run":   {"0"},
				})
				require.Equal(t, tc.wantStatus, rec.Code)

				doc, docErr := goquery.NewDocumentFromReader(rec.Body)
				require.NoError(t, docErr)
				require.Equal(t, 0, doc.Find(`[data-state="completed"]`).Length())

				alertText := doc.Find(`[role="alert"]`).Text()
				require.Contains(t, alertText, "rename episode: ep.02.mkv -> One Punch Man - S02E02.mkv")

				executedText := doc.Find(`[data-section="executed-steps"]`).Text()
				require.Contains(t, executedText, "Что уже сделано")
				require.Contains(t, executedText, "ep.01.mkv")
				require.Contains(t, executedText, "One Punch Man - S02E01.mkv")

				remainingText := doc.Find(`[data-section="remaining-steps"]`).Text()
				require.Contains(t, remainingText, "Не выполнено")
				require.Contains(t, remainingText, "ep.02.mkv")
				require.Contains(t, remainingText, "ani-ready")
			})
		}
	})

	t.Run("history save failure after external success renders 500 with distinct diagnostic and executed steps", func(t *testing.T) {
		t.Parallel()

		histErr := &domain.ApplyPartialError{
			ContentType:       domain.CategoryAnime,
			TorrentHash:       "h-err-1",
			FailedStage:       domain.ApplyStageSaveHistory,
			FailedStepLabel:   "save anime history",
			ExternalSucceeded: true,
			ExecutedSteps: []domain.ApplyExecutedStep{
				{
					Kind:       domain.ApplyStepKindRename,
					Label:      "rename episode: ep.01.mkv -> One Punch Man - S02E01.mkv",
					SourcePath: "ep.01.mkv",
					TargetPath: "One Punch Man - S02E01.mkv",
				},
				{
					Kind:       domain.ApplyStepKindCategory,
					Label:      "set category ani-ready",
					SourcePath: "ani-raw",
					TargetPath: "ani-ready",
				},
				{
					Kind:       domain.ApplyStepKindIgnore,
					Label:      "write ignore /downloads/Fonts/.ignore",
					TargetPath: "/downloads/Fonts/.ignore",
				},
			},
			Cause: fmt.Errorf("%w: database locked", domain.ErrApplyHistorySaveFailed),
		}

		h, hErr := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			ApplyProcessing: &stubApplyProcessingService{
				applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
					return domain.AnimeProcessResult{}, histErr
				},
			},
		})
		require.NoError(t, hErr)

		rec := doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
			"type":      {"anime"},
			"hash":      {"h-err-1"},
			"strategy":  {"flat_rename"},
			"plan_json": {string(planPayload)},
			"dry_run":   {"0"},
		})
		require.Equal(t, http.StatusInternalServerError, rec.Code)

		doc, docErr := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, docErr)
		require.Equal(t, 0, doc.Find(`[data-state="completed"]`).Length())

		alertText := doc.Find(`[role="alert"]`).Text()
		require.Contains(t, alertText, "Ошибка сохранения истории")
		require.Contains(t, alertText, "qBittorrent")
		require.Contains(t, alertText, "историю")

		executedText := doc.Find(`[data-section="executed-steps"]`).Text()
		require.Contains(t, executedText, "Что уже сделано")
		require.Contains(t, executedText, "One Punch Man - S02E01.mkv")
		require.Contains(t, executedText, "ani-ready")
		require.Contains(t, executedText, "/downloads/Fonts/.ignore")
	})

	t.Run("apply precheck error mappings cover 404, 422, 503", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name       string
			err        error
			wantStatus int
			wantSubstr string
		}{
			{
				name:       "404 ErrApplyDownloadNotFound",
				err:        domain.ErrApplyDownloadNotFound,
				wantStatus: http.StatusNotFound,
				wantSubstr: "не найдена",
			},
			{
				name:       "503 ErrApplyQBittorrentUnavailable",
				err:        domain.ErrApplyQBittorrentUnavailable,
				wantStatus: http.StatusServiceUnavailable,
				wantSubstr: "qBittorrent",
			},
			{
				name:       "422 ErrApplyTargetCategoryNotSet",
				err:        domain.ErrApplyTargetCategoryNotSet,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "целевой категории",
			},
			{
				name:       "422 ErrApplyInvalidSnapshot",
				err:        domain.ErrApplyInvalidSnapshot,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "Снимок",
			},
			{
				name:       "422 ErrApplyInvalidPlan",
				err:        domain.ErrApplyInvalidPlan,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "план",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h, hErr := NewHandler("/zamazka", Dependencies{
					Overview:  sampleWelcomeInfo(),
					Downloads: &stubDownloadsService{},
					ApplyProcessing: &stubApplyProcessingService{
						applyAnimeFn: func(_ context.Context, _ *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
							return domain.AnimeProcessResult{}, tc.err
						},
					},
				})
				require.NoError(t, hErr)

				rec := doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
					"type":      {"anime"},
					"hash":      {"h-err-1"},
					"strategy":  {"flat_rename"},
					"plan_json": {string(planPayload)},
					"dry_run":   {"0"},
				})
				require.Equal(t, tc.wantStatus, rec.Code)

				doc, docErr := goquery.NewDocumentFromReader(rec.Body)
				require.NoError(t, docErr)
				require.Contains(t, doc.Find(`[role="alert"]`).Text(), tc.wantSubstr)
				if tc.wantStatus == http.StatusNotFound {
					require.Equal(t, 0, doc.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err-1"]`).Length())
				} else {
					require.GreaterOrEqual(t, doc.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err-1"]`).Length(), 1)
				}
			})
		}
	})

	t.Run("POST /anime/retry via ApplyProcessing returns 202 and respects AnimeRetryHandler priority", func(t *testing.T) {
		t.Parallel()

		var applyRetryHash string
		h, hErr := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			ApplyProcessing: &stubApplyProcessingService{
				retryAnimeFn: func(_ context.Context, hash string) (domain.AnimeProcessResult, error) {
					applyRetryHash = hash
					return domain.AnimeProcessResult{
						TorrentHash: hash,
						Title:       "One Punch Man",
						SeasonCode:  "S02",
						Strategy:    domain.StrategyRemux,
						State:       domain.AnimeProcessStateStarted,
					}, nil
				},
			},
			AnimeProcessing: &stubAnimeProcessingService{
				retryFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
					t.Fatal("AnimeProcessing.RetryAnimeRemux must not be called when ApplyProcessing is set")
					return domain.AnimeProcessResult{}, nil
				},
			},
		})
		require.NoError(t, hErr)

		rec := doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-retry-apply"}})
		require.Equal(t, http.StatusAccepted, rec.Code)
		require.Equal(t, "h-retry-apply", applyRetryHash)

		var handlerHash string
		hOverride, hErr := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			ApplyProcessing: &stubApplyProcessingService{
				retryAnimeFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
					t.Fatal("ApplyProcessing.RetryAnimeRemux must not be called when AnimeRetryHandler is set")
					return domain.AnimeProcessResult{}, nil
				},
			},
			AnimeRetryHandler: func(w http.ResponseWriter, _ *http.Request, hash string) {
				handlerHash = hash
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, hErr)

		recOverride := doPostForm(t, hOverride, "/zamazka/anime/retry", url.Values{"hash": {"h-override"}})
		require.Equal(t, http.StatusAccepted, recOverride.Code)
		require.Equal(t, "h-override", handlerHash)
	})
}
