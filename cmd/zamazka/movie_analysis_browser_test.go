package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type movieAnalysisBrowserDOM struct {
	StateText string `json:"stateText"`
	BodyText  string `json:"bodyText"`
	BackHref  string `json:"backHref"`
}

// TestMovieAnalysisNavigationBrowserSmoke проверяет переход «Загрузки -> Анализ фильма»
// в собранном бинарнике под настроенным подпутём в изолированном браузере.
//
// Запуск:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestMovieAnalysisNavigationBrowserSmoke$' -count=1 -v
func TestMovieAnalysisNavigationBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	qbStub := newMovieAnalysisQBStub(t)
	defer qbStub.Close()

	binPath := buildWelcomeTestBinary(t, e2eAppVersion)
	cfg := writeE2EConfigFixture(t, qbStub.URL, false, domain.StrategyFlatRename, "manual")
	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	browserCtx, closeBrowser := newIsolatedBrowserContext(t)
	defer func() { _ = closeBrowser() }()

	actionCtx, cancel := context.WithTimeout(browserCtx, browserTestTimeout)
	defer cancel()

	downloadsURL := fmt.Sprintf("http://%s:%d%s/downloads?type=kino", webListenHost, cfg.port, e2eBasePath)
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(downloadsURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href*="/analysis"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href*="/analysis"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="success"]`)))

	dom, err := chromedp.Run(actionCtx, chromedp.Evaluate[movieAnalysisBrowserDOM](`(() => ({
		stateText: document.querySelector('[data-state="success"]')?.innerText || "",
		bodyText: document.body?.innerText || "",
		backHref: document.querySelector('a[href*="/downloads?type=kino"]')?.getAttribute("href") || "",
	}))()`))
	require.NoError(t, err)
	require.Contains(t, dom.StateText, "Получится")
	require.Contains(t, dom.BodyText, "Dune (2021).mkv")
	require.Equal(t, e2eBasePath+"/downloads?type=kino", dom.BackHref)
}

const testTorrentsInfoPath = "/api/v2/torrents/info"

func newMovieAnalysisQBStub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case e2eQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "e2e-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case testTorrentsInfoPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]qbtypes.Download{
				{
					Hash:     "movie-hash-1",
					Name:     "Dune (2021)",
					Category: "e2e-movies-pending",
					Size:     4096,
					NumFiles: 2,
					Progress: 1,
					State:    "uploading",
				},
			})
		case "/api/v2/torrents/files":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]qbtypes.File{
				{Name: "Dune (2021)/Dune (2021).mkv", Size: 4000},
				{Name: "Dune (2021)/readme.txt", Size: 96},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}
