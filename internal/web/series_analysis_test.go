package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
		require.Contains(t, statusText, "Получится")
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
