package web

import (
	"bytes"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/environment"
)

func renderWelcomeDoc(t *testing.T, basePrefix string, info *environment.Info) (string, *goquery.Document) {
	t.Helper()
	page, err := newWelcomePage()
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, page.render(&buf, basePrefix, info))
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

func TestWelcomeTemplateRendersAllSettingsAndReadOnlyMarkers(t *testing.T) {
	info := sampleWelcomeInfo()
	raw, doc := renderWelcomeDoc(t, "/zamazka", &info)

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
	for _, forbidden := range []string{"идея на будущее", "запись доступна", "сохранение доступно", "запись возможна"} {
		require.NotContains(t, strings.ToLower(raw), forbidden)
	}
}

func TestWelcomeTemplateTLSRemuxEmptyCategoryAndRootPrefix(t *testing.T) {
	info := sampleWelcomeInfo()
	info.QBittorrentTLSIgnore = true
	info.AnimeStrategy = domain.StrategyRemux
	info.AnimeRemuxTag = "custom-remux-tag"
	info.RedownloadStrategy = domain.RedownloadAuto
	info.ExternalLookupEnabled = true
	info.ExternalLookupProvider = "openserp"
	info.ExternalLookupEndpoint = "http://127.0.0.1:7000"
	info.MovieCategories.AfterEnrichment = ""

	raw, doc := renderWelcomeDoc(t, "", &info)
	href, _ := doc.Find(`link[rel="stylesheet"]`).Attr("href")
	require.Equal(t, "/static/bulma.min.css", href)
	for _, want := range []string{
		"Да", "переупаковка (remux)", "custom-remux-tag",
		"автоматическое применение (auto)", "Включён", "openserp", "http://127.0.0.1:7000",
		emptyValueLabel,
	} {
		require.Contains(t, raw, want)
	}
	require.Equal(t, 1, strings.Count(raw, "movies-pending"))
}

func TestWelcomeTemplateConnectionStatesAndConfigWriteFailure(t *testing.T) {
	t.Run("failed connection shows reason and keeps settings", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionFailed
		info.ConnectionFailure = "qBittorrent network connection failed"

		raw, _ := renderWelcomeDoc(t, "/", &info)
		require.Contains(t, raw, "не выполнен")
		require.Contains(t, raw, "qBittorrent network connection failed")
		require.Contains(t, raw, "http://127.0.0.1:8080/qb")
		require.Contains(t, raw, "tv-pending")
		require.NotContains(t, raw, "подтверждён при запуске")
	})

	t.Run("unknown connection never claims success", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionUnknown

		raw, doc := renderWelcomeDoc(t, "/", &info)
		require.Contains(t, raw, "исход неизвестен")
		require.NotContains(t, raw, "подтверждён")
		require.Zero(t, doc.Find(".notification.is-success").Length())
	})

	t.Run("config write failure shows separate warning", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConfigWriteFailure = "config directory is read-only"

		_, doc := renderWelcomeDoc(t, "/", &info)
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
	info.ConnectionStatus = environment.ConnectionFailed
	info.ConnectionFailure = xss
	info.ConfigWriteFailure = xss

	raw, doc := renderWelcomeDoc(t, "/", &info)
	require.NotContains(t, raw, xss)
	require.Zero(t, doc.Find("script").Length())
	require.Equal(t, 8, strings.Count(raw, escaped))
}

func TestNewWelcomeHandlerBasePathValidation(t *testing.T) {
	info := sampleWelcomeInfo()
	for _, base := range []string{"", "/", "/zamazka", "/zamazka/", "/apps/zamazka", "/apps/zamazka/"} {
		_, err := NewWelcomeHandler(base, info)
		require.NoError(t, err, "basePath=%q", base)
	}
	for _, base := range []string{
		"zamazka", "//", "/zamazka//", "/./zamazka", "/zamazka/..",
		"/a//b", "/a%2fb", "/a%2eb", `/a\b`, "/a?x=1", "/a#frag", "/a;matrix=1", "/ a", "/a ",
	} {
		_, err := NewWelcomeHandler(base, info)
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

func assertWelcomeOverviewAndCSS(t *testing.T, handler http.Handler, overviewPath, cssPath string) {
	t.Helper()
	getPage := doWelcomeRequest(t, handler, http.MethodGet, overviewPath)
	require.Equal(t, http.StatusOK, getPage.Code)
	require.True(t, strings.HasPrefix(getPage.Header().Get("Content-Type"), "text/html"))
	require.Contains(t, getPage.Body.String(), `href="`+cssPath+`"`)

	headPage := doWelcomeRequest(t, handler, http.MethodHead, overviewPath)
	require.Equal(t, http.StatusOK, headPage.Code)
	require.Empty(t, headPage.Body.Bytes())

	getCSS := doWelcomeRequest(t, handler, http.MethodGet, cssPath)
	require.Equal(t, http.StatusOK, getCSS.Code)
	require.True(t, strings.HasPrefix(getCSS.Header().Get("Content-Type"), "text/css"))
	require.Equal(t, bulmaCSS, getCSS.Body.Bytes())

	headCSS := doWelcomeRequest(t, handler, http.MethodHead, cssPath)
	require.Equal(t, http.StatusOK, headCSS.Code)
	require.Empty(t, headCSS.Body.Bytes())
}

func TestWelcomeHandlerRoutes(t *testing.T) {
	info := sampleWelcomeInfo()

	root, err := NewWelcomeHandler("/", info)
	require.NoError(t, err)
	assertWelcomeOverviewAndCSS(t, root, "/", "/static/bulma.min.css")

	prefixed, err := NewWelcomeHandler("/zamazka/", info)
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

	root, err := NewWelcomeHandler("", info)
	require.NoError(t, err)
	for _, path := range []string{"/unknown", "/static/", "/static/BULMA-LICENSE", "/templates/", "/templates/welcome.html"} {
		require.Equal(t, http.StatusNotFound, doWelcomeRequest(t, root, http.MethodGet, path).Code, path)
	}
	for _, path := range []string{"/", "/static/bulma.min.css"} {
		require.Equal(t, http.StatusMethodNotAllowed, doWelcomeRequest(t, root, http.MethodPost, path).Code, path)
	}

	prefixed, err := NewWelcomeHandler("/zamazka", info)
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
	handler, err := newWelcomeHandler("/zamazka", &info, &welcomePage{tmpl: brokenTmpl}, slog.New(slog.NewJSONHandler(&logBuf, nil)))
	require.NoError(t, err)

	rec := doWelcomeRequest(t, handler, http.MethodGet, "/zamazka/")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), "partial-before")
	require.NotContains(t, rec.Body.String(), "secret internal render boom")
	require.Contains(t, logBuf.String(), "secret internal render boom")
}
