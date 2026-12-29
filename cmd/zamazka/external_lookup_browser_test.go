package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
)

const (
	extLookupBrowserAppVersion = "v9.8.7-ext-lookup-browser"
	extLookupBrowserAnimeHash  = "elanimehash1"
	extLookupBrowserAnimeName  = "Tsuihou Sareta Cheat"
	extLookupBrowserLongTitle  = "Изгнанный читер-чародей наслаждается беззаботной второй жизнью: Я могу накладывать «очки усиления» не только на оружие, но и на что угодно, в любой момент отменяя эффект по собственной воле, а с теми, кто остался, всё нормально?"
)

type extLookupBrowserDOM struct {
	Pathname          string `json:"pathname"`
	BodyText          string `json:"bodyText"`
	ScriptCount       int    `json:"scriptCount"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	RadioCount        int    `json:"radioCount"`
	FirstRadioTitle   string `json:"firstRadioTitle"`
	TextOverflow      string `json:"textOverflow"`
	WhiteSpace        string `json:"whiteSpace"`
	TitleValue        string `json:"titleValue"`
	SeasonValue       string `json:"seasonValue"`
}

// TestExternalLookupBuiltBinaryBrowserSmoke verifies task 5.2 of external-lookup:
// the compiled zamazka binary runs with a fake OpenSERP httptest.Server and fake
// qBittorrent httptest.Server under a non-empty base_path in an isolated browser:
// Overview (no auto /health) -> "Проверить" (Доступен: google, duck) ->
// Anime analysis GET (no auto /mega/search) -> set season=2 ->
// "Найти во внешнем поиске" -> selection screen with full 230-char title without
// ellipsis/nowrap, radio buttons, and "Искали по" -> "Подставить выбранное" ->
// returns to analysis with title substituted and season=2 preserved, zero mutations
// in qBittorrent/SQLite, and zero external browser requests.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestExternalLookupBuiltBinaryBrowserSmoke$' -count=1 -v
func TestExternalLookupBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	var healthCalls, searchCalls, qbMutations atomic.Int32
	openSERP := newFakeOpenSERPBrowserServer(t, &healthCalls, &searchCalls)
	saveDir := t.TempDir()
	qb := newExtLookupBrowserQBStub(t, saveDir, &qbMutations)

	binPath := buildWelcomeTestBinary(t, extLookupBrowserAppVersion)
	cfg := writeE2EConfigFixture(t, qb.URL, false, domain.StrategyFlatRename)
	enableExternalLookupInConfig(t, cfg.configPath, openSERP.URL)
	disableOrphanScheduleInConfig(t, cfg.configPath)

	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, applyBrowserTimeout)
	defer cancelActions()

	origin := fmt.Sprintf("http://%s:%d", webListenHost, cfg.port)
	baseURL := origin + e2eBasePath
	expectedCSS := baseURL + "/static/bulma.min.css"
	checkPath := e2eBasePath + "/external-lookup/check"
	lookupPath := e2eBasePath + "/analysis/lookup"
	analysisURL := baseURL + "/analysis?hash=" + extLookupBrowserAnimeHash + "&type=anime"

	readDOM := func() extLookupBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[extLookupBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const firstTitle = document.querySelector('.lookup-radio-title');
			const firstStyle = firstTitle ? getComputedStyle(firstTitle) : null;
			const titleInput = document.querySelector('#anime-title');
			const seasonInput = document.querySelector('#anime-season');
			return {
				pathname: document.location.pathname,
				bodyText: document.body?.innerText || "",
				scriptCount: document.querySelectorAll("script").length,
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
				radioCount: document.querySelectorAll('.lookup-radio-card input[type="radio"]').length,
				firstRadioTitle: firstTitle ? (firstTitle.textContent || "").trim() : "",
				textOverflow: firstStyle ? firstStyle.textOverflow : "",
				whiteSpace: firstStyle ? firstStyle.whiteSpace : "",
				titleValue: titleInput ? titleInput.value : "",
				seasonValue: seasonInput ? seasonInput.value : ""
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	assertStyles := func(snap *extLookupBrowserDOM) {
		t.Helper()
		require.Zero(t, snap.ScriptCount)
		require.Equal(t, 1, snap.StylesheetCount)
		require.Equal(t, expectedCSS, snap.StylesheetHref)
		require.Positive(t, snap.StylesheetRuleLen)
	}

	// 1. «Обзор» без автопроверки OpenSERP -> ручная проверка «Проверить».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`form[action="`+checkPath+`"]`)))
	ovSnap := readDOM()
	assertStyles(&ovSnap)
	require.Contains(t, ovSnap.BodyText, "Настроен")
	require.Contains(t, ovSnap.BodyText, "openserp:mega")
	require.Zero(t, healthCalls.Load())
	require.Zero(t, searchCalls.Load())

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+checkPath+`"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[role="status"]`)))
	checkedSnap := readDOM()
	assertStyles(&checkedSnap)
	require.Contains(t, checkedSnap.BodyText, "Доступен")
	require.Contains(t, checkedSnap.BodyText, "google, duck")
	require.Equal(t, int32(1), healthCalls.Load())

	// 2. Открытие анализа аниме (без автозапроса к OpenSERP).
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(analysisURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`#anime-season`)))
	anSnap := readDOM()
	assertStyles(&anSnap)
	require.Zero(t, searchCalls.Load())

	// 3. Правка сезона -> запуск внешнего поиска -> проверка длинного названия без обрезки.
	_, err := chromedp.Run(actionCtx, chromedp.Evaluate[string](`(() => {
		const season = document.querySelector('#anime-season');
		season.value = "2";
		return season.value;
	})()`))
	require.NoError(t, err)

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[formaction="`+lookupPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`.lookup-radio-card`)))
	elSnap := readDOM()
	assertStyles(&elSnap)
	require.Equal(t, lookupPath, elSnap.Pathname)
	require.Equal(t, int32(1), searchCalls.Load())
	require.Equal(t, 2, elSnap.RadioCount)
	require.Equal(t, extLookupBrowserLongTitle, elSnap.FirstRadioTitle)
	require.NotEqual(t, "ellipsis", elSnap.TextOverflow)
	require.NotEqual(t, "nowrap", elSnap.WhiteSpace)
	require.Contains(t, elSnap.BodyText, "Искали по")
	require.Contains(t, elSnap.BodyText, extLookupBrowserAnimeName)

	// 4. Подтверждение выбора -> возврат на анализ с подставленным названием и сохранённым сезоном.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+e2eBasePath+`/analysis"] button.is-primary[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`#anime-title`)))
	backSnap := readDOM()
	assertStyles(&backSnap)
	require.Equal(t, e2eBasePath+"/analysis", backSnap.Pathname)
	require.Equal(t, extLookupBrowserLongTitle, backSnap.TitleValue)
	require.Equal(t, "2", backSnap.SeasonValue)
	require.Zero(t, qbMutations.Load())

	require.NoError(t, closeBrowser())
	assertExtLookupBrowserNetworkRequests(t, cfg.port, checkPath, lookupPath, captured())
	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)

	// 5. История в SQLite осталась нетронутой.
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(cfg.dataDir, discardLogger)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, discardLogger)
	completed, err := repo.ListCompleted(t.Context(), domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, completed)
}

func newFakeOpenSERPBrowserServer(t *testing.T, healthCalls, searchCalls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			healthCalls.Add(1)
			_, _ = io.WriteString(w, `{"status":"healthy","uptime":"2m","engines":[{"name":"google","initialized":true,"status":"ready"},{"name":"duck","initialized":true,"status":"ready"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/mega/search":
			searchCalls.Add(1)
			payload := map[string]any{
				"results": []map[string]any{
					{
						"rank":    1,
						"type":    "organic",
						"title":   extLookupBrowserLongTitle,
						"snippet": "Аниме-сериал 2026 года, полное описание на shikimori.",
						"domain":  "shikimori.one",
						"url":     "https://shikimori.one/animes/1",
					},
					{
						"rank":    2,
						"type":    "organic",
						"title":   "Tsuihou Sareta Cheat Fuyo Majutsushi",
						"snippet": "Альтернативное название.",
						"domain":  "myanimelist.net",
						"url":     "https://myanimelist.net/anime/1",
					},
				},
			}
			_ = json.NewEncoder(w).Encode(payload)
		default:
			t.Errorf("unexpected OpenSERP request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newExtLookupBrowserQBStub(t *testing.T, saveDir string, mutations *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == e2eQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"e2e-series-pending":{"name":"e2e-series-pending","savePath":%q},
				"e2e-series-enriched":{"name":"e2e-series-enriched","savePath":%q},
				"e2e-movies-pending":{"name":"e2e-movies-pending","savePath":%q},
				"e2e-movies-enriched":{"name":"e2e-movies-enriched","savePath":%q},
				"e2e-anime-pending":{"name":"e2e-anime-pending","savePath":%q},
				"e2e-anime-enriched":{"name":"e2e-anime-enriched","savePath":%q}
			}`, saveDir, saveDir, saveDir, saveDir, saveDir, saveDir)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"hash":%q,"name":%q,"category":"e2e-anime-pending","save_path":%q,"size":2000,"progress":1,"state":"uploading"}]`,
				extLookupBrowserAnimeHash, extLookupBrowserAnimeName, saveDir)
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsFilesPath && r.URL.Query().Get("hash") == extLookupBrowserAnimeHash:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[
				{"name":"[RG] Tsuihou Sareta Cheat - 01 [1080p].mkv","size":1000},
				{"name":"[RG] Tsuihou Sareta Cheat - 02 [1080p].mkv","size":1000}
			]`)
		case r.Method == http.MethodPost:
			mutations.Add(1)
			t.Errorf("unexpected qBittorrent mutation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func enableExternalLookupInConfig(t *testing.T, configPath, endpoint string) {
	t.Helper()
	//nolint:gosec // G304: test edits temporary config.toml inside t.TempDir()
	raw, err := os.ReadFile(configPath)
	require.NoError(t, err)
	content := string(raw)
	oldBlock := "[external_lookup]\nenabled = false\nprovider = \"\"\nendpoint = \"\"\ntimeout = \"25s\"\nlanguage = \"\"\napi_key = \"\""
	newBlock := fmt.Sprintf("[external_lookup]\nenabled = true\nprovider = \"openserp:mega\"\nendpoint = %q\ntimeout = \"25s\"\nlanguage = \"ru\"\napi_key = \"\"", endpoint)
	require.Contains(t, content, oldBlock)
	content = strings.Replace(content, oldBlock, newBlock, 1)
	//nolint:gosec // G703: test writes temporary config.toml inside t.TempDir()
	require.NoError(t, os.WriteFile(configPath, []byte(content), 0o600))
}

func assertExtLookupBrowserNetworkRequests(t *testing.T, port int, checkPath, lookupPath string, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + e2eBasePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+origin+checkPath)
	require.Contains(t, requests, "POST "+origin+lookupPath)
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}
