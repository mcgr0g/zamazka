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

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type fakeSeriesAnalysisService struct {
	analyzeFn  func(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error)
	snapshotFn func(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error)
}

//nolint:gocritic // hugeParam: реализация интерфейса SeriesAnalysisService
func (f *fakeSeriesAnalysisService) AnalyzeSeries(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
	return f.analyzeFn(ctx, req)
}

//nolint:gocritic // hugeParam: реализация интерфейса SeriesAnalysisService
func (f *fakeSeriesAnalysisService) BuildSeriesSnapshot(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error) {
	return f.snapshotFn(ctx, req)
}

func newSeriesTestHandler(t *testing.T, svc SeriesAnalysisService, apply SeriesApplyHandler) http.Handler {
	t.Helper()

	h, err := NewHandler("/zamazka", Dependencies{
		SeriesAnalysis:     svc,
		SeriesApplyHandler: apply,
	})
	require.NoError(t, err)
	return h
}

func TestSeriesAnalysis_ThreeStatesAndAnimeStub(t *testing.T) {
	t.Parallel()

	svc := &fakeSeriesAnalysisService{
		analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
			switch req.TorrentHash {
			case "ok":
				return domain.SeriesAnalysisResult{
					State:               domain.SeriesAnalysisStateSuccess,
					TorrentHash:         "ok",
					TorrentName:         "Breaking Bad S01",
					Category:            "sonarr",
					TotalSize:           4096,
					TotalFiles:          3,
					IsIncomplete:        true,
					Title:               "Breaking Bad",
					Season:              "1",
					SeasonCode:          "S01",
					MatchedStrategyName: "Standard",
					MatchedPattern:      "%t S%sE%e.%*",
					EditablePattern:     "%t S%sE%e.%*",
					SampleFile:          "Breaking Bad S01/Breaking.Bad.S01E01.mkv",
					Warnings:            []string{"Загрузка ещё не завершена (прогресс 65%)"},
					AllFiles: []domain.SeriesFileEntry{
						{Path: "Breaking Bad S01/Breaking.Bad.S01E01.mkv", Size: 2000, Role: domain.SeriesFileRoleMain},
						{Path: "Breaking Bad S01/Breaking.Bad.S01E02.mkv", Size: 2048, Role: domain.SeriesFileRoleMain},
						{Path: "Breaking Bad S01/readme.txt", Size: 48, Role: domain.SeriesFileRoleIgnoredNonMedia},
					},
					Plan: &domain.SeriesRenamePlan{
						TorrentHash:     "ok",
						Title:           "Breaking Bad",
						SeasonCode:      "S01",
						MatchedPattern:  "%t S%sE%e.%*",
						FirstTargetName: "Breaking Bad - S01E01.mkv",
						LastTargetName:  "Breaking Bad - S01E02.mkv",
						RangeSummary:    "… 2 серии подряд без пропусков …",
						Changes: []domain.SeriesRenameChange{
							{
								EpisodeNumber: 1,
								SourcePath:    "Breaking Bad S01/Breaking.Bad.S01E01.mkv",
								TargetPath:    "Breaking Bad S01/Breaking Bad - S01E01.mkv",
								TargetName:    "Breaking Bad - S01E01.mkv",
							},
							{
								EpisodeNumber: 2,
								SourcePath:    "Breaking Bad S01/Breaking.Bad.S01E02.mkv",
								TargetPath:    "Breaking Bad S01/Breaking Bad - S01E02.mkv",
								TargetName:    "Breaking Bad - S01E02.mkv",
							},
						},
					},
				}, nil
			case "conf":
				return domain.SeriesAnalysisResult{
					State:           domain.SeriesAnalysisStateConflicts,
					TorrentHash:     "conf",
					TorrentName:     "Andor S01",
					Category:        "sonarr",
					TotalSize:       8192,
					TotalFiles:      4,
					Title:           "Andor",
					Season:          "1",
					SeasonCode:      "S01",
					MatchedPattern:  "%t S%sE%e.%*",
					EditablePattern: "%t S%sE%e.%*",
					SampleFile:      "Andor.S01E01.mkv",
					Conflicts:       []string{"Несколько видеофайлов для эпизода E01", "Пропущен эпизод E02"},
					MissingEpisodes: []int{2},
					EpisodeGroups: []domain.SeriesEpisodeGroup{
						{
							EpisodeNumber: 1,
							EpisodeCode:   "E01",
							SelectedFile:  "Andor.S01E01.1080p.mkv",
							TargetName:    "Andor - S01E01.mkv",
							HasConflict:   true,
							Videos: []domain.SeriesFileEntry{
								{Path: "Andor.S01E01.1080p.mkv", Size: 4000, Role: domain.SeriesFileRoleMain},
								{Path: "Andor.S01E01.720p.mkv", Size: 2000, Role: domain.SeriesFileRoleSkip},
							},
						},
						{
							EpisodeNumber: 3,
							EpisodeCode:   "E03",
							SelectedFile:  "Andor.S01E03.1080p.mkv",
							TargetName:    "Andor - S01E03.mkv",
							HasConflict:   false,
							Videos: []domain.SeriesFileEntry{
								{Path: "Andor.S01E03.1080p.mkv", Size: 2100, Role: domain.SeriesFileRoleMain},
							},
						},
					},
					UnrecognizedVideos: []domain.SeriesFileEntry{
						{Path: "Extras/BehindTheScenes.mp4", Size: 92, Role: domain.SeriesFileRoleUnrecognized},
					},
					AllFiles: []domain.SeriesFileEntry{
						{Path: "Andor.S01E01.1080p.mkv", Size: 4000, Role: domain.SeriesFileRoleMain},
						{Path: "Andor.S01E01.720p.mkv", Size: 2000, Role: domain.SeriesFileRoleSkip},
						{Path: "Andor.S01E03.1080p.mkv", Size: 2100, Role: domain.SeriesFileRoleMain},
						{Path: "Extras/BehindTheScenes.mp4", Size: 92, Role: domain.SeriesFileRoleUnrecognized},
					},
					Plan: &domain.SeriesRenamePlan{
						TorrentHash:     "conf",
						Title:           "Andor",
						SeasonCode:      "S01",
						MatchedPattern:  "%t S%sE%e.%*",
						FirstTargetName: "Andor - S01E01.mkv",
						LastTargetName:  "Andor - S01E03.mkv",
						RangeSummary:    "… распознано 2 серии (пропущен E02) …",
						PartialAssembly: true,
						MissingEpisodes: []int{2},
						Changes: []domain.SeriesRenameChange{
							{EpisodeNumber: 1, SourcePath: "Andor.S01E01.1080p.mkv", TargetPath: "Andor - S01E01.mkv", TargetName: "Andor - S01E01.mkv"},
							{EpisodeNumber: 3, SourcePath: "Andor.S01E03.1080p.mkv", TargetPath: "Andor - S01E03.mkv", TargetName: "Andor - S01E03.mkv"},
						},
						SkippedFiles: []string{"Andor.S01E01.720p.mkv", "Extras/BehindTheScenes.mp4"},
					},
				}, nil
			default:
				return domain.SeriesAnalysisResult{
					State:                 domain.SeriesAnalysisStateUnrecognized,
					TorrentHash:           "unrec",
					TorrentName:           "Mystery Show",
					Category:              "sonarr",
					TotalFiles:            1,
					EditablePattern:       "%t S%sE%e.%*",
					SampleFile:            "mystery.ep1.mkv",
					Warnings:              []string{"Ни один настроенный паттерн имён файлов не подошёл"},
					PlanUnavailableReason: "План обогащения недоступен до успешного распознавания эпизодов.",
					AllFiles: []domain.SeriesFileEntry{
						{Path: "mystery.ep1.mkv", Size: 1024, Role: domain.SeriesFileRoleUnrecognized},
					},
				}, nil
			}
		},
	}

	h := newSeriesTestHandler(t, svc, nil)

	t.Run("success state renders under basePath per screen-map", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=ok", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="success"]`).Length())
		headerText := doc.Find("header.nested-header").Text()
		require.Contains(t, headerText, "Анализ сериала")
		require.NotContains(t, headerText, "Breaking Bad S01")
		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
		require.Equal(t, "/zamazka/downloads?type=serial", doc.Find(`header a[href="/zamazka/downloads?type=serial"]`).AttrOr("href", ""))

		statusText := doc.Find(`[data-state="success"]`).Text()
		require.Contains(t, statusText, "Распознано")
		require.Equal(t, "Распознано", strings.TrimSpace(doc.Find(`[data-state="success"] .tag.is-success`).Text()))
		require.Contains(t, statusText, "Breaking Bad S01")
		require.Contains(t, statusText, "не завершена")

		pageText := doc.Text()
		require.Contains(t, pageText, "План обогащения")
		require.Contains(t, pageText, "Breaking Bad")
		require.Contains(t, pageText, "S01")
		require.Contains(t, pageText, "sonarr")
		require.Contains(t, pageText, "Breaking Bad - S01E01.mkv")
		require.Contains(t, pageText, "Breaking Bad - S01E02.mkv")
		require.NotContains(t, pageText, "1-й:")
		require.NotContains(t, pageText, "Последний:")
		require.Contains(t, pageText, "readme.txt")
		require.Contains(t, pageText, "%t")
		require.Contains(t, pageText, "%s")
		require.Contains(t, pageText, "%e")
		require.Contains(t, pageText, "%v")
		require.Contains(t, pageText, "%*")

		require.Equal(t, 1, doc.Find(`details`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="1"]`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Length())
	})

	t.Run("conflicts state renders episode selectors, missing episodes, unrecognized videos, and partial apply", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=conf", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="conflicts"]`).Length())
		require.Contains(t, doc.Find(`[data-state="conflicts"]`).Text(), "Нестыковки")
		require.Equal(t, "1", doc.Find(`input[name="ep_num_0"]`).AttrOr("value", ""))
		require.Equal(t, "Andor.S01E01.1080p.mkv", doc.Find(`input[name="ep_0_path_0"]`).AttrOr("value", ""))
		require.Equal(t, 1, doc.Find(`select[name="ep_0_role_0"]`).Length())
		require.Equal(t, 1, doc.Find(`select[name="ep_0_role_1"]`).Length())
		require.Contains(t, doc.Text(), "E02")
		require.Contains(t, doc.Text(), "Extras/BehindTheScenes.mp4")
		require.Contains(t, doc.Text(), "Andor.S01E01.mkv")
		require.Contains(t, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Text(), "Применить частичную сборку")
	})

	t.Run("unrecognized state hides apply form, shows warning, sample file, and default pattern", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=unrec", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="unrecognized"]`).Length())
		require.Contains(t, doc.Find(`[data-state="unrecognized"]`).Text(), "Не распознано")
		require.Contains(t, doc.Find(`[data-state="unrecognized"]`).Text(), "Ни один настроенный паттерн имён файлов не подошёл")
		require.Equal(t, "%t S%sE%e.%*", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Contains(t, doc.Text(), "mystery.ep1.mkv")
		require.Contains(t, doc.Text(), "План обогащения недоступен")
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
	})

	t.Run("anime handoff keeps 501 Not Implemented", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=a1", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotImplemented, rec.Code)
	})
}

func TestSeriesAnalysis_Errors(t *testing.T) {
	t.Parallel()

	svc := &fakeSeriesAnalysisService{
		analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
			if req.TorrentHash == "unavail" {
				return domain.SeriesAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
			}
			return domain.SeriesAnalysisResult{}, fmt.Errorf("wrapped: %w", domain.ErrAnalysisDownloadNotFound)
		},
	}

	h := newSeriesTestHandler(t, svc, nil)

	t.Run("503 on qBittorrent unavailable without plan block", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=unavail", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "qBittorrent")
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/analysis?type=serial&hash=unavail"]`).Length())
		require.Equal(t, 1, doc.Find(`header a[href="/zamazka/downloads?type=serial"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/downloads?type=serial"]`).Length())
		require.NotContains(t, doc.Text(), "План обогащения")
	})

	t.Run("404 on missing download with back link to serial downloads", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=missing", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotFound, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "не найдена")
		require.Equal(t, 1, doc.Find(`header a[href="/zamazka/downloads?type=serial"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/downloads?type=serial"]`).Length())
		require.NotContains(t, doc.Text(), "План обогащения")
	})
}

func TestSeriesAnalysis_PostRecalculateAndValidation422(t *testing.T) {
	t.Parallel()

	baseResult := func() domain.SeriesAnalysisResult {
		return domain.SeriesAnalysisResult{
			State:           domain.SeriesAnalysisStateConflicts,
			TorrentHash:     "conf12345678",
			TorrentName:     "Andor S01",
			Category:        "sonarr",
			TotalSize:       8192,
			TotalFiles:      3,
			Title:           "Andor",
			Season:          "1",
			SeasonCode:      "S01",
			MatchedPattern:  "%t S%sE%e.%*",
			EditablePattern: "%t S%sE%e.%*",
			SampleFile:      "Andor.S01E01.1080p.mkv",
			EpisodeGroups: []domain.SeriesEpisodeGroup{
				{
					EpisodeNumber: 1,
					EpisodeCode:   "E01",
					SelectedFile:  "Andor.S01E01.1080p.mkv",
					TargetName:    "Andor - S01E01.mkv",
					HasConflict:   true,
					Videos: []domain.SeriesFileEntry{
						{Path: "Andor.S01E01.1080p.mkv", Size: 4000, Role: domain.SeriesFileRoleMain},
						{Path: "Andor.S01E01.720p.mkv", Size: 2000, Role: domain.SeriesFileRoleSkip},
					},
				},
			},
		}
	}

	var lastReq domain.SeriesAnalysisRequest
	svc := &fakeSeriesAnalysisService{
		analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
			lastReq = req
			if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
				return domain.SeriesAnalysisResult{}, domain.ErrAnalysisEmptyPattern
			}
			for _, sel := range req.EpisodeSelections {
				if len(sel.SelectedFiles) > 1 {
					return domain.SeriesAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
				}
			}
			res := baseResult()
			if req.ManualSubmitted {
				res.State = domain.SeriesAnalysisStateSuccess
				res.Title = req.Title
				res.Season = req.Season
				res.SeasonCode = "S0" + req.Season
				res.MatchedPattern = req.Pattern
				res.EditablePattern = req.Pattern
				selected := "Andor.S01E01.720p.mkv"
				if len(req.EpisodeSelections) > 0 && req.EpisodeSelections[0].SelectedFile != "" {
					selected = req.EpisodeSelections[0].SelectedFile
				}
				res.EpisodeGroups[0].SelectedFile = selected
				res.Plan = &domain.SeriesRenamePlan{
					TorrentHash:     req.TorrentHash,
					Title:           req.Title,
					SeasonCode:      res.SeasonCode,
					MatchedPattern:  req.Pattern,
					FirstTargetName: req.Title + " - S0" + req.Season + "E01.mkv",
					LastTargetName:  req.Title + " - S0" + req.Season + "E01.mkv",
					RangeSummary:    "1 серия",
					Changes: []domain.SeriesRenameChange{
						{
							EpisodeNumber: 1,
							SourcePath:    selected,
							TargetPath:    req.Title + " - S0" + req.Season + "E01.mkv",
							TargetName:    req.Title + " - S0" + req.Season + "E01.mkv",
						},
					},
				}
			}
			return res, nil
		},
	}

	h := newSeriesTestHandler(t, svc, nil)

	t.Run("recalculates with manual fields and episode selection and preserves them in snapshot URL", func(t *testing.T) {
		form := url.Values{
			"type":        {"serial"},
			"hash":        {"conf12345678"},
			"pattern":     {"%t.%s.%e.%*"},
			"title":       {"Andor Custom"},
			"season":      {"2"},
			"ep_num_0":    {"1"},
			"ep_0_path_0": {"Andor.S01E01.1080p.mkv"},
			"ep_0_role_0": {"skip"},
			"ep_0_path_1": {"Andor.S01E01.720p.mkv"},
			"ep_0_role_1": {"main"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.True(t, lastReq.ManualSubmitted)
		require.Equal(t, "%t.%s.%e.%*", lastReq.Pattern)
		require.Equal(t, "Andor Custom", lastReq.Title)
		require.Equal(t, "2", lastReq.Season)
		require.Equal(t, []domain.SeriesEpisodeSelection{
			{EpisodeNumber: 1, SelectedFile: "Andor.S01E01.720p.mkv"},
		}, lastReq.EpisodeSelections)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Text(), "Andor Custom - S02E01.mkv")

		snapHref := doc.Find(`a[href*="/zamazka/analysis/snapshot"]`).AttrOr("href", "")
		require.NotEmpty(t, snapHref)
		parsedURL, err := url.Parse(snapHref)
		require.NoError(t, err)
		q := parsedURL.Query()
		require.Equal(t, "serial", q.Get("type"))
		require.Equal(t, "1", q.Get("manual"))
		require.Equal(t, "%t.%s.%e.%*", q.Get("pattern"))
		require.Equal(t, "Andor Custom", q.Get("title"))
		require.Equal(t, "2", q.Get("season"))
		require.Equal(t, []string{"1:Andor.S01E01.720p.mkv"}, q["ep_sel"])
	})

	t.Run("422 on empty pattern preserves entered fields and episode selection", func(t *testing.T) {
		form := url.Values{
			"type":        {"serial"},
			"hash":        {"conf12345678"},
			"pattern":     {"   "},
			"title":       {"Custom Title"},
			"season":      {"3"},
			"ep_num_0":    {"1"},
			"ep_0_path_0": {"Andor.S01E01.1080p.mkv"},
			"ep_0_role_0": {"skip"},
			"ep_0_path_1": {"Andor.S01E01.720p.mkv"},
			"ep_0_role_1": {"main"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "паттерн")
		require.Equal(t, "", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, "Custom Title", doc.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "3", doc.Find(`input[name="season"]`).AttrOr("value", ""))
		require.Equal(t, "skip", doc.Find(`select[name="ep_0_role_0"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_1"] option[selected]`).AttrOr("value", ""))
	})

	t.Run("422 on multiple main videos for one episode preserves all main selections", func(t *testing.T) {
		form := url.Values{
			"type":        {"serial"},
			"hash":        {"conf12345678"},
			"pattern":     {"%t S%sE%e.%*"},
			"title":       {"Keep Title"},
			"season":      {"4"},
			"ep_num_0":    {"1"},
			"ep_0_path_0": {"Andor.S01E01.1080p.mkv"},
			"ep_0_role_0": {"main"},
			"ep_0_path_1": {"Andor.S01E01.720p.mkv"},
			"ep_0_role_1": {"main"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "более одного")
		require.Equal(t, "Keep Title", doc.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "4", doc.Find(`input[name="season"]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_0"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_1"] option[selected]`).AttrOr("value", ""))
	})

	t.Run("0 main videos in group sends __none__ selection", func(t *testing.T) {
		form := url.Values{
			"type":        {"serial"},
			"hash":        {"conf12345678"},
			"pattern":     {"%t S%sE%e.%*"},
			"title":       {"Andor"},
			"season":      {"1"},
			"ep_num_0":    {"1"},
			"ep_0_path_0": {"Andor.S01E01.1080p.mkv"},
			"ep_0_role_0": {"skip"},
			"ep_0_path_1": {"Andor.S01E01.720p.mkv"},
			"ep_0_role_1": {"skip"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, []domain.SeriesEpisodeSelection{
			{EpisodeNumber: 1, SelectedFile: "__none__"},
		}, lastReq.EpisodeSelections)
	})
}

func TestSeriesAnalysis_SnapshotAndApply(t *testing.T) {
	t.Parallel()

	var capturedSnapReq domain.SeriesAnalysisRequest
	svc := &fakeSeriesAnalysisService{
		snapshotFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error) {
			capturedSnapReq = req
			return domain.SeriesDiagnosticSnapshot{
				TorrentHash: req.TorrentHash,
				TorrentName: "Andor S01",
				Category:    "sonarr",
				State:       domain.SeriesAnalysisStateConflicts,
				Files: []domain.SeriesSnapshotFile{
					{Path: "Season 1: Ep/show:01.mkv", Size: 100, Role: domain.SeriesFileRoleMain},
				},
			}, nil
		},
	}

	t.Run("snapshot downloads JSON without secrets and restores manual params with colons in path", func(t *testing.T) {
		h := newSeriesTestHandler(t, svc, nil)

		q := url.Values{
			"type":    {"serial"},
			"hash":    {"1234567890abcdef"},
			"manual":  {"1"},
			"pattern": {"%t S%sE%e.%*"},
			"title":   {"Andor"},
			"season":  {"1"},
			"ep_sel":  {"1:Season 1: Ep/show:01.mkv", "2:__none__"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/snapshot?"+q.Encode(), http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="snapshot-12345678.json"`, rec.Header().Get("Content-Disposition"))
		require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))

		require.True(t, capturedSnapReq.ManualSubmitted)
		require.Equal(t, "%t S%sE%e.%*", capturedSnapReq.Pattern)
		require.Equal(t, "Andor", capturedSnapReq.Title)
		require.Equal(t, "1", capturedSnapReq.Season)
		require.Equal(t, []domain.SeriesEpisodeSelection{
			{EpisodeNumber: 1, SelectedFile: "Season 1: Ep/show:01.mkv"},
			{EpisodeNumber: 2, SelectedFile: "__none__"},
		}, capturedSnapReq.EpisodeSelections)

		var snap domain.SeriesDiagnosticSnapshot
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
		require.Equal(t, "1234567890abcdef", snap.TorrentHash)
		bodyText := rec.Body.String()
		require.NotContains(t, bodyText, "password")
		require.NotContains(t, bodyText, "username")
	})

	t.Run("snapshot returns 400 on invalid type or missing hash", func(t *testing.T) {
		h := newSeriesTestHandler(t, svc, nil)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/snapshot?type=unknown&hash=123", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		reqNoHash := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/snapshot?type=serial", http.NoBody)
		recNoHash := httptest.NewRecorder()
		h.ServeHTTP(recNoHash, reqNoHash)
		require.Equal(t, http.StatusBadRequest, recNoHash.Code)
	})

	t.Run("apply returns 501 fallback when SeriesApplyHandler is nil", func(t *testing.T) {
		h := newSeriesTestHandler(t, svc, nil)

		for _, dryRun := range []string{"1", "0"} {
			form := url.Values{
				"type":              {"serial"},
				"hash":              {"h123"},
				"title":             {"Andor"},
				"season_code":       {"S01"},
				"range_summary":     {"Andor - S01E01.mkv … Andor - S01E03.mkv"},
				"change_ep_0":       {"1"},
				"change_src_0":      {"Andor.S01E01.mkv"},
				"change_dst_path_0": {"Andor - S01E01.mkv"},
				"change_dst_name_0": {"Andor - S01E01.mkv"},
				"dry_run":           {dryRun},
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.Equal(t, http.StatusNotImplemented, rec.Code)
			doc, err := goquery.NewDocumentFromReader(rec.Body)
			require.NoError(t, err)
			require.Contains(t, doc.Text(), "Диапазон имён Jellyfin")
			require.Contains(t, doc.Text(), "Andor - S01E01.mkv … Andor - S01E03.mkv")
			require.Equal(t, "/zamazka/analysis?type=serial&hash=h123", doc.Find(`a[href="/zamazka/analysis?type=serial&hash=h123"]`).AttrOr("href", ""))
		}
	})

	t.Run("apply calls SeriesApplyHandler with parsed plan and dryRun flag", func(t *testing.T) {
		var gotPlan domain.SeriesRenamePlan
		var gotDryRun bool
		h := newSeriesTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, plan domain.SeriesRenamePlan, dryRun bool) {
			gotPlan = plan
			gotDryRun = dryRun
			w.WriteHeader(http.StatusAccepted)
		})

		form := url.Values{
			"type":              {"serial"},
			"hash":              {"h123"},
			"title":             {"Andor"},
			"season_code":       {"S01"},
			"matched_pattern":   {"%t S%sE%e.%*"},
			"first_target_name": {"Andor - S01E01.mkv"},
			"last_target_name":  {"Andor - S01E03.mkv"},
			"range_summary":     {"распознано 2 серии"},
			"partial_assembly":  {"1"},
			"missing_ep":        {"2"},
			"change_ep_0":       {"1"},
			"change_src_0":      {"S01/Andor.S01E01.mkv"},
			"change_dst_path_0": {"S01/Andor - S01E01.mkv"},
			"change_dst_name_0": {"Andor - S01E01.mkv"},
			"change_ep_1":       {"3"},
			"change_src_1":      {"S01/Andor.S01E03.mkv"},
			"change_dst_path_1": {"S01/Andor - S01E03.mkv"},
			"change_dst_name_1": {"Andor - S01E03.mkv"},
			"skipped":           {"Extras/Trailer.mp4"},
			"dry_run":           {"1"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusAccepted, rec.Code)
		require.True(t, gotDryRun)
		require.Equal(t, domain.SeriesRenamePlan{
			TorrentHash:     "h123",
			Title:           "Andor",
			SeasonCode:      "S01",
			MatchedPattern:  "%t S%sE%e.%*",
			FirstTargetName: "Andor - S01E01.mkv",
			LastTargetName:  "Andor - S01E03.mkv",
			RangeSummary:    "распознано 2 серии",
			PartialAssembly: true,
			MissingEpisodes: []int{2},
			Changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "S01/Andor.S01E01.mkv", TargetPath: "S01/Andor - S01E01.mkv", TargetName: "Andor - S01E01.mkv"},
				{EpisodeNumber: 3, SourcePath: "S01/Andor.S01E03.mkv", TargetPath: "S01/Andor - S01E03.mkv", TargetName: "Andor - S01E03.mkv"},
			},
			SkippedFiles: []string{"Extras/Trailer.mp4"},
		}, gotPlan)
	})

	t.Run("apply returns 400 when hash or changes are missing", func(t *testing.T) {
		h := newSeriesTestHandler(t, svc, nil)

		form := url.Values{
			"type": {"serial"},
			"hash": {"h123"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestSeriesAnalysis_T5StrategyPreservationManual422AndInvalidEpisodeNum(t *testing.T) {
	t.Run("non-pattern recalc keeps ManualSubmitted false; changed pattern switches to true", func(t *testing.T) {
		var lastReq domain.SeriesAnalysisRequest
		svc := &fakeSeriesAnalysisService{
			analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
				lastReq = req
				return domain.SeriesAnalysisResult{
					State:          domain.SeriesAnalysisStateConflicts,
					TorrentHash:    req.TorrentHash,
					MatchedPattern: "%t.S%sE%e.%*",
				}, nil
			},
		}
		h := newSeriesTestHandler(t, svc, nil)

		samePatForm := url.Values{
			"type":            {"serial"},
			"hash":            {"h123"},
			"manual":          {"0"},
			"matched_pattern": {"%t.S%sE%e.%*"},
			"pattern":         {"%t.S%sE%e.%*"},
			"title":           {"Andor Custom"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(samePatForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, lastReq.ManualSubmitted)
		require.Equal(t, "Andor Custom", lastReq.Title)

		diffPatForm := url.Values{
			"type":            {"serial"},
			"hash":            {"h123"},
			"manual":          {"0"},
			"matched_pattern": {"%t.S%sE%e.%*"},
			"pattern":         {"%t - %e.%*"},
		}
		req2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(diffPatForm.Encode()))
		req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, req2)
		require.Equal(t, http.StatusOK, rec2.Code)
		require.True(t, lastReq.ManualSubmitted)
	})

	t.Run("422 ErrAnalysisMultipleMainVideos preserves manual pattern on reanalyze", func(t *testing.T) {
		var reanalyzeReq domain.SeriesAnalysisRequest
		calls := 0
		svc := &fakeSeriesAnalysisService{
			analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
				calls++
				if calls == 1 {
					return domain.SeriesAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
				}
				reanalyzeReq = req
				return domain.SeriesAnalysisResult{
					State:           domain.SeriesAnalysisStateConflicts,
					TorrentHash:     req.TorrentHash,
					EditablePattern: req.Pattern,
					Plan: &domain.SeriesRenamePlan{
						TorrentHash:  req.TorrentHash,
						RangeSummary: "Andor - S01E01.mkv",
					},
				}, nil
			},
		}
		h := newSeriesTestHandler(t, svc, nil)

		form := url.Values{
			"type":        {"serial"},
			"hash":        {"h123"},
			"manual":      {"1"},
			"pattern":     {"%t - %e.%*"},
			"title":       {"Andor"},
			"season":      {"1"},
			"ep_num_0":    {"1"},
			"ep_0_path_0": {"a.mkv"},
			"ep_0_role_0": {"main"},
			"ep_0_path_1": {"b.mkv"},
			"ep_0_role_1": {"main"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.True(t, reanalyzeReq.ManualSubmitted)
		require.Equal(t, "%t - %e.%*", reanalyzeReq.Pattern)
		require.Empty(t, reanalyzeReq.EpisodeSelections)
		body := rec.Body.String()
		require.NotContains(t, body, `name="dry_run"`)
		require.Contains(t, body, `manual=1`)
	})

	t.Run("apply omits EpisodeNumber (-1) when change_ep_0 is empty", func(t *testing.T) {
		var gotPlan domain.SeriesRenamePlan
		svc := &fakeSeriesAnalysisService{}
		h := newSeriesTestHandler(t, svc, func(_ http.ResponseWriter, _ *http.Request, plan domain.SeriesRenamePlan, _ bool) {
			gotPlan = plan
		})

		form := url.Values{
			"type":              {"serial"},
			"hash":              {"h123"},
			"change_src_0":      {"a.mkv"},
			"change_dst_path_0": {"Show - S01E01.mkv"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, gotPlan.Changes, 1)
		require.Equal(t, -1, gotPlan.Changes[0].EpisodeNumber)
	})

	t.Run("apply returns 400 on invalid change_ep_0", func(t *testing.T) {
		svc := &fakeSeriesAnalysisService{}
		h := newSeriesTestHandler(t, svc, nil)

		form := url.Values{
			"type":              {"serial"},
			"hash":              {"h123"},
			"change_ep_0":       {"not-a-number"},
			"change_src_0":      {"a.mkv"},
			"change_dst_path_0": {"Show - S01E01.mkv"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestT7_SeriesMultipartAndFormErrorContentType(t *testing.T) {
	t.Run("series apply form uses multipart/form-data", func(t *testing.T) {
		svc := &fakeSeriesAnalysisService{
			analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
				return domain.SeriesAnalysisResult{
					State:       domain.SeriesAnalysisStateSuccess,
					TorrentHash: req.TorrentHash,
					Title:       "Andor",
					Season:      "1",
					SeasonCode:  "S01",
					Plan: &domain.SeriesRenamePlan{
						TorrentHash: req.TorrentHash,
						Title:       "Andor",
						Season:      "1",
						SeasonCode:  "S01",
						Changes: []domain.SeriesRenameChange{
							{EpisodeNumber: 1, SourcePath: "a.mkv", TargetPath: "Andor - S01E01.mkv", TargetName: "Andor - S01E01.mkv"},
						},
					},
				}, nil
			},
		}
		h := newSeriesTestHandler(t, svc, nil)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=serial&hash=h-mp", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `enctype="multipart/form-data"`)
	})

	t.Run("malformed form error preserves serial and anime templates and back links", func(t *testing.T) {
		h := newSeriesTestHandler(t, &fakeSeriesAnalysisService{}, nil)

		for _, tc := range []struct {
			name        string
			target      string
			referer     string
			bodyLen     int
			wantStatus  int
			wantHeading string
			wantBack    string
		}{
			{
				name:        "serial query",
				target:      "/zamazka/analysis/apply?type=serial",
				wantStatus:  http.StatusBadRequest,
				wantHeading: "Анализ сериала",
				wantBack:    "/zamazka/downloads?type=serial",
			},
			{
				name:        "anime query",
				target:      "/zamazka/analysis/apply?type=anime",
				wantStatus:  http.StatusBadRequest,
				wantHeading: "Анализ аниме",
				wantBack:    "/zamazka/downloads?type=anime",
			},
			{
				name:        "serial referer fallback on 413",
				target:      "/zamazka/analysis/apply",
				referer:     "http://example.local/zamazka/analysis?type=serial&hash=h-big",
				bodyLen:     maxAnalysisFormBytes + 1,
				wantStatus:  http.StatusRequestEntityTooLarge,
				wantHeading: "Анализ сериала",
				wantBack:    "/zamazka/downloads?type=serial",
			},
			{
				name:        "anime referer fallback on malformed form",
				target:      "/zamazka/analysis/apply",
				referer:     "http://example.local/zamazka/analysis?type=anime&hash=h-bad",
				wantStatus:  http.StatusBadRequest,
				wantHeading: "Анализ аниме",
				wantBack:    "/zamazka/downloads?type=anime",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bodyContent := "bad-multipart-body"
				if tc.bodyLen > 0 {
					bodyContent = strings.Repeat("a", tc.bodyLen)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.target, strings.NewReader(bodyContent))
				if tc.bodyLen > 0 {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				} else {
					req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
				}
				if tc.referer != "" {
					req.Header.Set("Referer", tc.referer)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				require.Equal(t, tc.wantStatus, rec.Code)
				body := rec.Body.String()
				require.Contains(t, body, tc.wantHeading)
				require.Contains(t, body, tc.wantBack)
			})
		}
	})
}
