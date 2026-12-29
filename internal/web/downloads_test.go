package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/redownload"
)

type stubDownloadsService struct {
	listFn      func(ctx context.Context, contentType domain.DownloadCategory) ([]downloads.Item, error)
	candidateFn func(ctx context.Context, contentType domain.DownloadCategory, hash string) (downloads.Item, error)
	deleteFn    func(ctx context.Context, contentType domain.DownloadCategory, hash string) error

	deleteCalls []string
}

func (s *stubDownloadsService) List(ctx context.Context, contentType domain.DownloadCategory) ([]downloads.Item, error) {
	if s.listFn != nil {
		return s.listFn(ctx, contentType)
	}
	return []downloads.Item{}, nil
}

func (s *stubDownloadsService) GetDeleteCandidate(ctx context.Context, contentType domain.DownloadCategory, hash string) (downloads.Item, error) {
	if s.candidateFn != nil {
		return s.candidateFn(ctx, contentType, hash)
	}
	return downloads.Item{}, downloads.ErrDownloadNotFound
}

func (s *stubDownloadsService) Delete(ctx context.Context, contentType domain.DownloadCategory, hash string) error {
	s.deleteCalls = append(s.deleteCalls, string(contentType)+":"+hash)
	if s.deleteFn != nil {
		return s.deleteFn(ctx, contentType, hash)
	}
	return nil
}

type stubAnimeProcessingService struct {
	processFn func(ctx context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error)
	retryFn   func(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}

//nolint:gocritic // hugeParam: реализует контракт AnimeProcessingService со структурой запроса по значению
func (s *stubAnimeProcessingService) ProcessAnime(ctx context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	if s.processFn != nil {
		return s.processFn(ctx, req)
	}
	return domain.AnimeProcessResult{}, nil
}

func (s *stubAnimeProcessingService) RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error) {
	if s.retryFn != nil {
		return s.retryFn(ctx, hash)
	}
	return domain.AnimeProcessResult{}, nil
}

func doPostForm(t *testing.T, handler http.Handler, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestDownloadsListTypesEmptyAndPrefixLinks(t *testing.T) {
	for _, base := range []struct {
		raw    string
		prefix string
	}{
		{raw: "/", prefix: ""},
		{raw: "/zamazka", prefix: "/zamazka"},
	} {
		t.Run("base="+base.raw, func(t *testing.T) {
			var gotTypes []domain.DownloadCategory
			svc := &stubDownloadsService{
				listFn: func(_ context.Context, ct domain.DownloadCategory) ([]downloads.Item, error) {
					gotTypes = append(gotTypes, ct)
					switch ct {
					case domain.CategorySerial:
						return []downloads.Item{
							{
								Hash:        "ser-1",
								Name:        "Severance.S02.1080p",
								ContentType: domain.CategorySerial,
								Size:        2 * 1024 * 1024 * 1024,
								NumFiles:    10,
								State:       "uploading",
								Progress:    1,
								CanAnalyze:  true,
								CanDelete:   true,
							},
						}, nil
					case domain.CategoryKino:
						return []downloads.Item{}, nil
					case domain.CategoryAnime:
						return []downloads.Item{
							{
								Hash:        "ani-proc",
								Name:        "Frieren [Processing]",
								ContentType: domain.CategoryAnime,
								Size:        1024 * 1024,
								NumFiles:    12,
								AddedOn:     300,
								Progress:    1,
								AnimeStatus: domain.StatusProcessing,
								CanAnalyze:  false,
								CanRetry:    false,
								CanDelete:   false,
							},
							{
								Hash:            "ani-fail",
								Name:            "Chainsaw Man [Failed]",
								ContentType:     domain.CategoryAnime,
								Size:            512 * 1024,
								NumFiles:        8,
								AddedOn:         200,
								Progress:        1,
								AnimeStatus:     domain.StatusFailed,
								ProcessingError: "mkvmerge: disk full",
								CanAnalyze:      true,
								CanRetry:        true,
								CanDelete:       true,
							},
							{
								Hash:        "ani-ready",
								Name:        "Dandadan [Ready]",
								ContentType: domain.CategoryAnime,
								Size:        3 * 1024 * 1024,
								NumFiles:    12,
								AddedOn:     100,
								Progress:    0.75,
								CanAnalyze:  true,
								CanDelete:   true,
							},
						}, nil
					default:
						return nil, downloads.ErrInvalidContentType
					}
				},
			}

			handler, err := NewHandler(base.raw, Dependencies{
				Overview:  sampleWelcomeInfo(),
				Downloads: svc,
			})
			require.NoError(t, err)

			// 1. По умолчанию (без ?type) открываются сериалы.
			rec := doWelcomeRequest(t, handler, http.MethodGet, base.prefix+"/downloads")
			require.Equal(t, http.StatusOK, rec.Code)
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
			require.NoError(t, err)
			require.Zero(t, doc.Find("script").Length())
			require.Contains(t, rec.Body.String(), "Severance.S02.1080p")
			require.Contains(t, rec.Body.String(), "2.0 ГБ")
			require.Equal(t, 1, doc.Find(`a[href="`+base.prefix+`/analysis?hash=ser-1&type=serial"]`).Length())
			require.Equal(t, 1, doc.Find(`a[href="`+base.prefix+`/downloads/delete?hash=ser-1&type=serial"]`).Length())

			// Фильтр типа контента внизу + нижнее меню без счётчиков.
			tabs := doc.Find(`nav[aria-label="Тип контента"] a`)
			require.Equal(t, 3, tabs.Length())
			require.Equal(t, "Сериалы", strings.TrimSpace(tabs.Eq(0).Text()))
			require.Equal(t, "Фильмы", strings.TrimSpace(tabs.Eq(1).Text()))
			require.Equal(t, "Аниме", strings.TrimSpace(tabs.Eq(2).Text()))
			hrefMovies, _ := tabs.Eq(1).Attr("href")
			require.Equal(t, base.prefix+"/downloads?type=kino", hrefMovies)

			// 2. Фильмы: пустой список не оформляется как ошибка.
			recMovies := doWelcomeRequest(t, handler, http.MethodGet, base.prefix+"/downloads?type=kino")
			require.Equal(t, http.StatusOK, recMovies.Code)
			docMovies, err := goquery.NewDocumentFromReader(strings.NewReader(recMovies.Body.String()))
			require.NoError(t, err)
			require.Contains(t, recMovies.Body.String(), "В категории нет загрузок")
			require.Zero(t, docMovies.Find(`.notification.is-danger`).Length())

			// 3. Аниме: processing (заблокировано), failed (причина + retry + анализ + удаление), ready.
			recAnime := doWelcomeRequest(t, handler, http.MethodGet, base.prefix+"/downloads?type=anime")
			require.Equal(t, http.StatusOK, recAnime.Code)
			docAnime, err := goquery.NewDocumentFromReader(strings.NewReader(recAnime.Body.String()))
			require.NoError(t, err)

			articles := docAnime.Find("article.box")
			require.Equal(t, 3, articles.Length())

			// Карточка processing: метка есть, ссылок анализа/удаления и формы retry нет.
			procCard := articles.Eq(0)
			require.Contains(t, procCard.Text(), "Переупаковывается…")
			require.Zero(t, procCard.Find("a, button, form").Length())

			// Карточка failed: причина сбоя, retry-форма, анализ и удаление.
			failCard := articles.Eq(1)
			require.Contains(t, failCard.Text(), "Ошибка переупаковки")
			require.Contains(t, failCard.Text(), "mkvmerge: disk full")
			retryForm := failCard.Find(`form[method="post"]`)
			require.Equal(t, 1, retryForm.Length())
			action, _ := retryForm.Attr("action")
			require.Equal(t, base.prefix+"/anime/retry", action)
			require.Equal(t, 1, failCard.Find(`a[href="`+base.prefix+`/analysis?hash=ani-fail&type=anime"]`).Length())
			require.Equal(t, 1, failCard.Find(`a[href="`+base.prefix+`/downloads/delete?hash=ani-fail&type=anime"]`).Length())

			// Карточка ready: анализ и удаление без retry.
			readyCard := articles.Eq(2)
			require.Zero(t, readyCard.Find("form").Length())
			require.Equal(t, 1, readyCard.Find(`a[href="`+base.prefix+`/analysis?hash=ani-ready&type=anime"]`).Length())
			require.Equal(t, 1, readyCard.Find(`a[href="`+base.prefix+`/downloads/delete?hash=ani-ready&type=anime"]`).Length())

			require.Equal(t, []domain.DownloadCategory{
				domain.CategorySerial,
				domain.CategoryKino,
				domain.CategoryAnime,
			}, gotTypes)
		})
	}
}

func TestDownloadsListConnectionErrorAndInvalidType(t *testing.T) {
	var logBuf bytes.Buffer
	svc := &stubDownloadsService{
		listFn: func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
			return nil, fmt.Errorf("secret-host:8080 password=topsecret: %w", downloads.ErrQBittorrentUnavailable)
		},
	}

	handler, err := NewHandler("/zamazka", Dependencies{
		Overview:  sampleWelcomeInfo(),
		Downloads: svc,
		Logger:    slog.New(slog.NewJSONHandler(&logBuf, nil)),
	})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=kino")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Не удалось подключиться к qBittorrent")
	require.Contains(t, body, `href="/zamazka/downloads?type=kino"`)
	require.NotContains(t, body, "topsecret")
	require.NotContains(t, body, "secret-host:8080")
	require.Contains(t, logBuf.String(), "secret-host:8080")

	bad := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=music")
	require.Equal(t, http.StatusBadRequest, bad.Code)
	require.Contains(t, bad.Body.String(), "Неизвестный тип контента")
}

func TestDownloadsTemplateEscapesUntrustedFields(t *testing.T) {
	xss := `<script>alert("xss")</script>`
	svc := &stubDownloadsService{
		listFn: func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
			return []downloads.Item{
				{
					Hash:            "h1",
					Name:            xss,
					ContentType:     domain.CategoryAnime,
					State:           xss,
					AnimeStatus:     domain.StatusFailed,
					ProcessingError: xss,
					CanAnalyze:      true,
					CanRetry:        true,
					CanDelete:       true,
				},
			}, nil
		},
	}

	handler, err := NewHandler("/", Dependencies{Overview: sampleWelcomeInfo(), Downloads: svc})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/downloads?type=anime")
	require.Equal(t, http.StatusOK, rec.Code)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
	require.NoError(t, err)
	require.Zero(t, doc.Find("script").Length())
	require.NotContains(t, rec.Body.String(), xss)
}

func TestDownloadDeleteTwoStepFlowAndErrors(t *testing.T) {
	t.Run("GET confirmation is read-only and has nested header without bottom nav", func(t *testing.T) {
		svc := &stubDownloadsService{
			candidateFn: func(_ context.Context, ct domain.DownloadCategory, hash string) (downloads.Item, error) {
				return downloads.Item{
					Hash:        hash,
					Name:        "Dune.2024.MKV",
					ContentType: ct,
					Size:        4 * 1024 * 1024 * 1024,
					NumFiles:    1,
				}, nil
			},
		}
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: svc})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads/delete?type=kino&hash=m1")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, svc.deleteCalls, "GET must not perform deletion")

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Zero(t, doc.Find(`nav[aria-label="Основная навигация"]`).Length(), "nested screen must not render bottom nav")
		backHref, _ := doc.Find(`header a`).Attr("href")
		require.Equal(t, "/zamazka/downloads?type=kino", backHref)
		require.NotContains(t, doc.Find("header h1").Text(), "Dune.2024.MKV")
		require.Contains(t, rec.Body.String(), "Dune.2024.MKV")

		form := doc.Find(`form[method="post"]`)
		require.Equal(t, 1, form.Length())
		action, _ := form.Attr("action")
		require.Equal(t, "/zamazka/downloads/delete", action)
	})

	t.Run("POST delete succeeds with 303 PRG redirect", func(t *testing.T) {
		svc := &stubDownloadsService{}
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: svc})
		require.NoError(t, err)

		rec := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{
			"type": {"anime"},
			"hash": {"a1"},
		})
		require.Equal(t, http.StatusSeeOther, rec.Code)
		require.Equal(t, "/zamazka/downloads?type=anime", rec.Header().Get("Location"))
		require.Equal(t, []string{"anime:a1"}, svc.deleteCalls)
	})

	t.Run("active anime processing returns 409 without confirmation form", func(t *testing.T) {
		svc := &stubDownloadsService{
			candidateFn: func(_ context.Context, _ domain.DownloadCategory, _ string) (downloads.Item, error) {
				return downloads.Item{Hash: "a1", Name: "Frieren", ContentType: domain.CategoryAnime}, downloads.ErrAnimeProcessingActive
			},
			deleteFn: func(_ context.Context, _ domain.DownloadCategory, _ string) error {
				return downloads.ErrAnimeProcessingActive
			},
		}
		handler, err := NewHandler("/", Dependencies{Overview: sampleWelcomeInfo(), Downloads: svc})
		require.NoError(t, err)

		getRec := doWelcomeRequest(t, handler, http.MethodGet, "/downloads/delete?type=anime&hash=a1")
		require.Equal(t, http.StatusConflict, getRec.Code)
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(getRec.Body.String()))
		require.NoError(t, err)
		require.Zero(t, doc.Find("form").Length())
		require.Contains(t, getRec.Body.String(), "переупаковывается в фоне")

		postRec := doPostForm(t, handler, "/downloads/delete", url.Values{"type": {"anime"}, "hash": {"a1"}})
		require.Equal(t, http.StatusConflict, postRec.Code)
		require.Contains(t, postRec.Body.String(), "переупаковывается в фоне")
	})

	t.Run("POST delete qBittorrent error returns 502/503 with safe message", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			err      error
			wantCode int
		}{
			{name: "delete failed", err: downloads.ErrDeleteFailed, wantCode: http.StatusBadGateway},
			{name: "unavailable", err: downloads.ErrQBittorrentUnavailable, wantCode: http.StatusServiceUnavailable},
			{name: "not found", err: downloads.ErrDownloadNotFound, wantCode: http.StatusNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc := &stubDownloadsService{
					deleteFn: func(_ context.Context, _ domain.DownloadCategory, _ string) error {
						return fmt.Errorf("internal-raw-detail: %w", tc.err)
					},
				}
				handler, err := NewHandler("/", Dependencies{Overview: sampleWelcomeInfo(), Downloads: svc})
				require.NoError(t, err)

				rec := doPostForm(t, handler, "/downloads/delete", url.Values{"type": {"serial"}, "hash": {"s1"}})
				require.Equal(t, tc.wantCode, rec.Code)
				require.NotContains(t, rec.Body.String(), "internal-raw-detail")
			})
		}
	})

	t.Run("invalid params return 400", func(t *testing.T) {
		handler, err := NewHandler("/", Dependencies{Overview: sampleWelcomeInfo(), Downloads: &stubDownloadsService{}})
		require.NoError(t, err)

		require.Equal(t, http.StatusBadRequest, doWelcomeRequest(t, handler, http.MethodGet, "/downloads/delete?type=serial").Code)
		require.Equal(t, http.StatusBadRequest, doPostForm(t, handler, "/downloads/delete", url.Values{"type": {"bad"}, "hash": {"h1"}}).Code)
	})
}

func TestAnalysisAndAnimeRetryHandoff(t *testing.T) {
	t.Run("returns 501 nested page with back link when downstream handlers are nil", func(t *testing.T) {
		handler, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
		})
		require.NoError(t, err)

		recAnalysis := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/analysis?type=kino&hash=m42")
		require.Equal(t, http.StatusNotImplemented, recAnalysis.Code)
		require.Contains(t, recAnalysis.Body.String(), `href="/zamazka/downloads?type=kino"`)

		recRetry := doPostForm(t, handler, "/zamazka/anime/retry", url.Values{"hash": {"a99"}})
		require.Equal(t, http.StatusNotImplemented, recRetry.Code)
		require.Contains(t, recRetry.Body.String(), `href="/zamazka/downloads?type=anime"`)

		require.Equal(t, http.StatusBadRequest, doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/analysis?type=bad&hash=h1").Code)
		require.Equal(t, http.StatusBadRequest, doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/anime/retry").Code)
		require.Equal(t, http.StatusNotImplemented, doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/anime/retry?hash=a99").Code)
		require.Equal(t, http.StatusNotImplemented, doWelcomeRequest(t, handler, http.MethodHead, "/zamazka/anime/retry?hash=a99").Code)
	})

	t.Run("GET and HEAD on anime retry redirect 303 to anime downloads when service or handler is connected", func(t *testing.T) {
		var retryCalled bool
		svc := &stubAnimeProcessingService{}

		for _, tc := range []struct {
			name string
			deps Dependencies
		}{
			{
				name: "with AnimeProcessing service",
				deps: Dependencies{
					Overview:        sampleWelcomeInfo(),
					Downloads:       &stubDownloadsService{},
					AnimeProcessing: svc,
				},
			},
			{
				name: "with AnimeRetryHandler test interceptor",
				deps: Dependencies{
					Overview:  sampleWelcomeInfo(),
					Downloads: &stubDownloadsService{},
					AnimeRetryHandler: func(w http.ResponseWriter, _ *http.Request, _ string) {
						retryCalled = true
						w.WriteHeader(http.StatusAccepted)
					},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				retryCalled = false
				handler, err := NewHandler("/zamazka", tc.deps)
				require.NoError(t, err)

				for _, method := range []string{http.MethodGet, http.MethodHead} {
					rec := doWelcomeRequest(t, handler, method, "/zamazka/anime/retry?hash=a77")
					require.Equal(t, http.StatusSeeOther, rec.Code)
					require.Equal(t, "/zamazka/downloads?type=anime", rec.Header().Get("Location"))
					require.False(t, retryCalled)
				}

				// Empty hash still returns 400 even when service is connected.
				require.Equal(t, http.StatusBadRequest, doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/anime/retry").Code)
			})
		}
	})

	t.Run("invokes wired downstream handlers with parsed selection and hash", func(t *testing.T) {
		var gotSelection domain.DownloadSelection
		var gotRetryHash string

		handler, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			AnalysisHandler: func(w http.ResponseWriter, _ *http.Request, selection domain.DownloadSelection) {
				gotSelection = selection
				w.WriteHeader(http.StatusAccepted)
			},
			AnimeRetryHandler: func(w http.ResponseWriter, _ *http.Request, hash string) {
				gotRetryHash = hash
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		recAnalysis := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/analysis?type=serial&hash=s77")
		require.Equal(t, http.StatusAccepted, recAnalysis.Code)
		require.Equal(t, domain.DownloadSelection{ContentType: domain.CategorySerial, Hash: "s77"}, gotSelection)

		recRetry := doPostForm(t, handler, "/zamazka/anime/retry", url.Values{"hash": {"a77"}})
		require.Equal(t, http.StatusAccepted, recRetry.Code)
		require.Equal(t, "a77", gotRetryHash)
	})

	t.Run("AnimeRetryHandler takes priority over AnimeProcessing on POST", func(t *testing.T) {
		var gotRetryHash string
		var serviceCalled bool

		handler, err := NewHandler("/zamazka", Dependencies{
			Overview:  sampleWelcomeInfo(),
			Downloads: &stubDownloadsService{},
			AnimeProcessing: &stubAnimeProcessingService{
				retryFn: func(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
					serviceCalled = true
					return domain.AnimeProcessResult{}, nil
				},
			},
			AnimeRetryHandler: func(w http.ResponseWriter, _ *http.Request, hash string) {
				gotRetryHash = hash
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		rec := doPostForm(t, handler, "/zamazka/anime/retry", url.Values{"hash": {"a88"}})
		require.Equal(t, http.StatusAccepted, rec.Code)
		require.Equal(t, "a88", gotRetryHash)
		require.False(t, serviceCalled)
	})
}

func TestMutatingPostRoutesRejectCrossOriginRequests(t *testing.T) {
	downloadsSvc := &stubDownloadsService{}
	retryCalled := false
	applyCalled := false

	handler, err := NewHandler("/zamazka", Dependencies{
		Overview:      sampleWelcomeInfo(),
		Downloads:     downloadsSvc,
		MovieAnalysis: &fakeMovieAnalysisService{},
		AnimeRetryHandler: func(w http.ResponseWriter, _ *http.Request, _ string) {
			retryCalled = true
			w.WriteHeader(http.StatusAccepted)
		},
		MovieApplyHandler: func(w http.ResponseWriter, _ *http.Request, _ domain.MovieRenamePlan, _ bool) {
			applyCalled = true
			w.WriteHeader(http.StatusAccepted)
		},
	})
	require.NoError(t, err)

	cases := []struct {
		name   string
		path   string
		values url.Values
	}{
		{
			name:   "POST /downloads/delete",
			path:   "/zamazka/downloads/delete",
			values: url.Values{"type": {"kino"}, "hash": {"h1"}},
		},
		{
			name:   "POST /anime/retry",
			path:   "/zamazka/anime/retry",
			values: url.Values{"hash": {"a1"}},
		},
		{
			name:   "POST /analysis/apply",
			path:   "/zamazka/analysis/apply",
			values: url.Values{"type": {"kino"}, "hash": {"h1"}, "main_file": {"a.mkv"}, "target_name": {"A.mkv"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(tc.values.Encode()))
			req.Host = "127.0.0.1:20260"
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusForbidden, rec.Code)
		})
	}

	require.Empty(t, downloadsSvc.deleteCalls)
	require.False(t, retryCalled)
	require.False(t, applyCalled)
}

func TestDownloadDeleteDisplaysExternalArtifactsAndErrors(t *testing.T) {
	stub := &stubDownloadsService{
		candidateFn: func(_ context.Context, _ domain.DownloadCategory, _ string) (downloads.Item, error) {
			return downloads.Item{
				Hash:                        "a-fail",
				Name:                        "Failed Anime",
				ContentType:                 domain.CategoryAnime,
				Size:                        1024,
				NumFiles:                    2,
				ExternalArtifactNames:       []string{"Show - S01E01.mkv", "poster.jpg"},
				SkippedSharedArtifactsCount: 1,
			}, nil
		},
	}

	handler, err := NewHandler("/zamazka", Dependencies{
		Overview:  sampleWelcomeInfo(),
		Downloads: stub,
	})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads/delete?type=anime&hash=a-fail")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Show - S01E01.mkv")
	require.Contains(t, body, "poster.jpg")
	require.Contains(t, body, "внешние файлы незавершённой переупаковки")
	require.Contains(t, body, "занятые другими загрузками (1)")

	stub.deleteFn = func(_ context.Context, _ domain.DownloadCategory, _ string) error {
		return downloads.ErrExternalCleanupBlocked
	}
	recBlocked := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{"type": {"anime"}, "hash": {"a-fail"}})
	require.Equal(t, http.StatusConflict, recBlocked.Code)
	require.Contains(t, recBlocked.Body.String(), "нет прав доступа к внешним файлам")

	stub.deleteFn = func(_ context.Context, _ domain.DownloadCategory, _ string) error {
		return downloads.ErrExternalCleanupFailed
	}
	recFailed := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{"type": {"anime"}, "hash": {"a-fail"}})
	require.Equal(t, http.StatusInternalServerError, recFailed.Code)
	require.Contains(t, recFailed.Body.String(), "Торрент в qBittorrent и записи учёта сохранены")

	stub.deleteFn = func(_ context.Context, _ domain.DownloadCategory, _ string) error {
		return downloads.ErrDeleteOutcomeUnknown
	}
	recTimeout := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{"type": {"anime"}, "hash": {"a-fail"}})
	require.Equal(t, http.StatusGatewayTimeout, recTimeout.Code)
	require.Contains(t, recTimeout.Body.String(), "могла быть уже удалена")

	stub.deleteFn = func(_ context.Context, _ domain.DownloadCategory, _ string) error {
		return downloads.ErrHistoryCleanupFailed
	}
	recHistErr := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{"type": {"anime"}, "hash": {"a-fail"}})
	require.Equal(t, http.StatusInternalServerError, recHistErr.Code)
	require.Contains(t, recHistErr.Body.String(), "не удалось очистить локальную запись попытки")

	stub.listFn = func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
		return nil, errors.New("sqlite busy")
	}
	recListDB := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=anime")
	require.Equal(t, http.StatusInternalServerError, recListDB.Code)

	stub.listFn = func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
		return nil, downloads.ErrQBittorrentRejected
	}
	recListRej := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=anime")
	require.Equal(t, http.StatusOK, recListRej.Code)
	require.Contains(t, recListRej.Body.String(), "отклонил запрос списка загрузок")
}

type stubRedownloadService struct {
	evalFn    func(ctx context.Context, contentType domain.DownloadCategory, pending []redownload.TorrentDownload) (domain.RedownloadSectionResult, error)
	inspectFn func(ctx context.Context, contentType domain.DownloadCategory, hash string) (*domain.RedownloadEvaluation, error)
	applyFn   func(ctx context.Context, req *domain.RedownloadApplyRequest) (*domain.RedownloadApplyOutcome, error)
}

func (s *stubRedownloadService) EvaluateSection(
	ctx context.Context,
	contentType domain.DownloadCategory,
	pending []redownload.TorrentDownload,
) (domain.RedownloadSectionResult, error) {
	if s.evalFn != nil {
		return s.evalFn(ctx, contentType, pending)
	}
	return domain.RedownloadSectionResult{}, nil
}

func (s *stubRedownloadService) Inspect(
	ctx context.Context,
	contentType domain.DownloadCategory,
	hash string,
) (*domain.RedownloadEvaluation, error) {
	if s.inspectFn != nil {
		return s.inspectFn(ctx, contentType, hash)
	}
	return nil, domain.ErrRedownloadNotFound
}

func (s *stubRedownloadService) Apply(
	ctx context.Context,
	req *domain.RedownloadApplyRequest,
) (*domain.RedownloadApplyOutcome, error) {
	if s.applyFn != nil {
		return s.applyFn(ctx, req)
	}
	return nil, domain.ErrRedownloadNotFound
}

func TestDownloadsListRedownloadsSortFilterAnd409Delete(t *testing.T) {
	dlStub := &stubDownloadsService{
		listFn: func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
			return []downloads.Item{
				{Hash: "reg-new", Name: "Silo", Category: "sonarr", ContentType: domain.CategorySerial, AddedOn: 300, CanAnalyze: true, CanDelete: true},
				{Hash: "rd-pending", Name: "The Bear", Category: "sonarr", ContentType: domain.CategorySerial, AddedOn: 100, CanAnalyze: true, CanDelete: true},
			}, nil
		},
		candidateFn: func(_ context.Context, _ domain.DownloadCategory, _ string) (downloads.Item, error) {
			return downloads.Item{}, downloads.ErrDeleteCompletedForbidden
		},
		deleteFn: func(_ context.Context, _ domain.DownloadCategory, _ string) error {
			return downloads.ErrDeleteCompletedForbidden
		},
	}

	t.Run("hides adaptive filter when there are no redownloads", func(t *testing.T) {
		rdStub := &stubRedownloadService{}
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: dlStub, Redownload: rdStub})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=serial")
		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find("header .subtitle").Text(), "Сериалы · новые сверху")
		require.Zero(t, doc.Find(`nav[aria-label="Фильтр загрузок"]`).Length())
	})

	t.Run("merges target redownloads, sorts by AddedOn DESC, renders badges and filters", func(t *testing.T) {
		rdStub := &stubRedownloadService{
			evalFn: func(_ context.Context, _ domain.DownloadCategory, _ []redownload.TorrentDownload) (domain.RedownloadSectionResult, error) {
				return domain.RedownloadSectionResult{
					Badges: map[string]domain.RedownloadBadge{
						"rd-pending": {Status: domain.RedownloadStatusBlocked, BlockReason: domain.BlockLiveOldTorrent, SourceCategory: "sonarr", SummaryText: "Прежняя загрузка всё ещё в qBittorrent"},
					},
					TargetItems: []domain.TargetRedownloadItem{
						{
							Hash: "rd-target", Name: "Severance", Category: "series", AddedOn: 200, Size: 2048, NumFiles: 8, Progress: 1, State: "stoppedUP",
							Badge: domain.RedownloadBadge{Status: domain.RedownloadStatusReady, SourceCategory: "series", SummaryText: "Похоже на перезагрузку: «Severance»"},
						},
					},
				}, nil
			},
		}
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: dlStub, Redownload: rdStub})
		require.NoError(t, err)

		recAll := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=serial")
		require.Equal(t, http.StatusOK, recAll.Code)
		docAll, err := goquery.NewDocumentFromReader(recAll.Body)
		require.NoError(t, err)
		require.Equal(t, 3, docAll.Find("article").Length())
		require.Contains(t, docAll.Find("article").Eq(0).Find("h2").Text(), "Silo")
		require.Contains(t, docAll.Find("article").Eq(1).Find("h2").Text(), "Severance")
		require.Contains(t, docAll.Find("article").Eq(1).Text(), "Похоже на перезагрузку")
		require.Contains(t, docAll.Find("article").Eq(1).Text(), "из series")
		rdHref, _ := docAll.Find("article").Eq(1).Find(`a:contains("Перезагрузка")`).Attr("href")
		require.Equal(t, "/zamazka/redownload?hash=rd-target&type=serial", rdHref)
		require.Equal(t, 1, docAll.Find("article").Eq(1).Find(`a:contains("Удалить…")`).Length())
		require.Contains(t, docAll.Find("article").Eq(2).Text(), "Перезагрузка остановлена")
		require.Equal(t, 3, docAll.Find(`nav[aria-label="Фильтр загрузок"] a`).Length())

		recOnlyRD := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=serial&filter=redownload")
		require.Equal(t, http.StatusOK, recOnlyRD.Code)
		docRD, err := goquery.NewDocumentFromReader(recOnlyRD.Body)
		require.NoError(t, err)
		require.Equal(t, 2, docRD.Find("article").Length())

		recReg := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=serial&filter=regular")
		require.Equal(t, http.StatusOK, recReg.Code)
		docReg, err := goquery.NewDocumentFromReader(recReg.Body)
		require.NoError(t, err)
		require.Equal(t, 1, docReg.Find("article").Length())
		require.Contains(t, docReg.Find("article").Eq(0).Find("h2").Text(), "Silo")
	})

	t.Run("redownload evaluation failure keeps regular cards and shows warning", func(t *testing.T) {
		rdStub := &stubRedownloadService{
			evalFn: func(_ context.Context, _ domain.DownloadCategory, _ []redownload.TorrentDownload) (domain.RedownloadSectionResult, error) {
				return domain.RedownloadSectionResult{}, domain.ErrRedownloadQBUnavailable
			},
		}
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: dlStub, Redownload: rdStub})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=serial")
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		require.Contains(t, body, "Не удалось проверить перезагрузки")
		require.Contains(t, body, "Анализировать")
	})

	t.Run("delete completed history hash returns 409 Conflict with hint", func(t *testing.T) {
		handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: dlStub})
		require.NoError(t, err)

		recGet := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads/delete?type=serial&hash=done")
		require.Equal(t, http.StatusConflict, recGet.Code)
		require.Contains(t, recGet.Body.String(), "История")

		recPost := doPostForm(t, handler, "/zamazka/downloads/delete", url.Values{"type": {"serial"}, "hash": {"done"}})
		require.Equal(t, http.StatusConflict, recPost.Code)
		require.Contains(t, recPost.Body.String(), "История")
	})
}

func TestDownloadsRemuxProgressAndMetadataLabels(t *testing.T) {
	items := []downloads.Item{
		{
			Hash:                   "ani-prog",
			Name:                   "Kimetsu no Yaiba",
			ContentType:            domain.CategoryAnime,
			Size:                   1024,
			NumFiles:               0,
			Progress:               1,
			State:                  "stalledUP",
			AnimeStatus:            domain.StatusProcessing,
			RemuxCompletedEpisodes: 12,
			RemuxTotalEpisodes:     26,
		},
		{
			Hash:        "ani-no-total",
			Name:        "Unknown Plan Anime",
			ContentType: domain.CategoryAnime,
			Size:        2048,
			NumFiles:    8,
			Progress:    1,
			State:       "stalledUP",
			AnimeStatus: domain.StatusProcessing,
		},
	}
	dlStub := &stubDownloadsService{
		listFn: func(_ context.Context, _ domain.DownloadCategory) ([]downloads.Item, error) {
			return items, nil
		},
		candidateFn: func(_ context.Context, _ domain.DownloadCategory, hash string) (downloads.Item, error) {
			for i := range items {
				if items[i].Hash == hash {
					return items[i], nil
				}
			}
			return downloads.Item{}, downloads.ErrDownloadNotFound
		},
	}
	handler, err := NewHandler("/zamazka", Dependencies{Overview: sampleWelcomeInfo(), Downloads: dlStub})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads?type=anime")
	require.Equal(t, http.StatusOK, rec.Code)
	doc, err := goquery.NewDocumentFromReader(rec.Body)
	require.NoError(t, err)

	articles := doc.Find("article.box")
	require.Equal(t, 2, articles.Length())

	progCard := articles.Eq(0)
	progText := progCard.Text()
	require.Contains(t, progText, "Переупаковывается: 12 из 26")
	require.Contains(t, progText, "Скачано: 100%")
	require.NotContains(t, progText, "Прогресс:")
	require.NotContains(t, progText, "Файлов:")
	require.Zero(t, progCard.Find("a, button, form").Length())

	fallbackCard := articles.Eq(1)
	fallbackText := fallbackCard.Text()
	require.Contains(t, fallbackText, "Переупаковывается…")
	require.Contains(t, fallbackText, "Файлов: 8")
	require.Contains(t, fallbackText, "Скачано: 100%")
	require.NotContains(t, fallbackText, "Прогресс:")

	// Verify /downloads/delete hides Файлов: 0 and shows Файлов: 8.
	delZero := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads/delete?type=anime&hash=ani-prog")
	require.Equal(t, http.StatusOK, delZero.Code)
	require.NotContains(t, delZero.Body.String(), "Файлов:")

	delEight := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/downloads/delete?type=anime&hash=ani-no-total")
	require.Equal(t, http.StatusOK, delEight.Code)
	require.Contains(t, delEight.Body.String(), "Файлов: 8")
}
