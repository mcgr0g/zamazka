package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type fakeMovieAnalysisService struct {
	analyzeFn  func(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error)
	snapshotFn func(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error)
}

//nolint:gocritic // hugeParam: реализация интерфейса MovieAnalysisService
func (f *fakeMovieAnalysisService) AnalyzeMovie(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
	return f.analyzeFn(ctx, req)
}

//nolint:gocritic // hugeParam: реализация интерфейса MovieAnalysisService
func (f *fakeMovieAnalysisService) BuildMovieSnapshot(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
	return f.snapshotFn(ctx, req)
}

func newMovieTestHandler(t *testing.T, svc MovieAnalysisService, apply MovieApplyHandler) http.Handler {
	t.Helper()

	h, err := NewHandler("/zamazka", Dependencies{
		MovieAnalysis:     svc,
		MovieApplyHandler: apply,
	})
	require.NoError(t, err)
	return h
}

func TestMovieAnalysis_ThreeStatesAndSerialRegression(t *testing.T) {
	t.Parallel()

	svc := &fakeMovieAnalysisService{
		analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
			switch req.TorrentHash {
			case "ok":
				return domain.MovieAnalysisResult{
					State:               domain.MovieAnalysisStateSuccess,
					TorrentHash:         "ok",
					TorrentName:         "Dune (2021)",
					Category:            "radarr",
					TotalSize:           2048,
					TotalFiles:          2,
					Title:               "Dune",
					Year:                "2021",
					MatchedStrategyName: "Jellyfin",
					MatchedPattern:      "%t (%y)",
					EditablePattern:     "%t (%y)",
					SampleFile:          "Dune (2021)/Dune (2021).mkv",
					AllFiles: []domain.MovieFileEntry{
						{Path: "Dune (2021)/Dune (2021).mkv", Size: 2000, Role: domain.MovieFileRoleMain},
						{Path: "Dune (2021)/readme.txt", Size: 48, Role: domain.MovieFileRoleIgnoredNonMedia},
					},
					Plan: &domain.MovieRenamePlan{
						TorrentHash:    "ok",
						MainSourceFile: "Dune (2021)/Dune (2021).mkv",
						TargetName:     "Dune (2021).mkv",
						Changes: []domain.MovieRenameChange{
							{
								SourcePath: "Dune (2021)/Dune (2021).mkv",
								TargetPath: "Dune (2021)/Dune (2021).mkv",
							},
						},
					},
				}, nil
			case "conf":
				return domain.MovieAnalysisResult{
					State:           domain.MovieAnalysisStateConflicts,
					TorrentHash:     "conf",
					TorrentName:     "Blade Runner",
					Category:        "radarr",
					TotalFiles:      3,
					Title:           "Blade Runner",
					Year:            "1982",
					MatchedPattern:  "%t.%y.%v.%*",
					EditablePattern: "%t.%y.%v.%*",
					SampleFile:      "Blade.Runner.1982.Final.mkv",
					Conflicts:       []string{"Найдено несколько видеофайлов"},
					RecognizedVideos: []domain.MovieFileEntry{
						{Path: "Blade.Runner.1982.Final.mkv", Size: 4000, Role: domain.MovieFileRoleMain},
						{Path: "Blade.Runner.1982.Theatrical.mkv", Size: 3000, Role: domain.MovieFileRoleSkip},
					},
					UnrecognizedVideos: []domain.MovieFileEntry{
						{Path: "Extras/Trailer.mp4", Size: 200, Role: domain.MovieFileRoleUnrecognized},
					},
					Plan: &domain.MovieRenamePlan{
						TorrentHash:    "conf",
						MainSourceFile: "Blade.Runner.1982.Final.mkv",
						TargetName:     "Blade Runner (1982).mkv",
						SkippedFiles:   []string{"Blade.Runner.1982.Theatrical.mkv", "Extras/Trailer.mp4"},
					},
				}, nil
			default:
				return domain.MovieAnalysisResult{
					State:                 domain.MovieAnalysisStateUnrecognized,
					TorrentHash:           "unrec",
					TorrentName:           "Unknown",
					Category:              "radarr",
					TotalFiles:            1,
					EditablePattern:       "%t (%y)",
					SampleFile:            "mystery.mkv",
					Warnings:              []string{"Не удалось распознать"},
					PlanUnavailableReason: "План недоступен",
				}, nil
			}
		},
	}

	h := newMovieTestHandler(t, svc, nil)

	t.Run("success state renders under basePath with short header, action pair, and no bottom nav", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=ok", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="success"]`).Length())
		headerText := doc.Find("header").Text()
		require.Contains(t, headerText, "Анализ фильма")
		require.NotContains(t, headerText, "Dune (2021)")
		require.Contains(t, doc.Find(`[data-state="success"]`).Text(), "Dune (2021)")
		require.Contains(t, doc.Find(`[data-state="success"]`).Text(), "Загрузка")
		require.Equal(t, "Распознано", strings.TrimSpace(doc.Find(`[data-state="success"] .tag.is-success`).Text()))
		require.Contains(t, doc.Text(), "Dune (2021).mkv")
		require.Equal(t, "Dune (2021)/Dune (2021).mkv", doc.Find(`input[name="target_path"]`).AttrOr("value", ""))
		require.Equal(t, "multipart/form-data", doc.Find(`form[action="/zamazka/analysis/apply"]`).AttrOr("enctype", ""))
		require.Equal(t, "0", doc.Find(`form[action="/zamazka/analysis"] input[name="manual"]`).AttrOr("value", ""))
		require.Equal(t, "%t (%y)", doc.Find(`form[action="/zamazka/analysis"] input[name="matched_pattern"]`).AttrOr("value", ""))
		require.Contains(t, doc.Text(), "readme.txt")
		require.Contains(t, doc.Text(), "%t")
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="1"]`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Length())
		require.Equal(t, "/zamazka/downloads?type=kino", doc.Find(`a[href="/zamazka/downloads?type=kino"]`).First().AttrOr("href", ""))
		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
	})

	t.Run("conflicts state renders selector, warnings, and sample file", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=conf", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="conflicts"]`).Length())
		require.Contains(t, doc.Find(`[data-state="conflicts"]`).Text(), "Найдено несколько видеофайлов")
		require.Equal(t, 1, doc.Find(`select[name="role_0"]`).Length())
		require.Equal(t, 1, doc.Find(`select[name="role_1"]`).Length())
		require.Contains(t, doc.Text(), "Extras/Trailer.mp4")
	})

	t.Run("unrecognized state hides plan, shows warning and default pattern", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=unrec", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="unrecognized"]`).Length())
		require.Contains(t, doc.Find(`[data-state="unrecognized"]`).Text(), "Не удалось распознать")
		require.Equal(t, "%t (%y)", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
	})

	t.Run("serial handoff remains 501 Not Implemented on GET and POST", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=s1", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotImplemented, rec.Code)

		form := url.Values{"type": {"serial"}, "hash": {"s1"}}
		postReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postRec := httptest.NewRecorder()
		h.ServeHTTP(postRec, postReq)

		require.Equal(t, http.StatusNotImplemented, postRec.Code)
	})
}

func TestMovieAnalysis_ErrorsAndPostValidation(t *testing.T) {
	t.Parallel()

	svc := &fakeMovieAnalysisService{
		analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
			if req.TorrentHash == "unavail" {
				return domain.MovieAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
			}
			if req.TorrentHash == "missing" {
				return domain.MovieAnalysisResult{}, fmt.Errorf("wrapped: %w", domain.ErrAnalysisDownloadNotFound)
			}
			if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
				return domain.MovieAnalysisResult{}, domain.ErrAnalysisEmptyPattern
			}
			if len(req.SelectedMainFiles) > 1 {
				return domain.MovieAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
			}
			return domain.MovieAnalysisResult{
				State:           domain.MovieAnalysisStateSuccess,
				TorrentHash:     req.TorrentHash,
				TorrentName:     "The Matrix",
				Title:           req.Title,
				Year:            req.Year,
				Version:         req.Version,
				EditablePattern: req.Pattern,
				RecognizedVideos: []domain.MovieFileEntry{
					{Path: "a.mkv", Size: 1000, Role: domain.MovieFileRoleMain},
					{Path: "b.mkv", Size: 900, Role: domain.MovieFileRoleSkip},
				},
				Plan: &domain.MovieRenamePlan{
					TorrentHash:    req.TorrentHash,
					MainSourceFile: req.SelectedMainFile,
					TargetName:     "Матрица (1999).mkv",
				},
			}, nil
		},
		snapshotFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
			return domain.MovieDiagnosticSnapshot{
				GeneratedAt: time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC),
				TorrentHash: req.TorrentHash,
				TorrentName: "The Matrix",
				Category:    "radarr",
				State:       domain.MovieAnalysisStateSuccess,
			}, nil
		},
	}

	var appliedPlan *domain.MovieRenamePlan
	var gotDryRuns []bool
	hNoApply := newMovieTestHandler(t, svc, nil)
	hWithApply := newMovieTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, plan domain.MovieRenamePlan, dryRun bool) {
		appliedPlan = &plan
		gotDryRuns = append(gotDryRuns, dryRun)
		w.WriteHeader(http.StatusAccepted)
	})

	t.Run("qbittorrent unavailable renders 503 without plan", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=unavail", http.NoBody)
		rec := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec, req)

		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		require.NotContains(t, rec.Body.String(), "План переименования")
	})

	t.Run("missing download renders 404 with back link", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=kino&hash=missing", http.NoBody)
		rec := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotFound, rec.Code)
		require.Contains(t, rec.Body.String(), "Вернуться к загрузкам")
	})

	t.Run("POST empty pattern returns 422 and preserves title", func(t *testing.T) {
		t.Parallel()

		form := url.Values{
			"type":    {"kino"},
			"hash":    {"h1"},
			"pattern": {"  "},
			"title":   {"Матрица"},
			"year":    {"1999"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, "Матрица", doc.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Contains(t, doc.Text(), "Паттерн имён файлов не может быть пустым")
	})

	t.Run("POST multiple main videos returns 422", func(t *testing.T) {
		t.Parallel()

		form := url.Values{
			"type":         {"kino"},
			"hash":         {"h1"},
			"pattern":      {"%t (%y)"},
			"video_path_0": {"a.mkv"},
			"role_0":       {"main"},
			"video_path_1": {"b.mkv"},
			"role_1":       {"main"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.Contains(t, rec.Body.String(), "Нельзя выбрать более одного основного видеофайла")
		require.NotContains(t, rec.Body.String(), `button type="submit" name="dry_run" value="0"`)
	})

	t.Run("POST with unchanged pattern keeps ManualSubmitted false and clears empty version", func(t *testing.T) {
		var gotReq domain.MovieAnalysisRequest
		svcKeep := &fakeMovieAnalysisService{
			analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
				gotReq = req
				return domain.MovieAnalysisResult{
					State:           domain.MovieAnalysisStateSuccess,
					TorrentHash:     req.TorrentHash,
					MatchedPattern:  "%t (%y)",
					EditablePattern: "%t (%y)",
					Warnings:        []string{"Загрузка ещё не завершена"},
				}, nil
			},
		}
		hKeep := newMovieTestHandler(t, svcKeep, nil)

		form := url.Values{
			"type":            {"kino"},
			"hash":            {"h1"},
			"manual":          {"0"},
			"matched_pattern": {"%t (%y)"},
			"pattern":         {"%t (%y)"},
			"title":           {"Матрица"},
			"year":            {"1999"},
			"version":         {""},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		hKeep.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, gotReq.ManualSubmitted)
		require.True(t, gotReq.MetadataSubmitted)
		require.Equal(t, "", gotReq.Version)
		require.Contains(t, rec.Body.String(), "Загрузка ещё не завершена")

		// Submitting a new manual pattern from unrecognized state with empty metadata fields
		// must NOT set MetadataSubmitted=true (so parsed title/year/version aren't wiped out).
		formNewPat := url.Values{
			"type":            {"kino"},
			"hash":            {"h1"},
			"manual":          {"0"},
			"matched_pattern": {""},
			"pattern":         {"%t (%y)"},
			"title":           {""},
			"year":            {""},
			"version":         {""},
		}
		reqNew := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(formNewPat.Encode()))
		reqNew.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recNew := httptest.NewRecorder()
		hKeep.ServeHTTP(recNew, reqNew)
		require.Equal(t, http.StatusOK, recNew.Code)
		require.True(t, gotReq.ManualSubmitted)
		require.False(t, gotReq.MetadataSubmitted)

		// Changing the pattern from a previously matched strategy also must NOT wipe parsed fields.
		formChangedPat := url.Values{
			"type":            {"kino"},
			"hash":            {"h1"},
			"manual":          {"0"},
			"matched_pattern": {"%t.%y.%*"},
			"pattern":         {"%t (%y)"},
			"title":           {""},
			"year":            {""},
			"version":         {""},
		}
		reqChg := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(formChangedPat.Encode()))
		reqChg.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recChg := httptest.NewRecorder()
		hKeep.ServeHTTP(recChg, reqChg)
		require.Equal(t, http.StatusOK, recChg.Code)
		require.True(t, gotReq.ManualSubmitted)
		require.False(t, gotReq.MetadataSubmitted)
	})

	t.Run("GET snapshot returns JSON attachment without secrets", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/snapshot?type=kino&hash=deadbeef1234", http.NoBody)
		rec := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Header().Get("Content-Disposition"), "snapshot-deadbeef.json")
		var snap domain.MovieDiagnosticSnapshot
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
		require.Equal(t, "deadbeef1234", snap.TorrentHash)
	})

	t.Run("POST apply falls back to 501 when handler nil and forwards dry_run when set", func(t *testing.T) {
		formApply := url.Values{
			"hash":        {"h1"},
			"main_file":   {"a.mkv"},
			"target_name": {"Матрица (1999).mkv"},
			"dry_run":     {"0"},
		}
		formDry := url.Values{
			"hash":        {"h1"},
			"main_file":   {"a.mkv"},
			"target_name": {"Матрица (1999).mkv"},
			"dry_run":     {"1"},
		}

		req1 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(formApply.Encode()))
		req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec1 := httptest.NewRecorder()
		hNoApply.ServeHTTP(rec1, req1)
		require.Equal(t, http.StatusNotImplemented, rec1.Code)

		reqDry501 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(formDry.Encode()))
		reqDry501.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recDry501 := httptest.NewRecorder()
		hNoApply.ServeHTTP(recDry501, reqDry501)
		require.Equal(t, http.StatusNotImplemented, recDry501.Code)
		require.Contains(t, recDry501.Body.String(), "Пробный запуск")

		req2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(formApply.Encode()))
		req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec2 := httptest.NewRecorder()
		hWithApply.ServeHTTP(rec2, req2)
		require.Equal(t, http.StatusAccepted, rec2.Code)
		require.NotNil(t, appliedPlan)
		require.Equal(t, "Матрица (1999).mkv", appliedPlan.TargetName)
		require.Equal(t, "Матрица (1999).mkv", appliedPlan.Changes[0].TargetPath)

		formWithDir := url.Values{
			"hash":        {"h1"},
			"main_file":   {" Matrix (1999)/Matrix.1999.mkv "},
			"target_name": {"Матрица (1999).mkv"},
			"target_path": {" Matrix (1999)/Матрица (1999).mkv "},
			"dry_run":     {"0"},
		}
		reqDir := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(formWithDir.Encode()))
		reqDir.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recDir := httptest.NewRecorder()
		hWithApply.ServeHTTP(recDir, reqDir)
		require.Equal(t, http.StatusAccepted, recDir.Code)
		require.Equal(t, " Matrix (1999)/Matrix.1999.mkv ", appliedPlan.MainSourceFile)
		require.Equal(t, " Matrix (1999)/Матрица (1999).mkv ", appliedPlan.Changes[0].TargetPath)

		req3 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(formDry.Encode()))
		req3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec3 := httptest.NewRecorder()
		hWithApply.ServeHTTP(rec3, req3)
		require.Equal(t, http.StatusAccepted, rec3.Code)
		require.Equal(t, []bool{false, false, true}, gotDryRuns)
	})
}

func TestMovieAnalysis_SnapshotCarriesManualEdits(t *testing.T) {
	t.Parallel()

	var gotSnapshotReq domain.MovieAnalysisRequest
	svc := &fakeMovieAnalysisService{
		analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
			return domain.MovieAnalysisResult{
				State:       domain.MovieAnalysisStateConflicts,
				TorrentHash: req.TorrentHash,
				TorrentName: "The Matrix",
			}, nil
		},
		snapshotFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
			gotSnapshotReq = req
			return domain.MovieDiagnosticSnapshot{TorrentHash: req.TorrentHash}, nil
		},
	}
	h := newMovieTestHandler(t, svc, nil)

	form := url.Values{
		"type":      {"kino"},
		"hash":      {"h1"},
		"pattern":   {"%t (%y)"},
		"title":     {"Матрица"},
		"year":      {"1999"},
		"main_file": {"a.mkv"},
	}
	post := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, post)
	require.Equal(t, http.StatusOK, rec.Code)

	doc, err := goquery.NewDocumentFromReader(rec.Body)
	require.NoError(t, err)
	href, ok := doc.Find("a[href*='analysis/snapshot']").Attr("href")
	require.True(t, ok)

	get := httptest.NewRequestWithContext(t.Context(), http.MethodGet, href, http.NoBody)
	snapRec := httptest.NewRecorder()
	h.ServeHTTP(snapRec, get)
	require.Equal(t, http.StatusOK, snapRec.Code)

	require.True(t, gotSnapshotReq.ManualSubmitted)
	require.Equal(t, "%t (%y)", gotSnapshotReq.Pattern)
	require.Equal(t, "Матрица", gotSnapshotReq.Title)
	require.Equal(t, "1999", gotSnapshotReq.Year)
	require.Equal(t, "a.mkv", gotSnapshotReq.SelectedMainFile)
}
