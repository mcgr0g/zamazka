package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
)

type historyBrowserDOM struct {
	Title             string `json:"title"`
	Pathname          string `json:"pathname"`
	BodyText          string `json:"bodyText"`
	ScriptCount       int    `json:"scriptCount"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	BoxPaddingTop     string `json:"boxPaddingTop"`
	HistoryDetailHref string `json:"historyDetailHref"`
	ReportHref        string `json:"reportHref"`
	ForgetHref        string `json:"forgetHref"`
	CancelHref        string `json:"cancelHref"`
}

// TestProcessingHistoryBuiltBinaryBrowserSmoke verifies task 5: the compiled
// zamazka binary runs under a non-empty base_path in an isolated browser and
// executes the end-to-end history scenario:
// apply -> history summary card -> JSON report download without secrets ->
// confirmation & cancel -> post-startup qBittorrent disconnect -> "Forget" ->
// empty history list with files left intact and zero external requests.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestProcessingHistoryBuiltBinaryBrowserSmoke$' -count=1 -v
func TestProcessingHistoryBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	movieSaveDir := t.TempDir()
	seriesSaveDir := t.TempDir()
	movieFilePath := filepath.Join(movieSaveDir, applyBrowserMovieFile)
	require.NoError(t, os.WriteFile(movieFilePath, []byte("movie-payload"), 0o600))

	qb := newApplyBrowserQBStub(t, movieSaveDir, seriesSaveDir)
	binPath := buildWelcomeTestBinary(t, e2eAppVersion)
	cfg := writeE2EConfigFixture(t, qb.server.URL, false, domain.StrategyFlatRename)
	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, applyBrowserTimeout)
	defer cancelActions()

	origin := fmt.Sprintf("http://%s:%d", webListenHost, cfg.port)
	baseURL := origin + e2eBasePath
	expectedCSS := baseURL + "/static/bulma.min.css"

	readHistoryDOM := func() historyBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[historyBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const box = document.querySelector(".box");
			const boxStyle = box ? getComputedStyle(box) : null;
			const detailLink = document.querySelector('a[href*="/history/kino/"]');
			const reportLink = document.querySelector('a[href$="/report"]');
			const forgetLink = document.querySelector('a[href$="/confirm/forget"]');
			const cancelLink = Array.from(document.querySelectorAll("form a.button")).find((el) => (el.textContent || "").trim() === "Отмена");
			return {
				title: document.title,
				pathname: document.location.pathname,
				bodyText: document.body?.innerText || "",
				scriptCount: document.querySelectorAll("script").length,
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
				boxPaddingTop: boxStyle ? boxStyle.paddingTop : "",
				historyDetailHref: detailLink ? (detailLink.getAttribute("href") || "") : "",
				reportHref: reportLink ? (reportLink.getAttribute("href") || "") : "",
				forgetHref: forgetLink ? (forgetLink.getAttribute("href") || "") : "",
				cancelHref: cancelLink ? (cancelLink.getAttribute("href") || "") : ""
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	assertStylesAndNoScripts := func(snap *historyBrowserDOM) {
		t.Helper()
		require.Zero(t, snap.ScriptCount)
		require.Equal(t, 1, snap.StylesheetCount)
		require.Equal(t, expectedCSS, snap.StylesheetHref)
		require.Positive(t, snap.StylesheetRuleLen)
	}

	// 1. Обзор -> Загрузки (Фильмы) -> Анализ -> DryRun -> Применить.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`nav[aria-label="Тип контента"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/downloads?type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/downloads?type=kino"][aria-current="page"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/analysis?hash=`+applyBrowserMovieHash+`&type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/analysis?hash=`+applyBrowserMovieHash+`&type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="success"]`)))

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="dry_run"]`)))
	drySnap := readHistoryDOM()
	require.Empty(t, drySnap.HistoryDetailHref)

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="completed"]`)))
	doneSnap := readHistoryDOM()
	require.NotEmpty(t, doneSnap.HistoryDetailHref)
	require.True(t, strings.HasPrefix(doneSnap.HistoryDetailHref, e2eBasePath+"/history/kino/"))

	// 2. Переход в карточку сводки истории.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+doneSnap.HistoryDetailHref+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href$="/report"]`)))
	detailSnap := readHistoryDOM()
	assertStylesAndNoScripts(&detailSnap)
	require.NotEqual(t, "0px", detailSnap.BoxPaddingTop)
	require.Equal(t, doneSnap.HistoryDetailHref, detailSnap.Pathname)
	require.Contains(t, detailSnap.Title, "Dune")
	require.Contains(t, detailSnap.BodyText, "Dune")
	require.Contains(t, detailSnap.BodyText, "2021")
	require.Contains(t, detailSnap.BodyText, "e2e-movies-enriched")
	require.Contains(t, detailSnap.BodyText, movieSaveDir)
	require.Equal(t, doneSnap.HistoryDetailHref+"/report", detailSnap.ReportHref)
	require.Equal(t, doneSnap.HistoryDetailHref+"/confirm/forget", detailSnap.ForgetHref)

	// 3. Проверка выгрузки JSON-отчёта (Attachment, Cache-Control: no-store, без секретов).
	reportStatus, reportHeaders, reportBody := fetchHTTPText(t, origin+detailSnap.ReportHref)
	require.Equal(t, http.StatusOK, reportStatus)
	require.Equal(t, "no-store", reportHeaders.Get("Cache-Control"))
	require.Contains(t, reportHeaders.Get("Content-Disposition"), "attachment;")
	require.Contains(t, reportHeaders.Get("Content-Disposition"), ".json")
	var rep domain.HistoryReport
	require.NoError(t, json.Unmarshal([]byte(reportBody), &rep))
	require.Equal(t, domain.HistoryReportVersion, rep.Version)
	require.Equal(t, domain.CategoryKino, rep.Key.ContentType)
	require.Equal(t, "Dune", rep.Title)
	require.Equal(t, "2021", rep.Subtitle)
	require.Contains(t, rep.Renames, domain.HistoryRename{
		SourceName: applyBrowserMovieFile,
		TargetName: "Dune (2021).mkv",
	})
	require.NotEmpty(t, rep.Steps)
	assertCLINoSecrets(t, reportBody, nil, "adminadmin", qb.server.URL, "e2e-sid", "e2e-session", "password")

	// 4. Открытие подтверждения «Удалить всё…» и отмена с возвратом на карточку.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+doneSnap.HistoryDetailHref+`/confirm/delete"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`form[action$="/confirm/delete"]`)))
	confirmDeleteSnap := readHistoryDOM()
	assertStylesAndNoScripts(&confirmDeleteSnap)
	require.Contains(t, confirmDeleteSnap.BodyText, "Dune")
	require.Equal(t, doneSnap.HistoryDetailHref, confirmDeleteSnap.CancelHref)

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form a.button[href="`+doneSnap.HistoryDetailHref+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href$="/confirm/forget"]`)))

	// 5. Обрыв связи с qBittorrent после старта: «Загрузки» сообщают сетевую ошибку, а история остаётся доступной.
	qb.server.Close()

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL+"/downloads?type=kino")))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[role="alert"]`)))
	dlDisconnected := readHistoryDOM()
	require.Contains(t, dlDisconnected.BodyText, "Не удалось подключиться к qBittorrent")
	require.NotContains(t, dlDisconnected.BodyText, "Только Обзор")

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/history"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`main.app-shell-history`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/history?type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/history?type=kino"][aria-current="page"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+doneSnap.HistoryDetailHref+`"]`)))

	// 6. Из карточки при потере связи выполняем «Забыть» -> пустой список.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+doneSnap.HistoryDetailHref+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href$="/confirm/forget"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+detailSnap.ForgetHref+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`form[action$="/confirm/forget"]`)))
	forgetConfirmSnap := readHistoryDOM()
	assertStylesAndNoScripts(&forgetConfirmSnap)
	require.Contains(t, forgetConfirmSnap.BodyText, "не будут удалены")

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`input[name="confirm"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[role="status"]`)))
	outcomeSnap := readHistoryDOM()
	assertStylesAndNoScripts(&outcomeSnap)
	require.Contains(t, outcomeSnap.BodyText, "Операция выполнена")
	require.Contains(t, outcomeSnap.BodyText, "Запись удалена из истории.")

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/history?type=kino"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`main.app-shell-history`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/history?type=kino"][aria-current="page"]`)))
	emptySnap := readHistoryDOM()
	assertStylesAndNoScripts(&emptySnap)
	require.Contains(t, emptySnap.BodyText, "В этом разделе пока нет записей")
	require.NotContains(t, emptySnap.BodyText, "Dune")

	require.NoError(t, closeBrowser())
	assertHistoryBrowserNetworkRequests(t, cfg.port, doneSnap.HistoryDetailHref, captured())
	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)

	// «Забыть» не затрагивает файлы на диске и удаляет запись из завершённой истории.
	_, statErr := os.Stat(movieFilePath)
	require.NoError(t, statErr)

	store, err := db.New(cfg.dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	items, err := repo.ListCompleted(t.Context(), domain.CategoryKino)
	require.NoError(t, err)
	require.Empty(t, items)
}

func assertHistoryBrowserNetworkRequests(t *testing.T, port int, detailPath string, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + e2eBasePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+baseURL+"/analysis/apply")
	require.Contains(t, requests, "POST "+origin+detailPath+"/confirm/forget")
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}
