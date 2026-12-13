package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type downloadsBrowserDOM struct {
	Title             string `json:"title"`
	BodyText          string `json:"bodyText"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	BoxPaddingTop     string `json:"boxPaddingTop"`
}

// TestDownloadsBuiltBinaryBrowserSmoke verifies task 4.2: the compiled zamazka
// binary serves Overview -> Downloads navigation under a non-empty base path,
// switches Serial/Movie/Anime tabs against a local qBittorrent stub, filters
// remux-tagged anime, applies embedded Bulma CSS, and makes zero external requests.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestDownloadsBuiltBinaryBrowserSmoke$' -count=1 -v
func TestDownloadsBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	binPath := buildWelcomeTestBinary(t, e2eAppVersion)

	qbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case e2eQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case "/api/v2/torrents/info":
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("category") {
			case "e2e-series-pending":
				_, _ = io.WriteString(w, `[{"hash":"s1","name":"Severance.S02.1080p","category":"e2e-series-pending","save_path":"/dl/s1","size":2147483648,"num_files":10,"state":"uploading","progress":1,"tags":""}]`)
			case "e2e-movies-pending":
				_, _ = io.WriteString(w, `[]`)
			case "e2e-anime-pending":
				_, _ = io.WriteString(w, `[
					{"hash":"a-done","name":"Hidden.Already.Remuxed","category":"e2e-anime-pending","save_path":"/dl/a0","size":1024,"num_files":12,"state":"uploading","progress":1,"tags":"subs, zamazano"},
					{"hash":"a-ready","name":"Frieren.S01.BDRip","category":"e2e-anime-pending","save_path":"/dl/a1","size":1073741824,"num_files":28,"state":"uploading","progress":1,"tags":""}
				]`)
			default:
				_, _ = io.WriteString(w, `[]`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbStub.Close()

	cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyRemux, "")
	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	browserCtx, closeBrowser := newIsolatedBrowserContext(t)
	var (
		netMu    sync.Mutex
		requests []string
	)
	require.NoError(t, chromedp.Listen(browserCtx, func(ev any) {
		reqEv, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || reqEv.Request == nil || reqEv.Request.URL == "about:blank" {
			return
		}
		netMu.Lock()
		requests = append(requests, reqEv.Request.Method+" "+reqEv.Request.URL)
		netMu.Unlock()
	}))

	actionCtx, actionCancel := context.WithTimeout(browserCtx, browserTestTimeout)
	defer actionCancel()

	_, err := chromedp.Call(actionCtx, network.Enable, network.EnableParams{})
	require.NoError(t, err)

	baseURL := fmt.Sprintf("http://%s:%d%s", webListenHost, cfg.port, e2eBasePath)
	expectedCSS := baseURL + "/static/bulma.min.css"

	readDOM := func() downloadsBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[downloadsBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const box = document.querySelector(".box");
			const boxStyle = box ? getComputedStyle(box) : null;
			return {
				title: document.title,
				bodyText: document.body?.innerText || "",
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
				boxPaddingTop: boxStyle ? boxStyle.paddingTop : ""
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	// 1. Открываем «Обзор» и переходим по кнопке «К загрузкам».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))

	serialSnap := readDOM()
	require.Contains(t, serialSnap.Title, "Сериалы")
	require.Contains(t, serialSnap.BodyText, "Severance.S02.1080p")
	require.Equal(t, 1, serialSnap.StylesheetCount)
	require.Equal(t, expectedCSS, serialSnap.StylesheetHref)
	require.Positive(t, serialSnap.StylesheetRuleLen)
	require.NotEqual(t, "0px", serialSnap.BoxPaddingTop)

	// 2. Переключаемся на «Фильмы» (пустой список).
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	moviesSnap := readDOM()
	require.Contains(t, moviesSnap.Title, "Фильмы")
	require.Contains(t, moviesSnap.BodyText, "В категории нет загрузок")

	// 3. Переключаемся на «Аниме» (видим обычную загрузку, скрыта помеченная zamazano).
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=anime"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	animeSnap := readDOM()
	require.Contains(t, animeSnap.Title, "Аниме")
	require.Contains(t, animeSnap.BodyText, "Frieren.S01.BDRip")
	require.NotContains(t, animeSnap.BodyText, "Hidden.Already.Remuxed")

	require.NoError(t, closeBrowser())

	netMu.Lock()
	captured := append([]string(nil), requests...)
	netMu.Unlock()
	assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, captured)

	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)
}
