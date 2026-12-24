package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func newAnimeProcessingTestHandler(
	t *testing.T,
	analysisSvc AnimeAnalysisService,
	processingSvc AnimeProcessingService,
) http.Handler {
	t.Helper()

	h, err := NewHandler("/zamazka", Dependencies{
		Overview:        sampleWelcomeInfo(),
		Downloads:       &stubDownloadsService{},
		AnimeAnalysis:   analysisSvc,
		AnimeProcessing: processingSvc,
	})
	require.NoError(t, err)
	return h
}

func testAnimeAnalysisSvc(hash string, defaultStrategy domain.AnimeStrategy) *fakeAnimeAnalysisService {
	return &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			return domain.AnimeAnalysisResult{
				State:           domain.AnimeAnalysisStateSuccess,
				TorrentHash:     req.TorrentHash,
				TorrentName:     "One Punch Man TV-2",
				Category:        "ani-raw",
				DefaultStrategy: defaultStrategy,
				Title:           "One Punch Man",
				Season:          "2",
				SeasonCode:      "S02",
				EditablePattern: "[%g] %t S%s ep.%e%*",
				Plan: &domain.AnimeEnrichmentPlan{
					TorrentHash:     hash,
					Title:           "One Punch Man",
					SeasonCode:      "S02",
					DefaultStrategy: defaultStrategy,
					MatchedPattern:  "[%g] %t S%s ep.%e%*",
					FirstTargetName: "One Punch Man - S02E01.mkv",
					LastTargetName:  "One Punch Man - S02E02.mkv",
					RangeSummary:    "One Punch Man - S02E01.mkv ... One Punch Man - S02E02.mkv",
					PosterFile:      "poster.jpg",
					ExtraFiles:      []string{"extra/NCOP.mkv"},
					FontFiles:       []string{"Fonts/Main.ttf"},
					Episodes: []domain.AnimeEpisodePlan{
						{
							EpisodeNumber:   1,
							EpisodeCode:     "E01",
							VideoSourcePath: "ep.01.mkv",
							RemuxTargetName: "One Punch Man - S02E01.mkv",
							FlatVideoTarget: "One Punch Man - S02E01.mkv",
						},
					},
				},
			}, nil
		},
	}
}

func TestAnimeProcessingWeb_ApplyDryRunRemuxAndRoundTrip(t *testing.T) {
	t.Parallel()

	var analyzeReqs []domain.AnimeAnalysisRequest
	var processReqs []domain.AnimeProcessRequest

	analysisSvc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			analyzeReqs = append(analyzeReqs, req)
			return domain.AnimeAnalysisResult{
				State:           domain.AnimeAnalysisStateConflicts,
				TorrentHash:     req.TorrentHash,
				TorrentName:     "One Punch Man TV-2",
				Category:        "ani-raw",
				DefaultStrategy: domain.StrategyFlatRename,
				Title:           req.Title,
				Season:          req.Season,
				SeasonCode:      "S03",
				EditablePattern: req.Pattern,
				Plan: &domain.AnimeEnrichmentPlan{
					TorrentHash:            req.TorrentHash,
					Title:                  req.Title,
					SeasonCode:             "S03",
					DefaultStrategy:        domain.StrategyFlatRename,
					MatchedPattern:         req.Pattern,
					RangeSummary:           req.Title + " - S03E01.mkv",
					SelectedVoiceGroups:    []string{"AniPlague"},
					SelectedSubtitleGroups: []string{"Crunchyroll"},
					Episodes: []domain.AnimeEpisodePlan{
						{
							EpisodeNumber:   1,
							EpisodeCode:     "E01",
							VideoSourcePath: "ep.01 alt.mkv",
							RemuxTargetName: req.Title + " - S03E01.mkv",
							FlatVideoTarget: req.Title + " - S03E01.mkv",
						},
					},
				},
			}, nil
		},
	}

	processingSvc := &stubAnimeProcessingService{
		processFn: func(_ context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
			processReqs = append(processReqs, req)
			state := domain.AnimeProcessStateStarted
			if req.DryRun {
				state = domain.AnimeProcessStateDryRun
			}
			return domain.AnimeProcessResult{
				TorrentHash:         req.Plan.TorrentHash,
				Title:               req.Plan.Title,
				SeasonCode:          req.Plan.SeasonCode,
				Strategy:            req.Strategy,
				State:               state,
				DryRun:              req.DryRun,
				SourcePath:          "/downloads/ani-raw/opm",
				TargetPath:          "/media/anime/One Punch Man Custom/Season 03",
				TargetCategory:      "ani-raw",
				RemuxTag:            "zamazano",
				ReusedEpisodesCount: 1,
				BuildEpisodesCount:  2,
				Warnings:            []string{"Проверка свободного места выполнена для оставшихся эпизодов."},
				Operations: []domain.AnimePlannedFileOp{
					{Kind: "episode", SourcePath: "ep.01 alt.mkv", TargetPath: "/media/anime/One Punch Man Custom/Season 03/One Punch Man Custom - S03E01.mkv", ReuseReady: true},
					{Kind: "track", SourcePath: "RUS/AniPlague/ep.01.mka", TargetPath: "One Punch Man Custom - S03E01.mkv", Language: "ru", Group: "AniPlague"},
					{Kind: "poster", SourcePath: "poster.jpg", TargetPath: "/media/anime/One Punch Man Custom/Season 03/poster.jpg"},
					{Kind: "extra", SourcePath: "extra/NCOP.mkv", TargetPath: "/media/anime/One Punch Man Custom/Season 03/extras/NCOP.mkv"},
					{Kind: "font", SourcePath: "Fonts/Main.ttf", TargetPath: "Main.ttf"},
				},
			}, nil
		},
	}

	h := newAnimeProcessingTestHandler(t, analysisSvc, processingSvc)

	// Step 1: submit DryRun from analysis with manual pattern, group preferences, conflict roles, and remux strategy.
	dryRunForm := url.Values{
		"type":                  {"anime"},
		"hash":                  {"h-dry-1"},
		"manual":                {"1"},
		"pattern":               {"%t - S%sE%e [%g]"},
		"title":                 {"One Punch Man Custom"},
		"season":                {"3"},
		"voice_group_name_0":    {"AniPlague"},
		"voice_group_enabled_0": {"1"},
		"voice_group_order_0":   {"1"},
		"voice_group_name_1":    {"SHIZA Project"},
		"voice_group_enabled_1": {"0"},
		"voice_group_order_1":   {"2"},
		"sub_group_name_0":      {"Crunchyroll"},
		"sub_group_enabled_0":   {"1"},
		"sub_group_order_0":     {"1"},
		"ep_num_0":              {"1"},
		"ep_0_path_0":           {"ep.01[BDRemux].mkv"},
		"ep_0_role_0":           {"extra"},
		"ep_0_path_1":           {"ep.01 alt.mkv"},
		"ep_0_role_1":           {"main"},
		"strategy":              {"remux"},
		"dry_run":               {"1"},
	}

	dryReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(dryRunForm.Encode()))
	dryReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dryRec := httptest.NewRecorder()
	h.ServeHTTP(dryRec, dryReq)

	require.Equal(t, http.StatusOK, dryRec.Code)
	require.Len(t, processReqs, 1)
	require.True(t, processReqs[0].DryRun)
	require.Equal(t, domain.StrategyRemux, processReqs[0].Strategy)

	doc, err := goquery.NewDocumentFromReader(dryRec.Body)
	require.NoError(t, err)
	require.Equal(t, 0, doc.Find("script").Length())
	require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
	require.Equal(t, "/zamazka/analysis?type=anime&hash=h-dry-1", doc.Find(`header.nested-header a`).AttrOr("href", ""))
	require.Contains(t, doc.Find(`[data-state="dry_run"]`).Text(), "Пробный запуск (DryRun)")

	pageText := doc.Text()
	require.Contains(t, pageText, "remux")
	require.Contains(t, pageText, "/downloads/ani-raw/opm")
	require.Contains(t, pageText, "/media/anime/One Punch Man Custom/Season 03")
	require.Contains(t, pageText, "zamazano")
	require.Contains(t, pageText, "AniPlague")
	require.Contains(t, pageText, "NCOP.mkv")
	require.Contains(t, pageText, "Main.ttf")
	require.Contains(t, pageText, "Переиспользуется")
	require.Contains(t, pageText, "Проверка свободного места")
	require.Equal(t, 1, doc.Find(`a[href="/zamazka/downloads?type=anime"]`).Length())

	// Step 2: extract every hidden input and submit button from the DryRun apply form and submit it.
	applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
	require.Equal(t, 1, applyForm.Length())
	require.Equal(t, "multipart/form-data", applyForm.AttrOr("enctype", ""))
	require.Equal(t, 0, applyForm.Find(`input[name="voice_group_name_0"]`).Length())
	require.Equal(t, 0, applyForm.Find(`input[name="sub_group_name_0"]`).Length())
	require.Equal(t, 0, applyForm.Find(`input[name="ep_num_0"]`).Length())
	require.Equal(t, 0, applyForm.Find(`input[name="manual"]`).Length())
	require.Equal(t, 0, applyForm.Find(`input[name="pattern"]`).Length())
	submitBtn := applyForm.Find(`button[type="submit"][name="dry_run"][value="0"]`)
	require.Equal(t, 1, submitBtn.Length())
	require.Contains(t, submitBtn.Text(), "Применить")

	roundTripForm := url.Values{}
	applyForm.Find(`input[type="hidden"]`).Each(func(_ int, sel *goquery.Selection) {
		name, ok := sel.Attr("name")
		if ok && name != "" {
			roundTripForm.Add(name, sel.AttrOr("value", ""))
		}
	})
	roundTripForm.Set("dry_run", submitBtn.AttrOr("value", ""))

	applyReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(roundTripForm.Encode()))
	applyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	applyRec := httptest.NewRecorder()
	h.ServeHTTP(applyRec, applyReq)

	require.Equal(t, http.StatusAccepted, applyRec.Code)
	require.Len(t, analyzeReqs, 1, "DryRun -> Apply must decode plan_json without re-running AnalyzeAnime")
	require.NotEmpty(t, roundTripForm.Get("plan_json"))
	require.Len(t, processReqs, 2)
	require.Equal(t, processReqs[0].Plan, processReqs[1].Plan)
	require.False(t, processReqs[1].DryRun)
	require.Equal(t, domain.StrategyRemux, processReqs[1].Strategy)

	applyDoc, err := goquery.NewDocumentFromReader(applyRec.Body)
	require.NoError(t, err)
	require.Contains(t, applyDoc.Find(`[data-state="started"]`).Text(), "Переупаковка запущена в фоне")
	require.Equal(t, 1, applyDoc.Find(`a[href="/zamazka/downloads?type=anime"]`).Length())
}

func TestAnimeProcessingWeb_CompletedFlatRenameAndDryRun(t *testing.T) {
	t.Parallel()

	analysisSvc := testAnimeAnalysisSvc("h-flat-1", domain.StrategyFlatRename)
	processingSvc := &stubAnimeProcessingService{
		processFn: func(_ context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
			state := domain.AnimeProcessStateCompleted
			if req.DryRun {
				state = domain.AnimeProcessStateDryRun
			}
			return domain.AnimeProcessResult{
				TorrentHash:        req.Plan.TorrentHash,
				Title:              req.Plan.Title,
				SeasonCode:         req.Plan.SeasonCode,
				Strategy:           domain.StrategyFlatRename,
				State:              state,
				DryRun:             req.DryRun,
				SourcePath:         "/downloads/ani-raw/opm",
				TargetPath:         "/downloads/ani-raw/opm/One Punch Man",
				TargetCategory:     "ani-ready",
				BuildEpisodesCount: 1,
				Operations: []domain.AnimePlannedFileOp{
					{Kind: "episode", SourcePath: "opm/ep.01.mkv", TargetPath: "opm/One Punch Man - S02E01.mkv"},
					{Kind: "ignore", TargetPath: "/downloads/ani-raw/opm/Fonts/.ignore"},
				},
			}, nil
		},
	}

	h := newAnimeProcessingTestHandler(t, analysisSvc, processingSvc)

	t.Run("DryRun for flat_rename shows planned operations and apply button", func(t *testing.T) {
		dryForm := url.Values{
			"type":     {"anime"},
			"hash":     {"h-flat-1"},
			"strategy": {"flat_rename"},
			"dry_run":  {"1"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(dryForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[data-state="dry_run"]`).Text(), "Пробный запуск (DryRun)")
		require.Contains(t, doc.Text(), "flat-rename")
		require.Contains(t, doc.Text(), "ani-ready")
		require.Contains(t, doc.Text(), "/downloads/ani-raw/opm/Fonts/.ignore")
		require.Equal(t, "flat_rename", doc.Find(`form[action="/zamazka/analysis/apply"] input[name="strategy"]`).AttrOr("value", ""))
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Length())
	})

	t.Run("completed flat_rename renders 200 without apply form", func(t *testing.T) {
		form := url.Values{
			"type":     {"anime"},
			"hash":     {"h-flat-1"},
			"strategy": {"flat_rename"},
			"dry_run":  {"0"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 0, doc.Find("script").Length())
		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
		require.Contains(t, doc.Find(`[data-state="completed"]`).Text(), "Готово")
		require.Contains(t, doc.Text(), "flat-rename")
		require.Contains(t, doc.Text(), "ani-ready")
		require.Contains(t, doc.Text(), "/downloads/ani-raw/opm/Fonts/.ignore")
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/downloads?type=anime"]`).Length())
	})
}

func TestAnimeProcessingWeb_RetryPostSuccessAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("POST /anime/retry calls RetryAnimeRemux and renders 202 result page", func(t *testing.T) {
		var retriedHash string
		processingSvc := &stubAnimeProcessingService{
			retryFn: func(_ context.Context, hash string) (domain.AnimeProcessResult, error) {
				retriedHash = hash
				return domain.AnimeProcessResult{
					TorrentHash:         hash,
					Title:               "One Punch Man",
					SeasonCode:          "S02",
					Strategy:            domain.StrategyRemux,
					State:               domain.AnimeProcessStateStarted,
					SourcePath:          "/downloads/ani-raw/opm",
					TargetPath:          "/media/anime/One Punch Man/Season 02",
					TargetCategory:      "ani-raw",
					RemuxTag:            "zamazano",
					ReusedEpisodesCount: 2,
					BuildEpisodesCount:  1,
					Operations: []domain.AnimePlannedFileOp{
						{Kind: "episode", SourcePath: "ep.03.mkv", TargetPath: "/media/anime/One Punch Man/Season 02/One Punch Man - S02E03.mkv"},
					},
				}, nil
			},
		}

		h := newAnimeProcessingTestHandler(t, nil, processingSvc)
		rec := doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-retry-1"}})

		require.Equal(t, http.StatusAccepted, rec.Code)
		require.Equal(t, "h-retry-1", retriedHash)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 0, doc.Find("script").Length())
		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
		require.Equal(t, "/zamazka/downloads?type=anime", doc.Find(`header.nested-header a`).AttrOr("href", ""))
		require.Contains(t, doc.Find(`[data-state="started"]`).Text(), "Переупаковка запущена в фоне")
		require.Contains(t, doc.Text(), "zamazano")
		require.Contains(t, doc.Text(), "One Punch Man - S02E03.mkv")
		require.GreaterOrEqual(t, doc.Find(`a[href="/zamazka/downloads?type=anime"]`).Length(), 1)
	})

	t.Run("POST /anime/retry returns 400 when hash is empty", func(t *testing.T) {
		h := newAnimeProcessingTestHandler(t, nil, &stubAnimeProcessingService{})
		rec := doPostForm(t, h, "/zamazka/anime/retry", url.Values{})
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("error mappings for apply and retry cover 404, 409, 422, 503, 500", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantStatus int
			wantSubstr string
			useRetry   bool
		}{
			{
				name:       "503 qBittorrent unavailable on apply",
				err:        fmt.Errorf("wrapped: %w", domain.ErrAnimeProcQBittorrentUnavailable),
				wantStatus: http.StatusServiceUnavailable,
				wantSubstr: "qBittorrent",
			},
			{
				name:       "404 download not found on apply",
				err:        domain.ErrAnimeProcDownloadNotFound,
				wantStatus: http.StatusNotFound,
				wantSubstr: "не найдена",
			},
			{
				name:       "409 already active on retry",
				err:        domain.ErrAnimeProcAlreadyActive,
				wantStatus: http.StatusConflict,
				wantSubstr: "уже выполняется",
				useRetry:   true,
			},
			{
				name:       "409 target path conflict",
				err:        domain.ErrAnimeProcTargetPathConflict,
				wantStatus: http.StatusConflict,
				wantSubstr: "уже занят",
			},
			{
				name:       "409 remux finalization stage conflict",
				err:        domain.ErrHistoryRemuxStageConflict,
				wantStatus: http.StatusConflict,
				wantSubstr: "финализация",
			},
			{
				name:       "422 invalid apply plan",
				err:        fmt.Errorf("%w: anime title is invalid", domain.ErrApplyInvalidPlan),
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "недействителен",
			},
			{
				name:       "422 source path missing",
				err:        domain.ErrAnimeProcSourcePathMissing,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "исходный каталог",
			},
			{
				name:       "422 target category not set",
				err:        domain.ErrAnimeProcTargetCategoryNotSet,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "целевой категории",
			},
			{
				name:       "422 target overlaps source",
				err:        domain.ErrAnimeProcTargetOverlapsSource,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "совпадает",
			},
			{
				name:       "422 mkvmerge unavailable",
				err:        domain.ErrAnimeProcMKVMergeUnavailable,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "mkvmerge",
			},
			{
				name:       "422 insufficient disk space",
				err:        domain.ErrAnimeProcInsufficientDiskSpace,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "места",
			},
			{
				name:       "422 insufficient inodes",
				err:        domain.ErrAnimeProcInsufficientInodes,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "индексных дескрипторов",
			},
			{
				name:       "422 no retry plan",
				err:        domain.ErrAnimeProcNoRetryPlan,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "анализ",
				useRetry:   true,
			},
			{
				name:       "422 invalid strategy",
				err:        domain.ErrAnimeProcInvalidStrategy,
				wantStatus: http.StatusUnprocessableEntity,
				wantSubstr: "стратег",
			},
			{
				name:       "500 unexpected internal error",
				err:        errors.New("boom"),
				wantStatus: http.StatusInternalServerError,
				wantSubstr: "журнале",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				analysisSvc := testAnimeAnalysisSvc("h-err", domain.StrategyRemux)
				processingSvc := &stubAnimeProcessingService{
					processFn: func(_ context.Context, _ domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
						return domain.AnimeProcessResult{}, tc.err
					},
					retryFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
						return domain.AnimeProcessResult{}, tc.err
					},
				}
				h := newAnimeProcessingTestHandler(t, analysisSvc, processingSvc)

				var rec *httptest.ResponseRecorder
				if tc.useRetry {
					rec = doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-err"}})
				} else {
					rec = doPostForm(t, h, "/zamazka/analysis/apply", url.Values{
						"type":     {"anime"},
						"hash":     {"h-err"},
						"strategy": {"remux"},
						"dry_run":  {"0"},
					})
				}

				require.Equal(t, tc.wantStatus, rec.Code)
				doc, err := goquery.NewDocumentFromReader(rec.Body)
				require.NoError(t, err)
				alertText := doc.Find(`[role="alert"]`).Text()
				require.NotEmpty(t, alertText)
				require.Contains(t, alertText, tc.wantSubstr)
				require.GreaterOrEqual(t, doc.Find(`a[href="/zamazka/downloads?type=anime"]`).Length(), 1)
				if tc.wantStatus == http.StatusNotFound {
					require.Equal(t, 0, doc.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err"]`).Length())
				} else {
					require.GreaterOrEqual(t, doc.Find(`a[href="/zamazka/analysis?type=anime&hash=h-err"]`).Length(), 1)
				}
			})
		}
	})

	t.Run("remux stage reset renders warning banner instead of completed", func(t *testing.T) {
		processingSvc := &stubAnimeProcessingService{
			retryFn: func(_ context.Context, hash string) (domain.AnimeProcessResult, error) {
				return domain.AnimeProcessResult{
					TorrentHash: hash,
					Title:       "Frieren",
					SeasonCode:  "S01",
					Strategy:    domain.StrategyRemux,
					State:       domain.AnimeProcessStateRemuxStageReset,
				}, nil
			},
		}
		h := newAnimeProcessingTestHandler(t, nil, processingSvc)

		rec := doPostForm(t, h, "/zamazka/anime/retry", url.Values{"hash": {"h-reset"}})
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="remux_stage_reset"]`).Length())
		require.Equal(t, 0, doc.Find(`[data-state="completed"]`).Length())
		require.Contains(t, doc.Find(`[data-state="remux_stage_reset"]`).Text(), "Финализация сброшена")
	})
}
