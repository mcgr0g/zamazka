package web

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func doPostMultipart(t *testing.T, handler http.Handler, path string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		require.NoError(t, mw.WriteField(k, v))
	}
	require.NoError(t, mw.Close())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestRedownloadGetAllStates(t *testing.T) {
	info := sampleWelcomeInfo()
	info.SeriesCategories.AfterEnrichment = "series"

	t.Run("serial ready in target category shows in-place hint, diff, plan and 3 choices without script or bottom dock", func(t *testing.T) {
		rd := &stubRedownloadService{
			inspectFn: func(context.Context, domain.DownloadCategory, string) (*domain.RedownloadEvaluation, error) {
				return &domain.RedownloadEvaluation{
					ContentType: domain.CategorySerial,
					Torrent:     domain.RedownloadTorrentInput{Hash: "new-s", Name: "Severance.S02", Category: "series", Progress: 1},
					Status:      domain.RedownloadStatusReady,
					Candidate: &domain.RedownloadHistoryCandidate{
						Key:         domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"},
						TorrentHash: "old-s",
						Revision:    "rev-1",
						Title:       "Severance",
						Fact:        domain.EnrichmentFact{Summary: domain.HistorySummaryData{Subtitle: "S02"}},
					},
					Diff: domain.RedownloadFileDiff{OldFileCount: 8, NewFileCount: 10, AddedCount: 2, SizeChangedCount: 1, UnchangedCount: 7},
					SeriesPlan: &domain.SeriesRenamePlan{
						Title:           "Severance",
						SeasonCode:      "S02",
						MatchedPattern:  "%t.S%sE%e.%*",
						FirstTargetName: "Severance - S02E01.mkv",
						RangeSummary:    "… распознано 10 серий …",
						LastTargetName:  "Severance - S02E10.mkv",
						Changes:         make([]domain.SeriesRenameChange, 10),
					},
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type=serial&hash=new-s")
		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Zero(t, doc.Find("script").Length())
		require.Zero(t, doc.Find(".app-bottom-dock").Length())
		text := doc.Text()
		for _, want := range []string{
			"‹ Загрузки", "Severance · S02", "series", "переименованы на месте",
			"Файлов: 8 → 10 (+2 новых)", "Изменился размер: 1", "Без изменений: 7",
			"Severance - S02E01.mkv", "Severance - S02E10.mkv",
			"Применить прежние исправления", "Пробный запуск (DryRun)", "Применить",
			"Разобрать как новую", "Ничего не делать",
		} {
			require.Contains(t, text, want)
		}
	})

	t.Run("anime remux ready shows reuse/rebuild counts and numbered group order", func(t *testing.T) {
		rd := &stubRedownloadService{
			inspectFn: func(context.Context, domain.DownloadCategory, string) (*domain.RedownloadEvaluation, error) {
				return &domain.RedownloadEvaluation{
					ContentType: domain.CategoryAnime,
					Torrent:     domain.RedownloadTorrentInput{Hash: "new-a", Name: "Frieren", Category: "ani-raw", Progress: 1},
					Status:      domain.RedownloadStatusReady,
					Candidate: &domain.RedownloadHistoryCandidate{
						Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-1"},
						TorrentHash: "old-a",
						Revision:    "rev-a",
						Title:       "Frieren",
					},
					Diff:             domain.RedownloadFileDiff{OldFileCount: 34, NewFileCount: 42, AddedCount: 8, SizeChangedCount: 3, UnchangedCount: 31},
					RemuxReuseCount:  8,
					RemuxBuildCount:  3,
					RemuxSizeChanged: 1,
					RemuxNewEpisodes: 2,
					AnimePlan: &domain.AnimeEnrichmentPlan{
						Title:                  "Frieren",
						SeasonCode:             "S01",
						SelectedStrategy:       domain.StrategyRemux,
						SelectedVoiceGroups:    []string{"StudioBand", "AniLibria"},
						SelectedSubtitleGroups: []string{"Crunchyroll"},
					},
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type=anime&hash=new-a")
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		for _, want := range []string{
			"8 эпизодов", "3 эпизодов",
			"изменился размер исходных файлов — 1, новых эпизодов — 2",
			"1. StudioBand · 2. AniLibria", "1. Crunchyroll",
		} {
			require.Contains(t, body, want)
		}
	})

	blockedCases := []struct {
		name      string
		eval      *domain.RedownloadEvaluation
		wantState string
		wantText  []string
	}{
		{
			name: "live old torrent",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategorySerial, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockLiveOldTorrent, OldTorrentLive: true, OldTorrentCat: "series",
				Candidate: &domain.RedownloadHistoryCandidate{Title: "The Bear"},
			},
			wantState: "blocked",
			wantText:  []string{"Прежняя загрузка активна", "The Bear", "series", "Забыть"},
		},
		{
			name: "movie multiple videos",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategoryKino, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockMovieMultipleVideos, BlockDetail: "Обнаружено более одного видеофайла (2).",
			},
			wantState: "blocked",
			wantText:  []string{"Несколько видеофайлов", "более одного видеофайла (2)"},
		},
		{
			name: "missing anime group",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategoryAnime, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockMissingAnimeGroup, BlockDetail: "Отсутствует группа озвучки «StudioBand».",
			},
			wantState: "blocked",
			wantText:  []string{"Не хватает аниме-группы", "StudioBand"},
		},
		{
			name: "remux target overlap",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategoryAnime, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockRemuxTargetOverlap, BlockDetail: "Каталог загрузки совпадает с ani-ready.",
			},
			wantState: "blocked",
			wantText:  []string{"Совпадение каталогов", "ani-ready"},
		},
		{
			name: "low similarity",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategorySerial, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockInsufficientSimilarity,
			},
			wantState: "blocked",
			wantText:  []string{"Мало сходства", "Перезагрузка не подтверждена"},
		},
		{
			name: "ambiguous match lists titles",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategorySerial, Status: domain.RedownloadStatusBlocked,
				BlockReason: domain.BlockAmbiguousMatch, AmbiguousTitles: []string{"Show A", "Show B"},
			},
			wantState: "blocked",
			wantText:  []string{"Неоднозначное совпадение", "Show A", "Show B"},
		},
		{
			name: "no match",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategorySerial, Status: domain.RedownloadStatusNone,
			},
			wantState: "blocked",
			wantText:  []string{"Перезагрузка не подтверждена", "Нет совпадения"},
		},
		{
			name: "incomplete",
			eval: &domain.RedownloadEvaluation{
				ContentType: domain.CategorySerial, Status: domain.RedownloadStatusNotReady,
				Torrent: domain.RedownloadTorrentInput{Hash: "inc", Progress: 0.65},
			},
			wantState: "not_ready",
			wantText:  []string{"Загрузка не завершена", "65%"},
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			eval := tc.eval
			if eval.Torrent.Hash == "" {
				eval.Torrent.Hash = "h-case"
			}
			rd := &stubRedownloadService{
				inspectFn: func(context.Context, domain.DownloadCategory, string) (*domain.RedownloadEvaluation, error) {
					return eval, nil
				},
			}
			h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
			require.NoError(t, err)

			rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type="+string(eval.ContentType)+"&hash="+eval.Torrent.Hash)
			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			require.Contains(t, body, `data-state="`+tc.wantState+`"`)
			for _, w := range tc.wantText {
				require.Contains(t, body, w)
			}
		})
	}

	t.Run("qBittorrent error hides raw detail", func(t *testing.T) {
		rd := &stubRedownloadService{
			inspectFn: func(context.Context, domain.DownloadCategory, string) (*domain.RedownloadEvaluation, error) {
				return nil, errors.Join(domain.ErrRedownloadQBTimeout, errors.New("secret-internal-token"))
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type=serial&hash=h1")
		require.Equal(t, http.StatusGatewayTimeout, rec.Code)
		require.Contains(t, rec.Body.String(), "таймаут")
		require.NotContains(t, rec.Body.String(), "secret-internal-token")
	})

	t.Run("invalid query returns 400 and missing returns 404", func(t *testing.T) {
		rd := &stubRedownloadService{}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		require.Equal(t, http.StatusBadRequest, doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type=bad&hash=h1").Code)
		require.Equal(t, http.StatusNotFound, doWelcomeRequest(t, h, http.MethodGet, "/zamazka/redownload?type=serial&hash=missing").Code)
	})
}

func TestRedownloadApplyPostFlows(t *testing.T) {
	info := sampleWelcomeInfo()

	t.Run("serial DryRun posts to /redownload/apply with replace fields and accepts multipart submit", func(t *testing.T) {
		var lastReq *domain.RedownloadApplyRequest
		rd := &stubRedownloadService{
			applyFn: func(_ context.Context, req *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error) {
				cp := *req
				lastReq = &cp
				return &domain.RedownloadApplyOutcome{
					ContentType: domain.CategorySerial,
					Replace: &domain.HistoryReplaceTarget{
						Key:              domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"},
						OldHash:          "old-s",
						ExpectedRevision: "rev-1",
					},
					PlanJSON: `{"TorrentHash":"new-s"}`,
					ApplyResult: &domain.ApplyResult{
						ContentType: domain.CategorySerial,
						TorrentHash: "new-s",
						Title:       "Severance",
						State:       dryStateSerial(req.DryRun),
						DryRun:      req.DryRun,
						HistoryID:   "s-1",
					},
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		recDry := doPostForm(t, h, "/zamazka/redownload/apply", url.Values{
			"type": {"serial"}, "hash": {"new-s"}, "old_id": {"s-1"}, "old_hash": {"old-s"}, "expected_revision": {"rev-1"}, "dry_run": {"1"},
		})
		require.Equal(t, http.StatusOK, recDry.Code)
		doc, err := goquery.NewDocumentFromReader(recDry.Body)
		require.NoError(t, err)
		action, _ := doc.Find("form").Attr("action")
		require.Equal(t, "/zamazka/redownload/apply", action)
		for name, want := range map[string]string{
			"type": "serial", "hash": "new-s", "old_id": "s-1", "old_hash": "old-s", "expected_revision": "rev-1", "plan_json": `{"TorrentHash":"new-s"}`,
		} {
			val, ok := doc.Find(`form input[name="` + name + `"]`).Attr("value")
			require.True(t, ok, name)
			require.Equal(t, want, val, name)
		}

		recApply := doPostMultipart(t, h, "/zamazka/redownload/apply", map[string]string{
			"type": "serial", "hash": "new-s", "old_id": "s-1", "old_hash": "old-s", "expected_revision": "rev-1", "plan_json": `{"TorrentHash":"new-s"}`, "dry_run": "0",
		})
		require.Equal(t, http.StatusOK, recApply.Code)
		require.NotNil(t, lastReq)
		require.False(t, lastReq.DryRun)
		require.Equal(t, `{"TorrentHash":"new-s"}`, lastReq.PlanJSON)
	})

	t.Run("anime remux DryRun avoids duplicate type/hash/strategy inputs and returns 202 on start", func(t *testing.T) {
		rd := &stubRedownloadService{
			applyFn: func(_ context.Context, req *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error) {
				state := domain.AnimeProcessStateStarted
				if req.DryRun {
					state = domain.AnimeProcessStateDryRun
				}
				return &domain.RedownloadApplyOutcome{
					ContentType: domain.CategoryAnime,
					Replace: &domain.HistoryReplaceTarget{
						Key:              domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-1"},
						OldHash:          "old-a",
						ExpectedRevision: "rev-a",
					},
					PlanJSON: `{"TorrentHash":"new-a"}`,
					AnimeResult: &domain.AnimeProcessResult{
						TorrentHash: "new-a",
						Title:       "Frieren",
						SeasonCode:  "S01",
						Strategy:    domain.StrategyRemux,
						State:       state,
						DryRun:      req.DryRun,
					},
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
		require.NoError(t, err)

		recDry := doPostForm(t, h, "/zamazka/redownload/apply", url.Values{"type": {"anime"}, "hash": {"new-a"}, "dry_run": {"1"}})
		require.Equal(t, http.StatusOK, recDry.Code)
		doc, err := goquery.NewDocumentFromReader(recDry.Body)
		require.NoError(t, err)
		action, _ := doc.Find("form").Attr("action")
		require.Equal(t, "/zamazka/redownload/apply", action)
		for _, uniqueName := range []string{"type", "hash", "strategy"} {
			require.Equal(t, 1, doc.Find(`form input[name="`+uniqueName+`"]`).Length(), uniqueName)
		}
		require.Equal(t, 1, doc.Find(`form input[name="old_id"]`).Length())
		require.Equal(t, 1, doc.Find(`form input[name="plan_json"]`).Length())

		recStart := doPostMultipart(t, h, "/zamazka/redownload/apply", map[string]string{"type": "anime", "hash": "new-a", "dry_run": "0"})
		require.Equal(t, http.StatusAccepted, recStart.Code)
	})

	t.Run("error statuses, CSRF and partial error rendering", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			want int
		}{
			{name: "snapshot mismatch", err: domain.ErrRedownloadSnapshotMismatch, want: http.StatusConflict},
			{name: "revision conflict", err: domain.ErrRedownloadRevisionConflict, want: http.StatusConflict},
			{name: "blocked", err: domain.ErrRedownloadBlocked, want: http.StatusConflict},
			{name: "not ready", err: domain.ErrRedownloadNotReady, want: http.StatusConflict},
			{name: "not found", err: domain.ErrRedownloadNotFound, want: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rd := &stubRedownloadService{
					applyFn: func(context.Context, *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error) {
						return nil, tc.err
					},
				}
				h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rd})
				require.NoError(t, err)
				rec := doPostForm(t, h, "/zamazka/redownload/apply", url.Values{"type": {"serial"}, "hash": {"new-s"}})
				require.Equal(t, tc.want, rec.Code)
			})
		}

		rdPartial := &stubRedownloadService{
			applyFn: func(context.Context, *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error) {
				return nil, &domain.ApplyPartialError{
					ContentType:     domain.CategorySerial,
					TorrentHash:     "new-s",
					FailedStage:     domain.ApplyStageRename,
					FailedStepLabel: "rename E01",
					ExecutedSteps:   []domain.ApplyExecutedStep{{Kind: domain.ApplyStepKindRename, Label: "ok step"}},
					RemainingSteps:  []domain.ApplyExecutedStep{{Kind: domain.ApplyStepKindRename, Label: "left step"}},
					Cause:           errors.New("boom"),
				}
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, Downloads: &stubDownloadsService{}, Redownload: rdPartial})
		require.NoError(t, err)
		recPartial := doPostForm(t, h, "/zamazka/redownload/apply", url.Values{"type": {"serial"}, "hash": {"new-s"}})
		require.Equal(t, http.StatusInternalServerError, recPartial.Code)
		require.Contains(t, recPartial.Body.String(), "ok step")
		require.Contains(t, recPartial.Body.String(), "left step")

		// Cross-origin CSRF rejected with 403.
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/redownload/apply", strings.NewReader("type=serial&hash=new-s"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		csrfRec := httptest.NewRecorder()
		h.ServeHTTP(csrfRec, req)
		require.Equal(t, http.StatusForbidden, csrfRec.Code)
	})
}

func dryStateSerial(dry bool) domain.ApplyState {
	if dry {
		return domain.ApplyStateDryRun
	}
	return domain.ApplyStateCompleted
}
