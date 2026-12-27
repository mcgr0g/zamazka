package web

import (
	"bytes"
	"context"
	"errors"
	"html/template"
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
	"zamazka/internal/usecase/environment"
)

const (
	testLookupProvider = "openserp"
	testLookupEndpoint = "http://127.0.0.1:7000"
	testLookupLang     = "ru"
)

func renderWelcomeDoc(t *testing.T, basePrefix string, info *environment.Info, _ bool) (string, *goquery.Document) {
	t.Helper()
	tmpl, err := template.New("welcome.html").Parse(welcomeTemplateSource)
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, buildWelcomeViewData(basePrefix, info, false)))
	raw := buf.String()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(raw))
	require.NoError(t, err)
	return raw, doc
}

func sampleWelcomeInfo() environment.Info {
	return environment.Info{
		Version:               "v1.4.2",
		QBittorrentAddress:    "http://127.0.0.1:8080/qb",
		QBittorrentTLSIgnore:  false,
		SeriesCategories:      environment.CategoryPair{ForAnalysis: "tv-pending", AfterEnrichment: "tv-enriched"},
		MovieCategories:       environment.CategoryPair{ForAnalysis: "movies-pending", AfterEnrichment: "movies-enriched"},
		AnimeCategories:       environment.CategoryPair{ForAnalysis: "anime-pending", AfterEnrichment: "anime-enriched"},
		AnimeStrategy:         domain.StrategyFlatRename,
		AnimeRemuxTag:         "zamazano",
		RedownloadStrategy:    domain.RedownloadManual,
		ExternalLookupEnabled: false,
		ConnectionStatus:      environment.ConnectionConnected,
	}
}

type noopDownloadsService struct{}

func (noopDownloadsService) List(context.Context, domain.DownloadCategory) ([]downloads.Item, error) {
	return []downloads.Item{}, nil
}

func (noopDownloadsService) GetDeleteCandidate(context.Context, domain.DownloadCategory, string) (downloads.Item, error) {
	return downloads.Item{}, downloads.ErrDownloadNotFound
}

func (noopDownloadsService) Delete(context.Context, domain.DownloadCategory, string) error {
	return downloads.ErrDownloadNotFound
}

func TestWelcomeTemplateRendersAllSettingsAndReadOnlyMarkers(t *testing.T) {
	info := sampleWelcomeInfo()
	raw, doc := renderWelcomeDoc(t, "/zamazka", &info, false)

	href, ok := doc.Find(`link[rel="stylesheet"]`).Attr("href")
	require.True(t, ok)
	require.Equal(t, "/zamazka/static/bulma.min.css", href)
	require.Zero(t, doc.Find("form, input, textarea, select, button, script").Length())
	doc.Find("[href], [src]").Each(func(_ int, s *goquery.Selection) {
		for _, attr := range []string{"href", "src"} {
			if val, exists := s.Attr(attr); exists {
				require.False(t, strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://") || strings.HasPrefix(val, "//"), "external resource %q", val)
			}
		}
	})

	for _, want := range []string{
		"v1.4.2", "http://127.0.0.1:8080/qb",
		"Игнорировать ошибки проверки сертификата qBittorrent", "Нет", "подтверждён при запуске",
		"Для анализа", "После обогащения",
		"Сериалы", "tv-pending", "tv-enriched",
		"Фильмы", "movies-pending", "movies-enriched",
		"Аниме", "anime-pending", "anime-enriched",
		"flat-rename", "zamazano",
		"ручной выбор (manual)", "Выключен",
	} {
		require.Contains(t, raw, want)
	}
	require.NotContains(t, raw, "Целевой каталог")
	require.NotContains(t, raw, "К загрузкам")
	for _, forbidden := range []string{"идея на будущее", "запись доступна", "сохранение доступно", "запись возможна"} {
		require.NotContains(t, strings.ToLower(raw), forbidden)
	}
}

func TestWelcomeTemplateNavigationWhenDownloadsAttached(t *testing.T) {
	info := sampleWelcomeInfo()

	for _, tc := range []struct {
		name             string
		basePath         string
		overviewPath     string
		wantOverviewHref string
		wantDownloads    string
	}{
		{
			name:             "root",
			basePath:         "/",
			overviewPath:     "/",
			wantOverviewHref: "/",
			wantDownloads:    "/downloads",
		},
		{
			name:             "prefixed",
			basePath:         "/zamazka",
			overviewPath:     "/zamazka/",
			wantOverviewHref: "/zamazka/",
			wantDownloads:    "/zamazka/downloads",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := NewHandler(tc.basePath, Dependencies{
				Overview:  info,
				Downloads: noopDownloadsService{},
			})
			require.NoError(t, err)

			rec := doWelcomeRequest(t, handler, http.MethodGet, tc.overviewPath)
			require.Equal(t, http.StatusOK, rec.Code)

			doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
			require.NoError(t, err)
			// Обзор остаётся read-only: навигация через ссылки <a>, без форм, кнопок и скриптов.
			require.Zero(t, doc.Find("form, input, textarea, select, button, script").Length())

			cta := doc.Find(`a[href="` + tc.wantDownloads + `"]`)
			require.GreaterOrEqual(t, cta.Length(), 2, "expected CTA button and bottom nav link to downloads")
			require.Contains(t, rec.Body.String(), "К загрузкам")

			navLinks := doc.Find(`nav[aria-label="Основная навигация"] a`)
			require.Equal(t, 2, navLinks.Length())
			ovHref, _ := navLinks.Eq(0).Attr("href")
			dlHref, _ := navLinks.Eq(1).Attr("href")
			require.Equal(t, tc.wantOverviewHref, ovHref)
			require.Equal(t, tc.wantDownloads, dlHref)
		})
	}
}

func TestWelcomeTemplateTLSRemuxEmptyCategoryAndRootPrefix(t *testing.T) {
	info := sampleWelcomeInfo()
	info.QBittorrentTLSIgnore = true
	info.AnimeStrategy = domain.StrategyRemux
	info.AnimeRemuxTag = "custom-remux-tag"
	info.RedownloadStrategy = domain.RedownloadAuto
	info.ExternalLookupEnabled = true
	info.ExternalLookupProvider = testLookupProvider
	info.ExternalLookupEndpoint = testLookupEndpoint
	info.MovieCategories.AfterEnrichment = ""

	raw, doc := renderWelcomeDoc(t, "", &info, false)
	href, _ := doc.Find(`link[rel="stylesheet"]`).Attr("href")
	require.Equal(t, "/static/bulma.min.css", href)
	for _, want := range []string{
		"Да", "переупаковка (remux)", "custom-remux-tag",
		"автоматическое применение (auto)", "Настроен", testLookupProvider, testLookupEndpoint,
		emptyValueLabel,
	} {
		require.Contains(t, raw, want)
	}
	require.Equal(t, 1, strings.Count(raw, "movies-pending"))
}

func TestWelcomeTemplateRedownloadSchedule(t *testing.T) {
	t.Run("manual hides schedule row", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.RedownloadStrategy = domain.RedownloadManual
		info.RedownloadScanMin = 5

		raw, _ := renderWelcomeDoc(t, "", &info, false)
		require.NotContains(t, raw, "Проверка по расписанию")
	})

	t.Run("auto displays schedule interval", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.RedownloadStrategy = domain.RedownloadAuto
		info.RedownloadScanMin = 10

		raw, _ := renderWelcomeDoc(t, "", &info, false)
		require.Contains(t, raw, "Проверка по расписанию")
		require.Contains(t, raw, "каждые 10 мин")
	})
}

func TestWelcomeTemplateConnectionStatesAndConfigWriteFailure(t *testing.T) {
	t.Run("failed connection shows reason and keeps settings", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionFailed
		info.ConnectionFailure = "qBittorrent network connection failed"

		raw, _ := renderWelcomeDoc(t, "/", &info, false)
		require.Contains(t, raw, "не выполнен")
		require.Contains(t, raw, "qBittorrent network connection failed")
		require.Contains(t, raw, "http://127.0.0.1:8080/qb")
		require.Contains(t, raw, "tv-pending")
		require.NotContains(t, raw, "подтверждён при запуске")
	})

	t.Run("unknown connection never claims success", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionUnknown

		raw, doc := renderWelcomeDoc(t, "/", &info, false)
		require.Contains(t, raw, "исход неизвестен")
		require.NotContains(t, raw, "подтверждён")
		require.Zero(t, doc.Find(".notification.is-success").Length())
	})

	t.Run("config write failure shows separate warning", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConfigWriteFailure = "config directory is read-only"

		_, doc := renderWelcomeDoc(t, "/", &info, false)
		warn := doc.Find(`.notification.is-warning[role="alert"]`).Text()
		require.Contains(t, warn, "Предупреждение о записи конфигурации:")
		require.Contains(t, warn, "config directory is read-only")
	})
}

func TestWelcomeTemplateEscapesUntrustedStrings(t *testing.T) {
	xss := `<script>alert("xss")</script>`
	escaped := `&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;`

	info := sampleWelcomeInfo()
	info.Version = xss
	info.QBittorrentAddress = xss
	info.SeriesCategories.ForAnalysis = xss
	info.AnimeRemuxTag = xss
	info.ExternalLookupEnabled = true
	info.ExternalLookupProvider = xss
	info.ExternalLookupEndpoint = xss
	info.ExternalLookupLanguage = xss
	info.ConnectionStatus = environment.ConnectionFailed
	info.ConnectionFailure = xss
	info.ConfigWriteFailure = xss

	raw, doc := renderWelcomeDoc(t, "/", &info, false)
	require.NotContains(t, raw, xss)
	require.Zero(t, doc.Find("script").Length())
	require.Equal(t, 9, strings.Count(raw, escaped))
}

func TestNewHandlerBasePathValidation(t *testing.T) {
	info := sampleWelcomeInfo()
	for _, base := range []string{"", "/", "/zamazka", "/zamazka/", "/apps/zamazka", "/apps/zamazka/"} {
		_, err := NewHandler(base, Dependencies{Overview: info})
		require.NoError(t, err, "basePath=%q", base)
	}
	for _, base := range []string{
		"zamazka", "//", "/zamazka//", "/./zamazka", "/zamazka/..",
		"/a//b", "/a%2fb", "/a%2eb", `/a\b`, "/a?x=1", "/a#frag", "/a;matrix=1", "/ a", "/a ",
		"/app{", "/app/{$}", "/{id}", "/{app}", "/app}", "/app*", `/app"`, "/app<", "/app>", "/приложение",
	} {
		_, err := NewHandler(base, Dependencies{Overview: info})
		require.Error(t, err, "basePath=%q", base)
	}
}

func doWelcomeRequest(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func assertHTMLSecurityHeaders(t *testing.T, headers http.Header) {
	t.Helper()
	require.Equal(t, "nosniff", headers.Get("X-Content-Type-Options"))
	require.Equal(t, contentSecurityPolicy, headers.Get("Content-Security-Policy"))
	require.Equal(t, "DENY", headers.Get("X-Frame-Options"))
	require.Equal(t, "same-origin", headers.Get("Referrer-Policy"))
	require.Equal(t, "no-store", headers.Get("Cache-Control"))
}

func assertWelcomeOverviewAndCSS(t *testing.T, handler http.Handler, overviewPath, cssPath string) {
	t.Helper()
	getPage := doWelcomeRequest(t, handler, http.MethodGet, overviewPath)
	require.Equal(t, http.StatusOK, getPage.Code)
	require.True(t, strings.HasPrefix(getPage.Header().Get("Content-Type"), "text/html"))
	assertHTMLSecurityHeaders(t, getPage.Header())
	require.Contains(t, getPage.Body.String(), `href="`+cssPath+`"`)

	headPage := doWelcomeRequest(t, handler, http.MethodHead, overviewPath)
	require.Equal(t, http.StatusOK, headPage.Code)
	assertHTMLSecurityHeaders(t, headPage.Header())
	require.Empty(t, headPage.Header().Get("Content-Length"))
	require.Empty(t, headPage.Body.Bytes())

	getCSS := doWelcomeRequest(t, handler, http.MethodGet, cssPath)
	require.Equal(t, http.StatusOK, getCSS.Code)
	require.True(t, strings.HasPrefix(getCSS.Header().Get("Content-Type"), "text/css"))
	require.Equal(t, "nosniff", getCSS.Header().Get("X-Content-Type-Options"))
	require.Equal(t, bulmaETag, getCSS.Header().Get("ETag"))
	require.Equal(t, cssCacheControl, getCSS.Header().Get("Cache-Control"))
	require.Equal(t, bulmaCSS, getCSS.Body.Bytes())

	headCSS := doWelcomeRequest(t, handler, http.MethodHead, cssPath)
	require.Equal(t, http.StatusOK, headCSS.Code)
	require.Equal(t, bulmaETag, headCSS.Header().Get("ETag"))
	require.Equal(t, cssCacheControl, headCSS.Header().Get("Cache-Control"))
	require.Empty(t, headCSS.Body.Bytes())

	for _, tc := range []struct {
		name        string
		method      string
		ifNoneMatch string
		wantStatus  int
		wantBody    bool
	}{
		{name: "exact ETag", method: http.MethodGet, ifNoneMatch: bulmaETag, wantStatus: http.StatusNotModified},
		{name: "weak ETag", method: http.MethodGet, ifNoneMatch: "W/" + bulmaETag, wantStatus: http.StatusNotModified},
		{name: "ETag list", method: http.MethodGet, ifNoneMatch: `"other", W/` + bulmaETag, wantStatus: http.StatusNotModified},
		{name: "wildcard", method: http.MethodGet, ifNoneMatch: "*", wantStatus: http.StatusNotModified},
		{name: "HEAD exact ETag", method: http.MethodHead, ifNoneMatch: bulmaETag, wantStatus: http.StatusNotModified},
		{name: "mismatch ETag", method: http.MethodGet, ifNoneMatch: `"other"`, wantStatus: http.StatusOK, wantBody: true},
	} {
		t.Run("css conditional "+tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, cssPath, http.NoBody)
			req.Header.Set("If-None-Match", tc.ifNoneMatch)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, bulmaETag, rec.Header().Get("ETag"))
			require.Equal(t, cssCacheControl, rec.Header().Get("Cache-Control"))
			if tc.wantBody {
				require.Equal(t, bulmaCSS, rec.Body.Bytes())
			} else {
				require.Empty(t, rec.Body.Bytes())
			}
		})
	}
}

func TestWelcomeHandlerRoutes(t *testing.T) {
	info := sampleWelcomeInfo()

	root, err := NewHandler("/", Dependencies{Overview: info})
	require.NoError(t, err)
	assertWelcomeOverviewAndCSS(t, root, "/", "/static/bulma.min.css")

	prefixed, err := NewHandler("/zamazka/", Dependencies{Overview: info})
	require.NoError(t, err)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		redir := doWelcomeRequest(t, prefixed, method, "/zamazka")
		require.Equal(t, http.StatusFound, redir.Code)
		require.Equal(t, "/zamazka/", redir.Header().Get("Location"))
		if method == http.MethodHead {
			require.Empty(t, redir.Body.Bytes())
		}
	}
	assertWelcomeOverviewAndCSS(t, prefixed, "/zamazka/", "/zamazka/static/bulma.min.css")
}

func TestWelcomeHandlerNotFoundAndMethodNotAllowed(t *testing.T) {
	info := sampleWelcomeInfo()

	root, err := NewHandler("", Dependencies{Overview: info})
	require.NoError(t, err)
	for _, path := range []string{"/unknown", "/static/", "/static/BULMA-LICENSE", "/templates/", "/templates/welcome.html"} {
		require.Equal(t, http.StatusNotFound, doWelcomeRequest(t, root, http.MethodGet, path).Code, path)
	}
	for _, path := range []string{"/", "/static/bulma.min.css"} {
		require.Equal(t, http.StatusMethodNotAllowed, doWelcomeRequest(t, root, http.MethodPost, path).Code, path)
	}

	prefixed, err := NewHandler("/zamazka", Dependencies{Overview: info})
	require.NoError(t, err)
	for _, path := range []string{
		"/", "/static/bulma.min.css", "/zamazka/unknown", "/zamazka/static/",
		"/zamazka/static/BULMA-LICENSE", "/zamazka/static/bulma.min.css/",
		"/zamazka/templates/", "/zamazka/templates/welcome.html",
	} {
		require.Equal(t, http.StatusNotFound, doWelcomeRequest(t, prefixed, http.MethodGet, path).Code, path)
	}
	for _, path := range []string{"/zamazka", "/zamazka/", "/zamazka/static/bulma.min.css"} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			require.Equal(t, http.StatusMethodNotAllowed, doWelcomeRequest(t, prefixed, method, path).Code, "%s %s", method, path)
		}
	}
}

func TestWelcomeHandlerRenderErrorReturns500WithoutPartialHTMLOrRawDetails(t *testing.T) {
	brokenTmpl, err := template.New("broken").Funcs(template.FuncMap{
		"failRender": func() (string, error) { return "", errors.New("secret internal render boom") },
	}).Parse(`<html>partial-before{{failRender}}after</html>`)
	require.NoError(t, err)

	var logBuf bytes.Buffer
	info := sampleWelcomeInfo()
	handler, err := newHandler("/zamazka", &Dependencies{
		Overview: info,
		Logger:   slog.New(slog.NewJSONHandler(&logBuf, nil)),
	}, &pageTemplates{welcome: brokenTmpl})
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), "partial-before")
	require.NotContains(t, rec.Body.String(), "secret internal render boom")
	require.Contains(t, logBuf.String(), "secret internal render boom")
}

type stubCategoryPathsReader struct {
	fn    func(ctx context.Context) (map[string]string, error)
	calls int
}

func (s *stubCategoryPathsReader) GetCategorySavePaths(ctx context.Context) (map[string]string, error) {
	s.calls++
	if s.fn != nil {
		return s.fn(ctx)
	}
	return nil, nil
}

func TestWelcomeCategoryPathsDiagnostics(t *testing.T) {
	t.Run("shows live paths, highlights only target errors, refreshes without restart", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.SeriesCategories = environment.CategoryPair{ForAnalysis: "tv-pending", AfterEnrichment: "tv-ready"}
		info.MovieCategories = environment.CategoryPair{ForAnalysis: "movie-pending", AfterEnrichment: "movie-ready"}
		info.AnimeCategories = environment.CategoryPair{ForAnalysis: "ani-same", AfterEnrichment: "ani-same"}

		current := map[string]string{
			"tv-ready": "/media/tv",
			"ani-same": "",
		}
		reader := &stubCategoryPathsReader{
			fn: func(context.Context) (map[string]string, error) {
				out := make(map[string]string, len(current))
				for k, v := range current {
					out[k] = v
				}
				return out, nil
			},
		}

		h, err := NewHandler("/zamazka", Dependencies{
			Overview:      info,
			CategoryPaths: reader,
		})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, reader.calls)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		body := doc.Text()
		require.Contains(t, body, "/media/tv")
		require.Contains(t, body, "категория не найдена")
		require.Contains(t, body, "путь не задан")
		require.Contains(t, body, "категории «Для анализа» и «После обогащения» совпадают")
		require.Equal(t, 2, doc.Find(".cat-cell-error").Length(), "only movie-ready (missing) and ani-same (empty target path) must be highlighted")

		// Update paths in qBittorrent and refresh overview without restarting handler.
		current["movie-ready"] = "/media/movies"
		current["ani-same"] = "/media/anime"
		rec2 := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, rec2.Code)
		require.Equal(t, 2, reader.calls)
		doc2, err := goquery.NewDocumentFromReader(rec2.Body)
		require.NoError(t, err)
		require.Equal(t, 0, doc2.Find(".cat-cell-error").Length())
		require.Contains(t, doc2.Text(), "/media/movies")
		require.Contains(t, doc2.Text(), "/media/anime")
	})

	t.Run("HEAD and failed startup skip reader; reader error shows neutral unknown without red borders", func(t *testing.T) {
		failedInfo := sampleWelcomeInfo()
		failedInfo.ConnectionStatus = environment.ConnectionFailed
		failedInfo.ConnectionFailure = "connection refused"
		readerFailed := &stubCategoryPathsReader{}
		hFailed, err := NewHandler("/zamazka", Dependencies{
			Overview:      failedInfo,
			CategoryPaths: readerFailed,
		})
		require.NoError(t, err)
		recFailed := doWelcomeRequest(t, hFailed, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, recFailed.Code)
		require.Zero(t, readerFailed.calls)
		docFailed, err := goquery.NewDocumentFromReader(recFailed.Body)
		require.NoError(t, err)
		require.Contains(t, docFailed.Text(), "не получено")
		require.Zero(t, docFailed.Find(".cat-cell-error").Length())

		connectedInfo := sampleWelcomeInfo()
		readerErr := &stubCategoryPathsReader{
			fn: func(context.Context) (map[string]string, error) {
				return nil, errors.New("timeout")
			},
		}
		hErr, err := NewHandler("/zamazka", Dependencies{
			Overview:      connectedInfo,
			CategoryPaths: readerErr,
		})
		require.NoError(t, err)

		recHead := doWelcomeRequest(t, hErr, http.MethodHead, "/zamazka/")
		require.Equal(t, http.StatusOK, recHead.Code)
		require.Empty(t, recHead.Header().Get("Content-Length"))
		require.Zero(t, readerErr.calls)

		recErr := doWelcomeRequest(t, hErr, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, recErr.Code)
		require.Equal(t, 1, readerErr.calls)
		docErr, err := goquery.NewDocumentFromReader(recErr.Body)
		require.NoError(t, err)
		require.Contains(t, docErr.Text(), "не получено")
		require.Zero(t, docErr.Find(".cat-cell-error").Length())
	})

	t.Run("empty category name highlights only target category", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.SeriesCategories = environment.CategoryPair{ForAnalysis: "", AfterEnrichment: ""}
		info.MovieCategories = environment.CategoryPair{ForAnalysis: "mp", AfterEnrichment: "mr"}
		info.AnimeCategories = environment.CategoryPair{ForAnalysis: "ap", AfterEnrichment: "ar"}
		reader := &stubCategoryPathsReader{
			fn: func(context.Context) (map[string]string, error) {
				return map[string]string{"mr": "/m", "ar": "/a"}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{
			Overview:      info,
			CategoryPaths: reader,
		})
		require.NoError(t, err)
		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(".cat-cell-error").Length())
		require.NotContains(t, doc.Text(), "категории «Для анализа» и «После обогащения» совпадают")
	})
}

func TestWelcomeWhitespaceOnlyValuesUseFallbacks(t *testing.T) {
	require.Equal(t, "fallback", nonEmptyOr("   \t\n  ", "fallback"))
	require.Equal(t, "value", nonEmptyOr("  value  ", "fallback"))

	info := environment.Info{
		Version:                "   ",
		QBittorrentAddress:     "\t\n",
		AnimeStrategy:          domain.AnimeStrategy("  "),
		AnimeRemuxTag:          "   ",
		RedownloadStrategy:     domain.RedownloadStrategy("\t"),
		ExternalLookupEnabled:  true,
		ExternalLookupProvider: "   \t  ",
		ExternalLookupEndpoint: "  ",
		ConnectionStatus:       environment.ConnectionFailed,
		ConnectionFailure:      "   ",
	}

	data := buildWelcomeViewData("/zamazka", &info, false)
	require.Equal(t, emptyValueLabel, data.Version)
	require.Equal(t, environment.UnavailableAddressText, data.QBittorrentAddress)
	require.Equal(t, emptyValueLabel, data.AnimeStrategy)
	require.Equal(t, emptyValueLabel, data.AnimeRemuxTag)
	require.Equal(t, emptyValueLabel, data.RedownloadStrategy)
	require.False(t, data.HasExternalLookupProvider)
	require.Empty(t, data.ExternalLookupProvider)
	require.False(t, data.HasExternalLookupEndpoint)
	require.Equal(t, environment.UnavailableAddressText, data.ExternalLookupEndpoint)
	require.False(t, data.HasExternalLookupLanguage)
	require.Empty(t, data.ExternalLookupLanguage)
	require.Equal(t, "Причина не указана", data.ConnectionFailure)
}

type stubExternalLookupService struct {
	state       domain.ExternalLookupConfigState
	healthFn    func(ctx context.Context) domain.ExternalLookupHealthResult
	healthCalls int
}

func (s *stubExternalLookupService) ConfigState() domain.ExternalLookupConfigState {
	return s.state
}

func (s *stubExternalLookupService) CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult {
	s.healthCalls++
	if s.healthFn != nil {
		return s.healthFn(ctx)
	}
	return domain.ExternalLookupHealthResult{}
}

func (*stubExternalLookupService) LookupForAnalysis(context.Context, *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
	return nil, errors.New("unexpected LookupForAnalysis call")
}

func (*stubExternalLookupService) LookupForPostAction(context.Context, *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error) {
	return nil, errors.New("unexpected LookupForPostAction call")
}

func TestWelcomeExternalLookupStatuses(t *testing.T) {
	t.Run("disabled shows config hint without check button", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ExternalLookupStatus = domain.ExternalLookupDisabled
		info.ExternalLookupEnabled = false
		svc := &stubExternalLookupService{}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, ExternalLookup: svc})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Zero(t, svc.healthCalls)
		body := rec.Body.String()
		require.Contains(t, body, "Выключен")
		require.Contains(t, body, "EXT_LOOKUP_*")
		require.NotContains(t, body, "Проверить")
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
		require.NoError(t, err)
		require.Zero(t, doc.Find("form, button").Length())
	})

	t.Run("misconfigured shows safe reason for all six codes without check button", func(t *testing.T) {
		cases := []struct {
			reason domain.ExternalLookupMisconfigReason
			want   string
		}{
			{domain.ExternalLookupMisconfigMissingProvider, "Не указан провайдер внешнего поиска"},
			{domain.ExternalLookupMisconfigUnknownProvider, "неподдерживаемый провайдер внешнего поиска"},
			{domain.ExternalLookupMisconfigMissingEndpoint, "Не указан адрес сервиса внешнего поиска"},
			{domain.ExternalLookupMisconfigInvalidEndpoint, "Некорректный адрес сервиса внешнего поиска"},
			{domain.ExternalLookupMisconfigMissingTimeout, "Не указан таймаут внешнего поиска"},
			{domain.ExternalLookupMisconfigInvalidTimeout, "Некорректный таймаут внешнего поиска"},
			{domain.ExternalLookupMisconfigReason("other_code"), "неполны или некорректны"},
		}
		for _, tc := range cases {
			t.Run(string(tc.reason), func(t *testing.T) {
				info := sampleWelcomeInfo()
				info.ExternalLookupStatus = domain.ExternalLookupMisconfigured
				info.ExternalLookupMisconfigReason = tc.reason
				info.ExternalLookupEndpoint = "http://secret-user:secret-pass@example.com"
				svc := &stubExternalLookupService{}
				h, err := NewHandler("/zamazka", Dependencies{Overview: info, ExternalLookup: svc})
				require.NoError(t, err)

				rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
				require.Equal(t, http.StatusOK, rec.Code)
				require.Zero(t, svc.healthCalls)
				body := rec.Body.String()
				require.Contains(t, body, "Недонастроен")
				require.Contains(t, body, tc.want)
				require.NotContains(t, body, "secret-pass")
				require.NotContains(t, body, "Проверить")
			})
		}
	})

	t.Run("ready shows provider endpoint optional language and check button without auto-check", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ExternalLookupStatus = domain.ExternalLookupReady
		info.ExternalLookupEnabled = true
		info.ExternalLookupProvider = testLookupProvider
		info.ExternalLookupEndpoint = testLookupEndpoint
		info.ExternalLookupLanguage = testLookupLang
		svc := &stubExternalLookupService{}
		h, err := NewHandler("/zamazka", Dependencies{Overview: info, ExternalLookup: svc})
		require.NoError(t, err)

		rec := doWelcomeRequest(t, h, http.MethodGet, "/zamazka/")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Zero(t, svc.healthCalls)
		body := rec.Body.String()
		require.Contains(t, body, "Настроен")
		require.Contains(t, body, testLookupProvider)
		require.Contains(t, body, testLookupEndpoint)
		require.Contains(t, body, "Язык:")
		require.Contains(t, body, testLookupLang)
		require.Contains(t, body, "Проверить")
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
		require.NoError(t, err)
		action, ok := doc.Find("form").Attr("action")
		require.True(t, ok)
		require.Equal(t, "/zamazka/external-lookup/check", action)

		// Without language, provider, or endpoint, empty rows are omitted.
		infoNoLang := sampleWelcomeInfo()
		infoNoLang.ExternalLookupStatus = domain.ExternalLookupReady
		infoNoLang.ExternalLookupEnabled = true
		infoNoLang.ExternalLookupProvider = ""
		infoNoLang.ExternalLookupEndpoint = "   "
		infoNoLang.ExternalLookupLanguage = ""
		hNoLang, err := NewHandler("/", Dependencies{Overview: infoNoLang, ExternalLookup: svc})
		require.NoError(t, err)
		recNoLang := doWelcomeRequest(t, hNoLang, http.MethodGet, "/")
		require.Equal(t, http.StatusOK, recNoLang.Code)
		require.Zero(t, svc.healthCalls)
		bodyNoLang := recNoLang.Body.String()
		require.NotContains(t, bodyNoLang, "Провайдер:")
		require.NotContains(t, bodyNoLang, "Адрес:")
		require.NotContains(t, bodyNoLang, "Язык:")
		require.Contains(t, bodyNoLang, `action="/external-lookup/check"`)
	})
}

func TestWelcomeExternalLookupHealthCheck(t *testing.T) {
	readyInfo := func() environment.Info {
		info := sampleWelcomeInfo()
		info.ExternalLookupStatus = domain.ExternalLookupReady
		info.ExternalLookupEnabled = true
		info.ExternalLookupProvider = testLookupProvider
		info.ExternalLookupEndpoint = testLookupEndpoint
		info.ExternalLookupLanguage = testLookupLang
		return info
	}

	t.Run("available healthy", func(t *testing.T) {
		svc := &stubExternalLookupService{
			healthFn: func(context.Context) domain.ExternalLookupHealthResult {
				return domain.ExternalLookupHealthResult{
					Available:    true,
					ReadyEngines: []string{"google", "duck"},
				}
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: svc})
		require.NoError(t, err)
		rec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, svc.healthCalls)
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		banner := doc.Find(".notification.is-success.is-light")
		require.Equal(t, 2, banner.Length())
		require.Contains(t, rec.Body.String(), "Доступен")
		require.Contains(t, rec.Body.String(), "Готовые движки: google, duck")
	})

	t.Run("available degraded", func(t *testing.T) {
		svc := &stubExternalLookupService{
			healthFn: func(context.Context) domain.ExternalLookupHealthResult {
				return domain.ExternalLookupHealthResult{
					Available:          true,
					Degraded:           true,
					ReadyEngines:       []string{"duck"},
					UnavailableEngines: []string{"google", "yandex"},
				}
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: svc})
		require.NoError(t, err)
		rec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, svc.healthCalls)
		body := rec.Body.String()
		require.Contains(t, body, "Доступен частично")
		require.Contains(t, body, "Готовые движки: duck")
		require.Contains(t, body, "Недоступные движки: google, yandex")
	})

	t.Run("unavailable error variants never leak raw details", func(t *testing.T) {
		secretErr := "top-secret-token-leaked-in-error"
		cases := []struct {
			name string
			res  domain.ExternalLookupHealthResult
			want string
		}{
			{
				name: "timeout",
				res: domain.ExternalLookupHealthResult{
					Available:          false,
					UnavailableEngines: []string{"google"},
					Err:                errors.Join(domain.ErrExternalLookupTimeout, errors.New(secretErr)),
				},
				want: "Истекло время ожидания ответа сервиса внешнего поиска",
			},
			{
				name: "bad response",
				res: domain.ExternalLookupHealthResult{
					Available: false,
					Err:       errors.Join(domain.ErrExternalLookupBadResponse, errors.New(secretErr)),
				},
				want: "некорректный ответ",
			},
			{
				name: "default unavailable",
				res: domain.ExternalLookupHealthResult{
					Available:          false,
					UnavailableEngines: []string{"bing"},
					Err:                errors.Join(domain.ErrExternalLookupUnavailable, errors.New(secretErr)),
				},
				want: "Не удалось подключиться к сервису внешнего поиска",
			},
			{
				name: "disabled",
				res: domain.ExternalLookupHealthResult{
					Available: false,
					Err:       domain.ErrExternalLookupDisabled,
				},
				want: "Внешний поиск выключен в конфигурации",
			},
			{
				name: "misconfigured",
				res: domain.ExternalLookupHealthResult{
					Available: false,
					ConfigState: domain.ExternalLookupConfigState{
						Status:          domain.ExternalLookupMisconfigured,
						MisconfigReason: domain.ExternalLookupMisconfigMissingEndpoint,
					},
					Err: domain.ErrExternalLookupMisconfigured,
				},
				want: "Не указан адрес сервиса внешнего поиска",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc := &stubExternalLookupService{
					healthFn: func(context.Context) domain.ExternalLookupHealthResult { return tc.res },
				}
				h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: svc})
				require.NoError(t, err)
				rec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
				require.Equal(t, http.StatusOK, rec.Code)
				body := rec.Body.String()
				require.Contains(t, body, "Недоступен")
				require.Contains(t, body, tc.want)
				require.NotContains(t, body, secretErr)
				if len(tc.res.UnavailableEngines) > 0 {
					require.Contains(t, body, "Недоступные движки: "+strings.Join(tc.res.UnavailableEngines, ", "))
				}
			})
		}
	})

	t.Run("nil service renders safe warning without panic", func(t *testing.T) {
		h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: nil})
		require.NoError(t, err)
		rec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "Проверка недоступна")
	})

	t.Run("escapes untrusted engine names", func(t *testing.T) {
		xss := `<script>alert("eng")</script>`
		escaped := `&lt;script&gt;alert(&#34;eng&#34;)&lt;/script&gt;`
		svc := &stubExternalLookupService{
			healthFn: func(context.Context) domain.ExternalLookupHealthResult {
				return domain.ExternalLookupHealthResult{
					Available:          true,
					Degraded:           true,
					ReadyEngines:       []string{xss},
					UnavailableEngines: []string{xss},
				}
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: svc})
		require.NoError(t, err)
		rec := doPostForm(t, h, "/zamazka/external-lookup/check", url.Values{})
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		require.NotContains(t, body, xss)
		require.Equal(t, 2, strings.Count(body, escaped))
	})

	t.Run("rejects cross-origin POST with 403", func(t *testing.T) {
		svc := &stubExternalLookupService{}
		h, err := NewHandler("/zamazka", Dependencies{Overview: readyInfo(), ExternalLookup: svc})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/external-lookup/check", strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Zero(t, svc.healthCalls)
	})
}
