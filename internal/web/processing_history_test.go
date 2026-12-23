package web

import (
	"context"
	"encoding/json"
	"errors"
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
	"zamazka/internal/usecase/environment"
)

type stubHistoryService struct {
	listFn         func(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error)
	detailFn       func(ctx context.Context, key domain.HistoryKey) (domain.HistorySummary, error)
	reportFn       func(ctx context.Context, key domain.HistoryKey) (*domain.HistoryReport, error)
	confirmationFn func(ctx context.Context, key domain.HistoryKey, action domain.HistoryAction) (domain.HistoryConfirmation, error)
	executeFn      func(ctx context.Context, cmd domain.HistoryCommand) (domain.HistoryOutcome, error)

	listCalls         []domain.DownloadCategory
	detailCalls       []domain.HistoryKey
	reportCalls       []domain.HistoryKey
	confirmationCalls []string
	executeCalls      []domain.HistoryCommand
}

func (s *stubHistoryService) List(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
	s.listCalls = append(s.listCalls, kind)
	if s.listFn != nil {
		return s.listFn(ctx, kind)
	}
	return []domain.HistorySummary{}, nil
}

func (s *stubHistoryService) Detail(ctx context.Context, key domain.HistoryKey) (domain.HistorySummary, error) {
	s.detailCalls = append(s.detailCalls, key)
	if s.detailFn != nil {
		return s.detailFn(ctx, key)
	}
	return domain.HistorySummary{}, domain.ErrHistoryNotFound
}

func (s *stubHistoryService) Report(ctx context.Context, key domain.HistoryKey) (*domain.HistoryReport, error) {
	s.reportCalls = append(s.reportCalls, key)
	if s.reportFn != nil {
		return s.reportFn(ctx, key)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubHistoryService) Confirmation(ctx context.Context, key domain.HistoryKey, action domain.HistoryAction) (domain.HistoryConfirmation, error) {
	s.confirmationCalls = append(s.confirmationCalls, key.String()+":"+string(action))
	if s.confirmationFn != nil {
		return s.confirmationFn(ctx, key, action)
	}
	return domain.HistoryConfirmation{}, domain.ErrHistoryNotFound
}

func (s *stubHistoryService) Execute(ctx context.Context, cmd domain.HistoryCommand) (domain.HistoryOutcome, error) {
	s.executeCalls = append(s.executeCalls, cmd)
	if s.executeFn != nil {
		return s.executeFn(ctx, cmd)
	}
	return domain.HistoryOutcome{}, nil
}

func sampleHistorySummary(kind domain.DownloadCategory, id string, strategy domain.AnimeStrategy) domain.HistorySummary {
	return domain.HistorySummary{
		Key:         domain.HistoryKey{ContentType: kind, ID: id},
		TorrentHash: "abc123def456",
		Revision:    domain.HistoryRevision("rev-1"),
		CompletedAt: time.Date(2026, 12, 20, 14, 30, 0, 0, time.UTC),
		HistorySummaryData: domain.HistorySummaryData{
			Title:           "Sample Title",
			Subtitle:        "Season 01",
			Strategy:        strategy,
			Category:        "tv-ready",
			RemuxTag:        "zamazano",
			TagAssigned:     strategy == domain.StrategyRemux,
			BasePath:        "/media/library/Sample Title",
			EpisodeCount:    12,
			FirstTargetName: "Sample Title S01E01.mkv",
			LastTargetName:  "Sample Title S01E12.mkv",
			HasPoster:       true,
			HasExtra:        true,
			HasNFO:          true,
		},
	}
}

func newTestHistoryHandler(t *testing.T, basePath string, svc *stubHistoryService) http.Handler {
	t.Helper()
	h, err := NewHandler(basePath, Dependencies{
		Overview: sampleWelcomeInfo(),
		History:  svc,
	})
	require.NoError(t, err)
	return h
}

func doHistoryRequest(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func doHistoryPost(t *testing.T, handler http.Handler, target string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHistoryListSeparateTypesAnimeGroupsEmptyAndInvalidType(t *testing.T) {
	t.Run("default type is serial and renders prefixed links", func(t *testing.T) {
		svc := &stubHistoryService{
			listFn: func(_ context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
				require.Equal(t, domain.CategorySerial, kind)
				return []domain.HistorySummary{sampleHistorySummary(domain.CategorySerial, "uuid-serial-1", "")}, nil
			},
		}
		h := newTestHistoryHandler(t, "/zamazka", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, svc.executeCalls)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, "/zamazka/static/bulma.min.css", doc.Find(`link[rel="stylesheet"]`).AttrOr("href", ""))
		require.Contains(t, rec.Body.String(), "Sample Title")
		require.Equal(t, 2, doc.Find(`a[href="/zamazka/history/serial/uuid-serial-1"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history?type=kino"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history?type=anime"]`).Length())
		require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/"]`).Length())
	})

	t.Run("anime renders flat-rename and remux in separate groups", func(t *testing.T) {
		flat := sampleHistorySummary(domain.CategoryAnime, "uuid-flat-1", domain.StrategyFlatRename)
		flat.Title = "Flat Anime Release"
		remux := sampleHistorySummary(domain.CategoryAnime, "uuid-remux-1", domain.StrategyRemux)
		remux.Title = "Remux Anime Release"

		svc := &stubHistoryService{
			listFn: func(_ context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
				require.Equal(t, domain.CategoryAnime, kind)
				return []domain.HistorySummary{flat, remux}, nil
			},
		}
		h := newTestHistoryHandler(t, "", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/history?type=anime")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		flatSection := doc.Find(`[data-group="flat_rename"]`).Text()
		remuxSection := doc.Find(`[data-group="remux"]`).Text()
		require.Contains(t, flatSection, "Flat Anime Release")
		require.NotContains(t, flatSection, "Remux Anime Release")
		require.Contains(t, remuxSection, "Remux Anime Release")
		require.NotContains(t, remuxSection, "Flat Anime Release")
	})

	t.Run("empty list returns 200 without error", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/history?type=kino")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "нет записей")
	})

	t.Run("invalid type returns 400", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/history?type=unknown")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, svc.listCalls)
	})

	t.Run("HEAD returns 200 with empty body", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "", svc)
		rec := doHistoryRequest(t, h, http.MethodHead, "/history?type=serial")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, rec.Body.String())
		require.Empty(t, svc.executeCalls)
	})
}

func TestHistoryDetailCompactSummaryAndSeparateRemuxActions(t *testing.T) {
	t.Run("remux card shows compact summary tag warning and three separate action links", func(t *testing.T) {
		summary := sampleHistorySummary(domain.CategoryAnime, "uuid-remux-2", domain.StrategyRemux)
		summary.TagAssigned = false
		svc := &stubHistoryService{
			detailFn: func(_ context.Context, key domain.HistoryKey) (domain.HistorySummary, error) {
				require.Equal(t, domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "uuid-remux-2"}, key)
				return summary, nil
			},
		}
		h := newTestHistoryHandler(t, "/zamazka", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/anime/uuid-remux-2")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, svc.executeCalls)

		body := rec.Body.String()
		for _, want := range []string{
			"Sample Title",
			"Season 01",
			"Аниме",
			"переупаковка",
			"tv-ready",
			"zamazano",
			"не назначен",
			"/media/library/Sample Title",
			"12",
			"Sample Title S01E01.mkv",
			"Sample Title S01E12.mkv",
			"Постер",
			"extra",
			"NFO",
		} {
			require.Contains(t, body, want)
		}

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/anime/uuid-remux-2/report"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/anime/uuid-remux-2/confirm/delete"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/anime/uuid-remux-2/confirm/delete-remux-files"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/anime/uuid-remux-2/confirm/forget"]`).Length())
		require.Zero(t, doc.Find("form").Length(), "detail card must not trigger mutations directly")
	})

	t.Run("serial card omits delete-remux-files action", func(t *testing.T) {
		svc := &stubHistoryService{
			detailFn: func(_ context.Context, _ domain.HistoryKey) (domain.HistorySummary, error) {
				return sampleHistorySummary(domain.CategorySerial, "uuid-serial-2", ""), nil
			},
		}
		h := newTestHistoryHandler(t, "", svc)
		rec := doHistoryRequest(t, h, http.MethodGet, "/history/serial/uuid-serial-2")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`a[href="/history/serial/uuid-serial-2/confirm/delete"]`).Length())
		require.Equal(t, 0, doc.Find(`a[href="/history/serial/uuid-serial-2/confirm/delete-remux-files"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/history/serial/uuid-serial-2/confirm/forget"]`).Length())
	})

	t.Run("detail not found returns 404 and invalid type returns 400", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "", svc)
		require.Equal(t, http.StatusNotFound, doHistoryRequest(t, h, http.MethodGet, "/history/kino/missing-id").Code)
		require.Equal(t, http.StatusBadRequest, doHistoryRequest(t, h, http.MethodGet, "/history/bad/id").Code)
	})
}

func TestHistoryReportDownloadHeadersAndNoSecrets(t *testing.T) {
	svc := &stubHistoryService{
		reportFn: func(_ context.Context, key domain.HistoryKey) (*domain.HistoryReport, error) {
			return &domain.HistoryReport{
				Version:     domain.HistoryReportVersion,
				Key:         key,
				TorrentHash: "abc123",
				Title:       "Report Title",
				CompletedAt: time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC),
				Category:    "movies-ready",
				Steps:       []string{"renamed main file"},
				Renames:     []domain.HistoryRename{{SourceName: "raw.mkv", TargetName: "Movie (2026).mkv"}},
				Files: []domain.HistoryReportFile{
					{Kind: domain.ArtifactPosterFile, Path: "/media/movies/Movie (2026)/poster.jpg", Size: 1024},
				},
			}, nil
		},
	}
	h := newTestHistoryHandler(t, "/zamazka", svc)
	rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/kino/uuid-kino-1/report")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.Contains(t, rec.Header().Get("Content-Disposition"), "attachment;")
	require.Contains(t, rec.Header().Get("Content-Disposition"), "uuid-kino-1")

	body := rec.Body.String()
	for _, secretKey := range []string{"password", "cookie", "session", "credential", "token"} {
		require.NotContains(t, strings.ToLower(body), secretKey)
	}
	var parsed domain.HistoryReport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &parsed))
	require.Equal(t, domain.HistoryReportVersion, parsed.Version)
	require.Equal(t, "Report Title", parsed.Title)

	headRec := doHistoryRequest(t, h, http.MethodHead, "/zamazka/history/kino/uuid-kino-1/report")
	require.Equal(t, http.StatusOK, headRec.Code)
	require.Equal(t, "no-store", headRec.Header().Get("Cache-Control"))
	require.Empty(t, headRec.Body.String())
}

func TestHistoryConfirmGETNoMutationAndForgetWarning(t *testing.T) {
	summary := sampleHistorySummary(domain.CategoryAnime, "uuid-anime-9", domain.StrategyRemux)
	svc := &stubHistoryService{
		confirmationFn: func(_ context.Context, key domain.HistoryKey, action domain.HistoryAction) (domain.HistoryConfirmation, error) {
			return domain.HistoryConfirmation{
				Key:      key,
				Action:   action,
				Revision: domain.HistoryRevision("rev-99"),
				Summary:  summary,
			}, nil
		},
	}
	h := newTestHistoryHandler(t, "/zamazka", svc)

	rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/anime/uuid-anime-9/confirm/forget")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, svc.executeCalls)

	body := rec.Body.String()
	require.Contains(t, body, "не будут удалены")
	require.Contains(t, body, "qBittorrent")
	require.Contains(t, body, "на диске")

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, "/zamazka/history/anime/uuid-anime-9/confirm/forget", doc.Find("form").AttrOr("action", ""))
	require.Equal(t, "rev-99", doc.Find(`input[name="revision"]`).AttrOr("value", ""))
	require.Equal(t, 2, doc.Find(`a[href="/zamazka/history/anime/uuid-anime-9"]`).Length())

	headRec := doHistoryRequest(t, h, http.MethodHead, "/zamazka/history/anime/uuid-anime-9/confirm/forget")
	require.Equal(t, http.StatusOK, headRec.Code)
	require.Empty(t, headRec.Body.String())
	require.Empty(t, svc.executeCalls)
}

func TestHistoryConfirmPOSTCSRFValidationOutcomesAndErrors(t *testing.T) {
	target := "/zamazka/history/anime/uuid-remux-3/confirm/delete-remux-files"
	validForm := url.Values{
		"revision": {"rev-3"},
		"confirm":  {"1"},
	}

	t.Run("cross-origin POST rejected with 403", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "/zamazka", svc)
		rec := doHistoryPost(t, h, target, validForm, map[string]string{
			"Origin":         "https://evil.example",
			"Sec-Fetch-Site": "cross-site",
		})
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Empty(t, svc.executeCalls)
	})

	t.Run("missing confirm or revision rejected with 400", func(t *testing.T) {
		svc := &stubHistoryService{}
		h := newTestHistoryHandler(t, "/zamazka", svc)
		require.Equal(t, http.StatusBadRequest, doHistoryPost(t, h, target, url.Values{"revision": {"rev-3"}}, nil).Code)
		require.Equal(t, http.StatusBadRequest, doHistoryPost(t, h, target, url.Values{"confirm": {"1"}}, nil).Code)
		require.Empty(t, svc.executeCalls)
	})

	t.Run("success translates warning codes and links to list", func(t *testing.T) {
		svc := &stubHistoryService{
			executeFn: func(_ context.Context, cmd domain.HistoryCommand) (domain.HistoryOutcome, error) {
				require.Equal(t, domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "uuid-remux-3"}, cmd.Key)
				require.Equal(t, domain.HistoryRevision("rev-3"), cmd.Revision)
				require.Equal(t, domain.HistoryActionDeleteRemuxFiles, cmd.Action)
				return domain.HistoryOutcome{
					Key:            cmd.Key,
					Action:         cmd.Action,
					HistoryRemoved: true,
					Warnings:       []string{"torrent_absent", "source_torrent_absent", "cleanup_path_absent"},
					Steps: []domain.HistoryStep{
						{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: "/media/ep1.mkv"},
						{Kind: domain.HistoryStepHistoryDelete, Outcome: domain.HistoryStepDone},
					},
				}, nil
			},
		}
		h := newTestHistoryHandler(t, "/zamazka", svc)
		rec := doHistoryPost(t, h, target, validForm, map[string]string{
			"Origin": "http://example.com",
		})
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		require.NotContains(t, body, "source_torrent_absent")
		require.NotContains(t, body, "cleanup_path_absent")
		require.Contains(t, strings.ToLower(body), "исходная загрузка")
		require.Contains(t, body, "/media/ep1.mkv")
		require.Contains(t, body, `href="/zamazka/history?type=anime"`)
	})

	t.Run("error statuses and partial outcome details", func(t *testing.T) {
		cases := []struct {
			name        string
			err         error
			wantStatus  int
			wantSubstr  string
			forbidSubst string
		}{
			{name: "invalid request 400", err: domain.ErrHistoryInvalidRequest, wantStatus: http.StatusBadRequest},
			{name: "action not allowed 400", err: domain.ErrHistoryActionNotAllowed, wantStatus: http.StatusBadRequest},
			{name: "not found 404", err: domain.ErrHistoryNotFound, wantStatus: http.StatusNotFound},
			{name: "revision conflict 409", err: domain.ErrHistoryRevisionConflict, wantStatus: http.StatusConflict},
			{name: "scope conflict 409", err: domain.ErrHistoryScopeConflict, wantStatus: http.StatusConflict},
			{name: "scope outside root 409", err: domain.ErrHistoryScopeOutsideRoot, wantStatus: http.StatusConflict},
			{name: "torrent unavailable 503", err: domain.ErrHistoryTorrentUnavailable, wantStatus: http.StatusServiceUnavailable, wantSubstr: "Локальная зачистка не выполнялась"},
			{name: "tag remove wrapped unavailable 503", err: fmt.Errorf("%w: %w", domain.ErrHistoryTagRemoveFailed, domain.ErrHistoryTorrentUnavailable), wantStatus: http.StatusServiceUnavailable, wantSubstr: "служебный тег", forbidSubst: "Локальная зачистка не выполнялась"},
			{name: "tag remove wrapped unknown 502", err: fmt.Errorf("%w: %w", domain.ErrHistoryTagRemoveFailed, domain.ErrHistoryTorrentOutcomeUnknown), wantStatus: http.StatusBadGateway, wantSubstr: "снятия служебного тега", forbidSubst: "Локальная зачистка не выполнялась"},
			{name: "torrent rejected 502", err: domain.ErrHistoryTorrentRejected, wantStatus: http.StatusBadGateway},
			{name: "torrent unknown 502", err: domain.ErrHistoryTorrentOutcomeUnknown, wantStatus: http.StatusBadGateway},
			{name: "tag remove rejected 502", err: domain.ErrHistoryTagRemoveFailed, wantStatus: http.StatusBadGateway, wantSubstr: "снятие служебного тега", forbidSubst: "Локальная зачистка не выполнялась"},
			{name: "cleanup failed 500", err: domain.ErrHistoryCleanupFailed, wantStatus: http.StatusInternalServerError},
			{name: "unexpected 500", err: errors.New("boom"), wantStatus: http.StatusInternalServerError},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc := &stubHistoryService{
					executeFn: func(_ context.Context, cmd domain.HistoryCommand) (domain.HistoryOutcome, error) {
						return domain.HistoryOutcome{
							Key:            cmd.Key,
							Action:         cmd.Action,
							HistoryRemoved: false,
							ProblemPaths:   []string{"/media/locked.mkv"},
							Steps: []domain.HistoryStep{
								{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepError, Target: "/media/locked.mkv", Message: "permission denied"},
							},
						}, tc.err
					},
				}
				h := newTestHistoryHandler(t, "/zamazka", svc)
				rec := doHistoryPost(t, h, target, validForm, map[string]string{
					"Origin": "http://example.com",
				})
				require.Equal(t, tc.wantStatus, rec.Code)
				body := rec.Body.String()
				if tc.wantSubstr != "" {
					require.Contains(t, body, tc.wantSubstr)
				}
				if tc.forbidSubst != "" {
					require.NotContains(t, body, tc.forbidSubst)
				}
				require.Contains(t, body, "/media/locked.mkv")
				require.Contains(t, body, "запись в истории сохранена")
				require.Contains(t, body, `href="/zamazka/history/anime/uuid-remux-3/confirm/delete-remux-files"`)
			})
		}
	})
}

func TestWelcomeNavigationIncludesHistoryLinkWhenAttached(t *testing.T) {
	info := sampleWelcomeInfo()
	info.ConnectionStatus = environment.ConnectionConnected
	h, err := NewHandler("/zamazka", Dependencies{
		Overview:  info,
		Downloads: noopDownloadsService{},
		History:   &stubHistoryService{},
	})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
	require.Equal(t, http.StatusOK, rec.Code)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
	require.NoError(t, err)
	require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())
}

func TestApplyAndAnimeResultShowHistoryLinkOnlyWhenPublished(t *testing.T) {
	t.Run("apply result completed with history id renders link", func(t *testing.T) {
		pages, err := loadPageTemplates()
		require.NoError(t, err)
		app := &appHandler{prefix: "/zamazka", pages: pages}

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/apply", nil)
		app.renderApplyResult(rec, req, domain.CategoryKino, &domain.ApplyResult{
			ContentType: domain.CategoryKino,
			TorrentHash: "h1",
			Title:       "Movie",
			State:       domain.ApplyStateCompleted,
			HistoryID:   "uuid-pub-1",
		}, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `href="/zamazka/history/kino/uuid-pub-1"`)

		dryRec := httptest.NewRecorder()
		app.renderApplyResult(dryRec, req, domain.CategoryKino, &domain.ApplyResult{
			ContentType: domain.CategoryKino,
			TorrentHash: "h1",
			Title:       "Movie",
			State:       domain.ApplyStateDryRun,
			DryRun:      true,
			HistoryID:   "uuid-pub-1",
		}, nil)
		require.NotContains(t, dryRec.Body.String(), "/history/kino/")

		noIDRec := httptest.NewRecorder()
		app.renderApplyResult(noIDRec, req, domain.CategoryKino, &domain.ApplyResult{
			ContentType: domain.CategoryKino,
			TorrentHash: "h1",
			Title:       "Movie",
			State:       domain.ApplyStateCompleted,
		}, nil)
		require.NotContains(t, noIDRec.Body.String(), "/history/kino/")
	})

	t.Run("anime result completed with history id renders link", func(t *testing.T) {
		pages, err := loadPageTemplates()
		require.NoError(t, err)
		app := &appHandler{prefix: "/zamazka", pages: pages}

		data := app.buildAnimeResultViewData(&domain.AnimeProcessResult{
			TorrentHash: "h2",
			Title:       "Anime",
			Strategy:    domain.StrategyFlatRename,
			State:       domain.AnimeProcessStateCompleted,
			HistoryID:   "uuid-anime-pub",
		}, true, nil, nil)
		require.Equal(t, "/zamazka/history/anime/uuid-anime-pub", data.HistoryURL)

		started := app.buildAnimeResultViewData(&domain.AnimeProcessResult{
			TorrentHash: "h2",
			Title:       "Anime",
			Strategy:    domain.StrategyRemux,
			State:       domain.AnimeProcessStateStarted,
			HistoryID:   "uuid-anime-pub",
		}, true, nil, nil)
		require.Empty(t, started.HistoryURL)
	})
}

func TestHistoryTemplatesEscapeUntrustedText(t *testing.T) {
	xss := `<script>alert("history-xss")</script>`
	summary := sampleHistorySummary(domain.CategorySerial, "uuid-xss", "")
	summary.Title = xss
	summary.BasePath = xss
	svc := &stubHistoryService{
		listFn: func(_ context.Context, _ domain.DownloadCategory) ([]domain.HistorySummary, error) {
			return []domain.HistorySummary{summary}, nil
		},
		detailFn: func(_ context.Context, _ domain.HistoryKey) (domain.HistorySummary, error) {
			return summary, nil
		},
	}
	h := newTestHistoryHandler(t, "", svc)
	listRec := doHistoryRequest(t, h, http.MethodGet, "/history")
	require.NotContains(t, listRec.Body.String(), xss)
	detailRec := doHistoryRequest(t, h, http.MethodGet, "/history/serial/uuid-xss")
	require.NotContains(t, detailRec.Body.String(), xss)
}
