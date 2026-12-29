package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	DownloadsNavCount int    `json:"downloadsNavCount"`
	HistoryNavCount   int    `json:"historyNavCount"`
	BackHref          string `json:"backHref"`
	BackText          string `json:"backText"`
}

// TestDownloadsBuiltBinaryBrowserSmoke verifies task 5: the compiled zamazka
// binary separates failed startup login (Overview-Only 503 mode until restart)
// from post-startup qBittorrent disconnect (full navigation kept, Downloads
// reports a network error while History stays accessible), filters remux-tagged
// anime, applies embedded Bulma CSS, and makes zero external requests.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestDownloadsBuiltBinaryBrowserSmoke$' -count=1 -v
func TestDownloadsBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	binPath := buildWelcomeTestBinary(t, e2eAppVersion)

	t.Run("connected navigation and post-startup disconnect keep full UI", func(t *testing.T) {
		qbStub := newDownloadsBrowserQBStub()
		qbClosed := false
		defer func() {
			if !qbClosed {
				qbStub.Close()
			}
		}()

		cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyRemux)
		proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

		closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, browserTestTimeout)
		defer cancelActions()

		baseURL := fmt.Sprintf("http://%s:%d%s", webListenHost, cfg.port, e2eBasePath)
		expectedCSS := baseURL + "/static/bulma.min.css"

		// 1. Открываем «Обзор» и переходим по кнопке «К загрузкам».
		require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))

		serialSnap := readDownloadsBrowserDOM(t, actionCtx)
		require.Contains(t, serialSnap.Title, "Сериалы")
		require.Contains(t, serialSnap.BodyText, "Severance.S02.1080p")
		require.Equal(t, 1, serialSnap.StylesheetCount)
		require.Equal(t, expectedCSS, serialSnap.StylesheetHref)
		require.Positive(t, serialSnap.StylesheetRuleLen)
		require.NotEqual(t, "0px", serialSnap.BoxPaddingTop)

		// 2. Переключаемся на «Фильмы» (пустой список).
		require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=kino"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/downloads?type=kino"][aria-current="page"]`)))
		moviesSnap := readDownloadsBrowserDOM(t, actionCtx)
		require.Contains(t, moviesSnap.Title, "Фильмы")
		require.Contains(t, moviesSnap.BodyText, "В категории нет загрузок")

		// 3. Переключаемся на «Аниме» (видим обычную загрузку, скрыта помеченная zamazano).
		require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=anime"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/downloads?type=anime"][aria-current="page"]`)))
		animeSnap := readDownloadsBrowserDOM(t, actionCtx)
		require.Contains(t, animeSnap.Title, "Аниме")
		require.Contains(t, animeSnap.BodyText, "Frieren.S01.BDRip")
		require.NotContains(t, animeSnap.BodyText, "Hidden.Already.Remuxed")

		// 4. Обрыв связи с qBittorrent после успешного старта: «Загрузки» показывают ошибку сети, а «История» остаётся доступной.
		qbStub.Close()
		qbClosed = true

		require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=kino"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/downloads?type=kino"][aria-current="page"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[role="alert"]`)))
		disconnectSnap := readDownloadsBrowserDOM(t, actionCtx)
		require.Contains(t, disconnectSnap.BodyText, "Не удалось подключиться к qBittorrent")
		require.NotContains(t, disconnectSnap.BodyText, "Только Обзор")
		require.Equal(t, 1, disconnectSnap.HistoryNavCount)

		require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/history"]`)))
		require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`main.app-shell-history`)))
		historySnap := readDownloadsBrowserDOM(t, actionCtx)
		require.Contains(t, historySnap.Title, "История")

		require.NoError(t, closeBrowser())
		assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, captured())
		stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)
	})

	t.Run("failed startup login enforces Overview-Only mode until restart", func(t *testing.T) {
		var allowLogin atomic.Bool
		var logins, unexpected atomic.Int32
		qbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case e2eQBLoginPath:
				logins.Add(1)
				if !allowLogin.Load() {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "raw-denied-secret")
					return
				}
				http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
				_, _ = io.WriteString(w, "Ok.")
			case e2eQBCategoriesPath:
				if !allowLogin.Load() {
					unexpected.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{}`)
			case testTorrentsInfoPath:
				if !allowLogin.Load() {
					unexpected.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("category") == "e2e-series-pending" {
					_, _ = io.WriteString(w, `[{"hash":"s1","name":"Severance.S02.1080p","category":"e2e-series-pending","save_path":"/dl/s1","size":2147483648,"num_files":10,"state":"uploading","progress":1,"tags":""}]`)
					return
				}
				_, _ = io.WriteString(w, `[]`)
			default:
				unexpected.Add(1)
				http.NotFound(w, r)
			}
		}))
		defer qbStub.Close()

		cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyRemux)
		proc1 := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		waitForE2ELog(t, cfg.logPath, proc1, `"msg":"application ready"`)

		closeBrowser1, actionCtx1, cancelActions1, captured1 := startCapturedBrowser(t, browserTestTimeout)
		defer cancelActions1()

		baseURL := fmt.Sprintf("http://%s:%d%s", webListenHost, cfg.port, e2eBasePath)
		expectedCSS := baseURL + "/static/bulma.min.css"

		// «Обзор» при неудачном входе скрывает переходы в «Загрузки» и «История».
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.Navigate(baseURL)))
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.WaitReady("main.section")))
		ovSnap := readDownloadsBrowserDOM(t, actionCtx1)
		require.Contains(t, ovSnap.BodyText, "не выполнен")
		require.Contains(t, ovSnap.BodyText, "перезапуск")
		require.NotContains(t, ovSnap.BodyText, "raw-denied-secret")
		require.Zero(t, ovSnap.DownloadsNavCount)
		require.Zero(t, ovSnap.HistoryNavCount)

		// Прямой переход в «Загрузки» отдаёт 503 «Только Обзор» со ссылкой возврата на «Обзор».
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.Navigate(baseURL+"/downloads")))
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.WaitReady("main.section")))
		dlBlockedSnap := readDownloadsBrowserDOM(t, actionCtx1)
		require.Contains(t, dlBlockedSnap.BodyText, "Только Обзор")
		require.Equal(t, e2eBasePath+"/", dlBlockedSnap.BackHref)
		require.Equal(t, "Вернуться к обзору", dlBlockedSnap.BackText)
		require.NotContains(t, dlBlockedSnap.BodyText, "Вернуться к загрузкам")
		require.Equal(t, expectedCSS, dlBlockedSnap.StylesheetHref)
		require.Positive(t, dlBlockedSnap.StylesheetRuleLen)

		// Клик по кнопке возвращает на «Обзор».
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.Click(`a.button.is-fullwidth[href="`+e2eBasePath+`/"]`)))
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.WaitReady(`[aria-labelledby="diagnostics-heading"]`)))

		// Прямой переход в «История» также отдаёт 503 «Только Обзор».
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.Navigate(baseURL+"/history")))
		require.NoError(t, chromedp.Do(actionCtx1, chromedp.WaitReady("main.section")))
		histBlockedSnap := readDownloadsBrowserDOM(t, actionCtx1)
		require.Contains(t, histBlockedSnap.BodyText, "Только Обзор")
		require.Equal(t, "Вернуться к обзору", histBlockedSnap.BackText)

		require.NoError(t, closeBrowser1())
		assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, captured1())
		require.Equal(t, int32(1), logins.Load())
		require.Zero(t, unexpected.Load())

		stopE2EBinaryAndVerifyClosed(t, proc1, cfg.port)

		// После восстановления связи и перезапуска бинарника очищаем лог (открывается с O_APPEND),
		// чтобы waitForE2ELog дождался именно старта второго процесса.
		require.NoError(t, os.Remove(cfg.logPath))
		allowLogin.Store(true)
		proc2 := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
		waitForE2ELog(t, cfg.logPath, proc2, `"msg":"application ready"`)

		closeBrowser2, actionCtx2, cancelActions2, captured2 := startCapturedBrowser(t, browserTestTimeout)
		defer cancelActions2()

		require.NoError(t, chromedp.Do(actionCtx2, chromedp.Navigate(baseURL)))
		require.NoError(t, chromedp.Do(actionCtx2, chromedp.WaitReady("main.section")))
		ovRestored := readDownloadsBrowserDOM(t, actionCtx2)
		require.Contains(t, ovRestored.BodyText, "подтверждён при запуске")
		require.Equal(t, 2, ovRestored.DownloadsNavCount) // CTA «К загрузкам» и нижняя навигация
		require.Equal(t, 1, ovRestored.HistoryNavCount)

		require.NoError(t, chromedp.Do(actionCtx2, chromedp.Click(`a[href="`+e2eBasePath+`/downloads"]`)))
		require.NoError(t, chromedp.Do(actionCtx2, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))
		dlRestored := readDownloadsBrowserDOM(t, actionCtx2)
		require.Contains(t, dlRestored.BodyText, "Severance.S02.1080p")

		require.NoError(t, closeBrowser2())
		assertOnlyPrefixLoopbackRequests(t, cfg.port, e2eBasePath, captured2())
		require.Equal(t, int32(2), logins.Load())
		require.Zero(t, unexpected.Load())

		stopE2EBinaryAndVerifyClosed(t, proc2, cfg.port)
	})
}

func newDownloadsBrowserQBStub() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case e2eQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case e2eQBCategoriesPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		case testTorrentsInfoPath:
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
}

func startCapturedBrowser(t *testing.T, timeout time.Duration) (
	closeBrowser func() error,
	actionCtx context.Context,
	cancelActions context.CancelFunc,
	captured func() []string,
) {
	t.Helper()
	browserCtx, closeBrowser := newIsolatedBrowserContext(t)
	var (
		netMu    sync.Mutex
		requests []string
	)
	require.NoError(t, chromedp.Listen(browserCtx, func(ev any) {
		reqEv, ok := ev.(*network.EventRequestWillBeSent)
		if !ok || reqEv.Request == nil || reqEv.Request.URL == aboutBlankURL {
			return
		}
		netMu.Lock()
		requests = append(requests, reqEv.Request.Method+" "+reqEv.Request.URL)
		netMu.Unlock()
	}))

	actionCtx, cancelActions = context.WithTimeout(browserCtx, timeout)
	_, err := chromedp.Call(actionCtx, network.Enable, network.EnableParams{})
	require.NoError(t, err)

	captured = func() []string {
		netMu.Lock()
		defer netMu.Unlock()
		return append([]string(nil), requests...)
	}
	return closeBrowser, actionCtx, cancelActions, captured
}

func readDownloadsBrowserDOM(t *testing.T, actionCtx context.Context) downloadsBrowserDOM {
	t.Helper()
	snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[downloadsBrowserDOM](`(() => {
		const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
		const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
		const box = document.querySelector(".box");
		const boxStyle = box ? getComputedStyle(box) : null;
		const backLink = document.querySelector('main.section a.button.is-fullwidth');
		return {
			title: document.title,
			bodyText: document.body?.innerText || "",
			stylesheetCount: linkSheets.length,
			stylesheetHref: sheet?.href || "",
			stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
			boxPaddingTop: boxStyle ? boxStyle.paddingTop : "",
			downloadsNavCount: document.querySelectorAll('a[href$="/downloads"]').length,
			historyNavCount: document.querySelectorAll('a[href$="/history"]').length,
			backHref: backLink ? (backLink.getAttribute("href") || "") : "",
			backText: backLink ? (backLink.textContent || "").trim() : ""
		};
	})()`))
	require.NoError(t, evalErr)
	return snap
}
