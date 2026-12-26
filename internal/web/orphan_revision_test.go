package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/environment"
)

type stubOrphansService struct {
	scanFn         func(ctx context.Context) (domain.OrphanScanSummary, error)
	scanStatusFn   func() domain.OrphanScanStatus
	listFn         func(ctx context.Context) ([]domain.OrphanItem, error)
	confirmationFn func(ctx context.Context, key domain.HistoryKey) (domain.OrphanItem, error)
	executeFn      func(ctx context.Context, cmd domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error)

	scanCalls int
	listCalls int
}

func (s *stubOrphansService) Scan(ctx context.Context) (domain.OrphanScanSummary, error) {
	s.scanCalls++
	if s.scanFn != nil {
		return s.scanFn(ctx)
	}
	return domain.OrphanScanSummary{}, nil
}

func (s *stubOrphansService) ScanStatus() domain.OrphanScanStatus {
	if s.scanStatusFn != nil {
		return s.scanStatusFn()
	}
	return domain.OrphanScanStatus{
		BackgroundEnabled: true,
		IntervalMinutes:   10,
	}
}

func (s *stubOrphansService) ListOrphans(ctx context.Context) ([]domain.OrphanItem, error) {
	s.listCalls++
	if s.listFn != nil {
		return s.listFn(ctx)
	}
	return []domain.OrphanItem{}, nil
}

func (s *stubOrphansService) Confirmation(ctx context.Context, key domain.HistoryKey) (domain.OrphanItem, error) {
	if s.confirmationFn != nil {
		return s.confirmationFn(ctx, key)
	}
	return domain.OrphanItem{}, domain.ErrOrphanNotFound
}

func (s *stubOrphansService) Execute(ctx context.Context, cmd domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error) {
	if s.executeFn != nil {
		return s.executeFn(ctx, cmd)
	}
	return domain.OrphanCleanupOutcome{}, nil
}

func newTestOrphansHandler(t *testing.T, basePath string, svc *stubOrphansService) http.Handler {
	t.Helper()
	info := sampleWelcomeInfo()
	info.ConnectionStatus = environment.ConnectionConnected
	h, err := NewHandler(basePath, Dependencies{
		Overview:       info,
		Downloads:      noopDownloadsService{},
		History:        &stubHistoryService{},
		OrphansService: svc,
	})
	require.NoError(t, err)
	return h
}

func sampleOrphanItems() []domain.OrphanItem {
	return []domain.OrphanItem{
		{
			Key:         domain.HistoryKey{ContentType: domain.CategorySerial, ID: "serial-1"},
			Revision:    domain.HistoryRevision("rev-1"),
			ContentType: domain.CategorySerial,
			Title:       "Dark",
			Subtitle:    "Season 01",
			Action:      domain.OrphanActionDeleteArtifacts,
			BaseDir:     "/media/series/Dark/Season 01",
			PresentFiles: []domain.OrphanFileEntry{
				{Path: "/media/series/Dark/Season 01/tvshow.nfo", RelativePath: "tvshow.nfo", Kind: domain.ArtifactNFOFile},
				{Path: "/media/series/Dark/Season 01/poster.jpg", RelativePath: "poster.jpg", Kind: domain.ArtifactPosterFile},
			},
			InspectionWarning: "access_denied: /media/series/Dark/Season 01/extra",
		},
		{
			Key:                domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "remux-1"},
			Revision:           domain.HistoryRevision("rev-2"),
			ContentType:        domain.CategoryAnime,
			Strategy:           domain.StrategyRemux,
			Title:              "Mushishi",
			Subtitle:           "Season 01",
			Action:             domain.OrphanActionDeleteRemux,
			IsRemuxWithContent: true,
			BaseDir:            "/media/anime/Mushishi/Season 01",
			PresentFiles: []domain.OrphanFileEntry{
				{Path: "/media/anime/Mushishi/Season 01/Mushishi S01E01.mkv", RelativePath: "Mushishi S01E01.mkv", Kind: domain.ArtifactRemuxEpisode},
				{Path: "/media/anime/Mushishi/Season 01/poster.jpg", RelativePath: "poster.jpg", Kind: domain.ArtifactRemuxPoster},
				{Path: "/media/anime/Mushishi/Season 01/extras/NCOP.mkv", RelativePath: "extras/NCOP.mkv", Kind: domain.ArtifactRemuxExtra},
			},
		},
		{
			Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "flat-1"},
			Revision:    domain.HistoryRevision("rev-3"),
			ContentType: domain.CategoryAnime,
			Strategy:    domain.StrategyFlatRename,
			Title:       "Bocchi the Rock!",
			Subtitle:    "Season 01",
			Action:      domain.OrphanActionDeleteArtifacts,
			BaseDir:     "/media/anime/Bocchi the Rock!/Season 01",
			PresentFiles: []domain.OrphanFileEntry{
				{Path: "/media/anime/Bocchi the Rock!/Season 01/Rus Sound/.ignore", RelativePath: "Rus Sound/.ignore", Kind: domain.ArtifactIgnoreFile},
			},
		},
		{
			Key:         domain.HistoryKey{ContentType: domain.CategoryKino, ID: "kino-1"},
			Revision:    domain.HistoryRevision("rev-4"),
			ContentType: domain.CategoryKino,
			Title:       "Old Movie (1999)",
			Action:      domain.OrphanActionDeleteHistoryOnly,
		},
	}
}

func TestOrphansListEmptyAndScheduleStates(t *testing.T) {
	t.Run("empty list with enabled schedule and no prior scan", func(t *testing.T) {
		svc := &stubOrphansService{
			scanStatusFn: func() domain.OrphanScanStatus {
				return domain.OrphanScanStatus{
					BackgroundEnabled: true,
					IntervalMinutes:   15,
					HasLastScan:       false,
				}
			},
		}
		h := newTestOrphansHandler(t, "/zamazka", svc)
		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/orphans")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, contentSecurityPolicy, rec.Header().Get("Content-Security-Policy"))
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

		body := rec.Body.String()
		require.Contains(t, body, "Потеряшек нет")
		require.Contains(t, body, "По расписанию: каждые 15 мин")
		require.Contains(t, body, "Проверка ещё не выполнялась")
		require.Contains(t, body, "Автоматически ничего не удаляется")
		require.NotContains(t, body, "Проверка по расписанию отключена")
		require.NotContains(t, strings.ToLower(body), "<script")
		require.NotContains(t, strings.ToLower(body), "фон")

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
		require.NoError(t, err)
		require.Equal(t, "/zamazka/static/bulma.min.css", doc.Find(`link[rel="stylesheet"]`).AttrOr("href", ""))
		require.Equal(t, "/zamazka/orphans/scan", doc.Find("form").AttrOr("action", ""))
		require.Equal(t, "page", doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/orphans"]`).AttrOr("aria-current", ""))
	})

	t.Run("disabled schedule renders warning banner and 0 min badge", func(t *testing.T) {
		svc := &stubOrphansService{
			scanStatusFn: func() domain.OrphanScanStatus {
				return domain.OrphanScanStatus{
					BackgroundEnabled: false,
					IntervalMinutes:   0,
				}
			},
		}
		h := newTestOrphansHandler(t, "", svc)
		rec := doWelcomeRequest(t, h, http.MethodGet, "/orphans")
		require.Equal(t, http.StatusOK, rec.Code)

		body := rec.Body.String()
		require.Contains(t, body, "Расписание отключено · 0 мин")
		require.Contains(t, body, "Проверка по расписанию отключена")
		require.Contains(t, body, "orphan_scan_min = 0")
		require.Contains(t, body, "Проверка по расписанию не запускается")
	})

	t.Run("HEAD returns 200 with empty body", func(t *testing.T) {
		svc := &stubOrphansService{}
		h := newTestOrphansHandler(t, "", svc)
		rec := doWelcomeRequest(t, h, http.MethodHead, "/orphans")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, rec.Body.String())
	})
}

func TestOrphansListPopulatedCardsAllTypesAndConstraints(t *testing.T) {
	scannedAt := time.Date(2026, 12, 26, 18, 45, 0, 0, time.UTC)
	svc := &stubOrphansService{
		scanStatusFn: func() domain.OrphanScanStatus {
			return domain.OrphanScanStatus{
				BackgroundEnabled: true,
				IntervalMinutes:   10,
				HasLastScan:       true,
				LastScan:          domain.OrphanScanSummary{ScannedAt: scannedAt},
			}
		},
		listFn: func(context.Context) ([]domain.OrphanItem, error) {
			return sampleOrphanItems(), nil
		},
	}
	h := newTestOrphansHandler(t, "/zamazka", svc)
	rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/orphans")
	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	for _, want := range []string{
		"26.12.2026 18:45",
		"Сериал",
		"Фильм",
		"Аниме · flat-rename",
		"Аниме · переупаковка",
		"Dark",
		"Mushishi",
		"Bocchi the Rock!",
		"Old Movie (1999)",
		"Переупаковка · контент на диске",
		"Базовый каталог переупаковки:",
		"/media/anime/Mushishi/Season 01",
		"Каталог загрузки:",
		"/media/series/Dark/Season 01",
		"tvshow.nfo",
		"nfo-файл",
		"poster.jpg",
		"постер",
		"Rus Sound/.ignore",
		".ignore",
		"Mushishi S01E01.mkv",
		"файл переупаковки",
		"постер переупаковки",
		"материал extra",
		"Файлов приложения на диске нет — осталась только запись в истории",
		"access_denied: /media/series/Dark/Season 01/extra",
		"Удалить остатки и историю…",
		"Удалить переупаковку и историю…",
		"Удалить из истории…",
	} {
		require.Contains(t, body, want)
	}
	require.NotContains(t, strings.ToLower(body), "игнорировать")
	require.NotContains(t, strings.ToLower(body), "перепривязать")
	require.NotContains(t, strings.ToLower(body), "фон")

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, 4, doc.Find("article").Length())
	require.Equal(t, 1, doc.Find(`a[href="/zamazka/orphans/serial/serial-1/confirm"]`).Length())
	require.Equal(t, 1, doc.Find(`a[href="/zamazka/orphans/anime/remux-1/confirm"]`).Length())
	require.Equal(t, 1, doc.Find(`a[href="/zamazka/orphans/anime/flat-1/confirm"]`).Length())
	require.Equal(t, 1, doc.Find(`a[href="/zamazka/orphans/kino/kino-1/confirm"]`).Length())
}

func TestOrphansManualScanBannersAndCSRF(t *testing.T) {
	t.Run("success banner shows checked marked and restored counts", func(t *testing.T) {
		svc := &stubOrphansService{
			scanFn: func(context.Context) (domain.OrphanScanSummary, error) {
				return domain.OrphanScanSummary{
					ScannedAt:         time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC),
					CheckedCount:      14,
					MarkedOrphanCount: 2,
					RestoredCount:     1,
				}, nil
			},
			listFn: func(context.Context) ([]domain.OrphanItem, error) {
				return sampleOrphanItems()[:1], nil
			},
		}
		h := newTestOrphansHandler(t, "/zamazka", svc)
		rec := doHistoryPost(t, h, "/zamazka/orphans/scan", nil, map[string]string{
			"Origin": "http://example.com",
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, svc.scanCalls)
		body := rec.Body.String()
		require.Contains(t, body, "Проверка завершена")
		require.Contains(t, body, "Проверено завершённых записей: 14")
		require.Contains(t, body, "Новых потеряшек: 2")
		require.Contains(t, body, "Автоматически восстановлено: 1")
		require.Contains(t, body, "Dark")
	})

	errorCases := []struct {
		name       string
		err        error
		wantSubstr string
	}{
		{
			name:       "qbittorrent auth failure",
			err:        fmt.Errorf("%w: invalid creds", domain.ErrOrphanScanQBAuthFailed),
			wantSubstr: "ошибка авторизации в qBittorrent",
		},
		{
			name:       "qbittorrent unavailable",
			err:        fmt.Errorf("%w: timeout", domain.ErrOrphanScanQBUnavailable),
			wantSubstr: "нет связи с qBittorrent",
		},
		{
			name:       "generic scan failure",
			err:        errors.New("raw internal db detail"),
			wantSubstr: "не удалось выполнить проверку загрузок",
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name+" preserves saved orphan list", func(t *testing.T) {
			svc := &stubOrphansService{
				scanFn: func(context.Context) (domain.OrphanScanSummary, error) {
					return domain.OrphanScanSummary{}, tc.err
				},
				listFn: func(context.Context) ([]domain.OrphanItem, error) {
					return sampleOrphanItems()[:1], nil
				},
			}
			h := newTestOrphansHandler(t, "/zamazka", svc)
			rec := doHistoryPost(t, h, "/zamazka/orphans/scan", nil, map[string]string{
				"Origin": "http://example.com",
			})
			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			require.Contains(t, body, "Не удалось проверить загрузки в qBittorrent")
			require.Contains(t, body, tc.wantSubstr)
			require.Contains(t, body, "Состояние истории не изменено")
			require.NotContains(t, body, "raw internal db detail")
			require.Contains(t, body, "Dark")
		})
	}

	t.Run("cross-origin POST rejected with 403", func(t *testing.T) {
		svc := &stubOrphansService{}
		h := newTestOrphansHandler(t, "/zamazka", svc)
		rec := doHistoryPost(t, h, "/zamazka/orphans/scan", nil, map[string]string{
			"Origin":         "https://evil.example",
			"Sec-Fetch-Site": "cross-site",
		})
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Zero(t, svc.scanCalls)
	})
}

func TestOrphansListErrorAndEscaping(t *testing.T) {
	t.Run("list error returns 500", func(t *testing.T) {
		svc := &stubOrphansService{
			listFn: func(context.Context) ([]domain.OrphanItem, error) {
				return nil, errors.New("sqlite error")
			},
		}
		h := newTestOrphansHandler(t, "", svc)
		rec := doWelcomeRequest(t, h, http.MethodGet, "/orphans")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Contains(t, rec.Body.String(), "Не удалось загрузить список потеряшек")
		require.NotContains(t, rec.Body.String(), "sqlite error")
	})

	t.Run("escapes untrusted text", func(t *testing.T) {
		xss := `<script>alert("orphan-xss")</script>`
		svc := &stubOrphansService{
			listFn: func(context.Context) ([]domain.OrphanItem, error) {
				return []domain.OrphanItem{
					{
						Key:               domain.HistoryKey{ContentType: domain.CategorySerial, ID: "xss-1"},
						Title:             xss,
						Subtitle:          xss,
						BaseDir:           xss,
						InspectionWarning: xss,
						Action:            domain.OrphanActionDeleteArtifacts,
						PresentFiles: []domain.OrphanFileEntry{
							{RelativePath: xss, Kind: domain.ArtifactNFOFile},
						},
					},
				}, nil
			},
		}
		h := newTestOrphansHandler(t, "", svc)
		rec := doWelcomeRequest(t, h, http.MethodGet, "/orphans")
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotContains(t, rec.Body.String(), xss)
	})
}

func TestOrphansBottomNavAcrossAllRootScreensAndOverviewOnly(t *testing.T) {
	svc := &stubOrphansService{}
	h := newTestOrphansHandler(t, "/zamazka", svc)

	screens := []struct {
		path       string
		activeHref string
	}{
		{"/zamazka/", "/zamazka/"},
		{"/zamazka/downloads", "/zamazka/downloads"},
		{"/zamazka/history", "/zamazka/history"},
		{"/zamazka/orphans", "/zamazka/orphans"},
	}

	for _, sc := range screens {
		t.Run("4-item nav on "+sc.path, func(t *testing.T) {
			rec := doWelcomeRequest(t, h, http.MethodGet, sc.path)
			require.Equal(t, http.StatusOK, rec.Code)
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
			require.NoError(t, err)
			nav := doc.Find(`nav[aria-label="Основная навигация"] a`)
			require.Equal(t, 4, nav.Length())
			require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/"]`).Length())
			require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/downloads"]`).Length())
			require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())
			require.Equal(t, 1, doc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/orphans"]`).Length())
			require.Equal(t, "page", doc.Find(`nav[aria-label="Основная навигация"] a[href="`+sc.activeHref+`"]`).AttrOr("aria-current", ""))
		})
	}

	t.Run("overview-only hides orphans nav and returns 503", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionFailed
		ovHandler, err := NewHandler("/zamazka", Dependencies{
			Overview:       info,
			OverviewOnly:   true,
			OrphansService: &panicOrphansService{t: t},
		})
		require.NoError(t, err)

		ovRec := doWelcomeRequest(t, ovHandler, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, ovRec.Code)
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(ovRec.Body.String()))
		require.NoError(t, err)
		require.Zero(t, doc.Find(`nav[aria-label="Основная навигация"]`).Length())

		require.Equal(t, http.StatusServiceUnavailable, doWelcomeRequest(t, ovHandler, http.MethodGet, "/zamazka/orphans").Code)
		require.Equal(t, http.StatusServiceUnavailable, doHistoryPost(t, ovHandler, "/zamazka/orphans/scan", nil, map[string]string{
			"Origin": "http://example.com",
		}).Code)
	})
}
