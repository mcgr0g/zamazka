package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

const (
	paBrowserAppVersion  = "v9.8.7-post-actions-browser"
	paBrowserSeriesHash  = "paserieshash1"
	paBrowserRawFile     = "Solo.Show.S01E01.1080p.mkv"
	paBrowserOldFile     = "Solo Show - S01E01.mkv"
	paBrowserNewFile     = "Renamed Solo - S01E01.mkv"
	paBrowserOldTitle    = "Solo Show"
	paBrowserNewTitle    = "Renamed Solo"
	paBrowserOldNFOFile  = "Solo Show - S01E01.nfo"
	paBrowserNewNFOFile  = "Renamed Solo - S01E01.nfo"
	paBrowserSeriesPendi = "e2e-series-pending"
	paBrowserSeriesEnric = "e2e-series-enriched"
)

type paBrowserDOM struct {
	Pathname        string `json:"pathname"`
	BodyText        string `json:"bodyText"`
	ScriptCount     int    `json:"scriptCount"`
	StylesheetCount int    `json:"stylesheetCount"`
	StylesheetHref  string `json:"stylesheetHref"`
	DetailHref      string `json:"detailHref"`
	PosterStatus    string `json:"posterStatus"`
	NFOStatus       string `json:"nfoStatus"`
	PreviewText     string `json:"previewText"`
	StateKind       string `json:"stateKind"`
}

type paBrowserQBStub struct {
	mu          sync.Mutex
	server      *httptest.Server
	seriesDir   string
	seriesCat   string
	files       []qbtypes.File
	renameCalls []string
	setCatCalls []string
}

func newPABrowserQBStub(t *testing.T, seriesDir string) *paBrowserQBStub {
	t.Helper()
	stub := &paBrowserQBStub{
		seriesDir: seriesDir,
		seriesCat: paBrowserSeriesPendi,
		files: []qbtypes.File{
			{Name: paBrowserRawFile, Size: 1024},
		},
	}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			stub.handleGet(t, w, r)
		case http.MethodPost:
			stub.handlePost(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func makePAJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, G: 50, B: 20, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func (s *paBrowserQBStub) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	defer s.mu.Unlock()

	switch r.URL.Path {
	case testTorrentsInfoPath:
		cat := r.URL.Query().Get("category")
		item := qbtypes.Download{
			Hash:        paBrowserSeriesHash,
			Name:        "Solo Show S01",
			Category:    s.seriesCat,
			SavePath:    s.seriesDir,
			ContentPath: filepath.Join(s.seriesDir, filepath.FromSlash(s.files[0].Name)),
			Size:        1024,
			NumFiles:    len(s.files),
			Progress:    1,
			State:       "uploading",
		}
		var out []qbtypes.Download
		if cat == "" || cat == s.seriesCat {
			out = append(out, item)
		}
		require.NoError(t, json.NewEncoder(w).Encode(out))
	case testTorrentsFilesPath:
		if r.URL.Query().Get("hash") != paBrowserSeriesHash {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		require.NoError(t, json.NewEncoder(w).Encode(s.files))
	case testTorrentsCategoriesPath:
		_, _ = fmt.Fprintf(w, `{
			"e2e-movies-pending":{"name":"e2e-movies-pending","savePath":%q},
			"e2e-movies-enriched":{"name":"e2e-movies-enriched","savePath":%q},
			"e2e-series-pending":{"name":"e2e-series-pending","savePath":%q},
			"e2e-series-enriched":{"name":"e2e-series-enriched","savePath":%q}
		}`, s.seriesDir, s.seriesDir, s.seriesDir, s.seriesDir)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *paBrowserQBStub) handlePost(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if r.URL.Path == e2eQBLoginPath {
		http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
		_, _ = w.Write([]byte("Ok."))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	require.NoError(t, r.ParseForm())

	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case applyBrowserRenameFilePath:
		hash := r.PostForm.Get("hash")
		oldPath := r.PostForm.Get("oldPath")
		newPath := r.PostForm.Get("newPath")
		s.renameCalls = append(s.renameCalls, hash+":"+oldPath+"->"+newPath)
		for i := range s.files {
			if s.files[i].Name == oldPath {
				s.files[i].Name = newPath
			}
		}
		oldAbs := filepath.Join(s.seriesDir, filepath.FromSlash(oldPath))
		newAbs := filepath.Join(s.seriesDir, filepath.FromSlash(newPath))
		//nolint:gosec // G703: тестовый стаб qBittorrent переименовывает файлы только в t.TempDir()
		if _, statErr := os.Stat(oldAbs); statErr == nil {
			//nolint:gosec // G703: тестовый стаб qBittorrent переименовывает файлы только в t.TempDir()
			require.NoError(t, os.Rename(oldAbs, newAbs))
		}
	case applyBrowserSetCategoryPath:
		hashes := r.PostForm.Get("hashes")
		cat := r.PostForm.Get("category")
		s.setCatCalls = append(s.setCatCalls, hashes+":"+cat)
		if hashes == paBrowserSeriesHash {
			s.seriesCat = cat
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write([]byte("Ok."))
}

func (s *paBrowserQBStub) snapshot() (files, renames []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files = make([]string, 0, len(s.files))
	for i := range s.files {
		files = append(files, s.files[i].Name)
	}
	return files, append([]string(nil), s.renameCalls...)
}

func writePostActionsE2EConfigFixture(t *testing.T, qbAddress string) e2eBinaryConfig {
	t.Helper()
	baseDefaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	require.NoError(t, err)

	content := string(baseDefaults)
	addressReplaced := false
	for _, oldAddr := range []string{`address = "http://127.0.0.1:8080"`, `address = "http://localhost:8080"`} {
		if strings.Contains(content, oldAddr) {
			content = strings.Replace(content, oldAddr, fmt.Sprintf("address = %q", qbAddress), 1)
			addressReplaced = true
			break
		}
	}
	require.True(t, addressReplaced, "expected default qBittorrent address in config.toml")

	replacements := []struct{ oldVal, newVal string }{
		{`category_series_pending = "sonarr"`, `category_series_pending = "e2e-series-pending"`},
		{`category_series_enriched = "series"`, `category_series_enriched = "e2e-series-enriched"`},
		{`category_movie_pending = "radarr"`, `category_movie_pending = "e2e-movies-pending"`},
		{`category_movie_enriched = "movie"`, `category_movie_enriched = "e2e-movies-enriched"`},
		{`category_anime_pending = "ani-raw"`, `category_anime_pending = "e2e-anime-pending"`},
		{`category_anime_enriched = "ani-ready"`, `category_anime_enriched = "e2e-anime-enriched"`},
		{`base_path = "/zamazka"`, fmt.Sprintf("base_path = %q", e2eBasePath)},
	}
	for _, item := range replacements {
		require.Contains(t, content, item.oldVal, "missing expected default line %s", item.oldVal)
		content = strings.Replace(content, item.oldVal, item.newVal, 1)
	}

	port := reserveLoopbackPort(t)
	content = strings.Replace(content, `port = 20260`, fmt.Sprintf("port = %d", port), 1)

	configDir := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "data")
	logPath := filepath.Join(t.TempDir(), "logs", "zamazka.log")
	content = fmt.Sprintf("LOG_FILE = %q\n", logPath) + content

	configPath := filepath.Join(configDir, "config.toml")
	raw := []byte(content)
	//nolint:gosec // G703: тестовый config.toml в t.TempDir()
	require.NoError(t, os.WriteFile(configPath, raw, 0o600))
	stat, err := os.Stat(configPath)
	require.NoError(t, err)

	return e2eBinaryConfig{
		configDir:  configDir,
		configPath: configPath,
		configRaw:  raw,
		configStat: stat,
		dataDir:    dataDir,
		logPath:    logPath,
		port:       port,
	}
}

// TestPostActionsBuiltBinaryBrowserSmoke verifies task 4: the compiled zamazka
// binary runs under e2eBasePath in an isolated browser and executes the full
// single-episode series post-actions scenario:
// enrich -> history card -> loopback poster rejected by SSRF guard ->
// create nfo -> edit title -> preview -> DryRun -> Apply ->
// verify renamed stub file, recreated nfo on disk, unchanged SourceName in JSON report ->
// delete nfo.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race ./cmd/zamazka -run '^TestPostActionsBuiltBinaryBrowserSmoke$' -count=1 -v
func TestPostActionsBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	seriesDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(seriesDir, paBrowserRawFile), []byte("series-payload"), 0o600))

	jpegBytes := makePAJPEG(t)
	posterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	t.Cleanup(posterSrv.Close)

	qb := newPABrowserQBStub(t, seriesDir)
	binPath := buildWelcomeTestBinary(t, paBrowserAppVersion)
	cfg := writePostActionsE2EConfigFixture(t, qb.server.URL)
	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, applyBrowserTimeout)
	defer cancelActions()

	origin := fmt.Sprintf("http://%s:%d", webListenHost, cfg.port)
	baseURL := origin + e2eBasePath
	expectedCSS := baseURL + "/static/bulma.min.css"

	readDOM := func() paBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[paBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const detailLink = document.querySelector('a[href*="/history/serial/"]');
			const posterStatus = document.querySelector('[data-state="poster-status"]');
			const nfoStatus = document.querySelector('[data-state="nfo-status"]');
			const preview = document.querySelector('[data-section="preview-plan"]');
			const stateEl = document.querySelector('[data-state]');
			return {
				pathname: document.location.pathname,
				bodyText: document.body?.innerText || "",
				scriptCount: document.querySelectorAll("script").length,
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				detailHref: detailLink ? (detailLink.getAttribute("href") || "") : "",
				posterStatus: posterStatus ? (posterStatus.innerText || "") : "",
				nfoStatus: nfoStatus ? (nfoStatus.innerText || "") : "",
				previewText: preview ? (preview.innerText || "") : "",
				stateKind: stateEl ? (stateEl.getAttribute("data-state") || "") : ""
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	assertBase := func(snap *paBrowserDOM) {
		t.Helper()
		require.Zero(t, snap.ScriptCount)
		require.Equal(t, 1, snap.StylesheetCount)
		require.Equal(t, expectedCSS, snap.StylesheetHref)
	}

	// 1. Загрузки (Сериалы) -> Анализ -> DryRun -> Применить.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL+"/downloads?type=serial")))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+e2eBasePath+`/analysis?hash=`+paBrowserSeriesHash+`&type=serial"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+e2eBasePath+`/analysis?hash=`+paBrowserSeriesHash+`&type=serial"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="success"]`)))

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="dry_run"]`)))

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="completed"]`)))
	doneSnap := readDOM()
	require.True(t, strings.HasPrefix(doneSnap.DetailHref, e2eBasePath+"/history/serial/"))
	detailPath := doneSnap.DetailHref

	// 2. Карточка истории.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+detailPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`section[data-section="post-actions"]`)))
	cardSnap := readDOM()
	assertBase(&cardSnap)
	require.Equal(t, detailPath, cardSnap.Pathname)
	require.Contains(t, cardSnap.BodyText, paBrowserOldTitle)

	// 3. Проверка SSRF-защиты бинарника на loopback URL постера.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.SendKeys(`#poster-url`, posterSrv.URL+"/cover.jpg")))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`div[data-section="poster-form"] form button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="poster-status"]`)))
	ssrfSnap := readDOM()
	assertBase(&ssrfSnap)
	require.Contains(t, ssrfSnap.PosterStatus, "запрещён по соображениям безопасности")
	require.NoFileExists(t, filepath.Join(seriesDir, "Solo Show - S01E01-poster.jpg"))

	// 4. Создание nfo-файла.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`div[data-section="nfo-block"] form[action$="/nfo"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="nfo-status"]`)))
	nfoSnap := readDOM()
	assertBase(&nfoSnap)
	require.Contains(t, nfoSnap.NFOStatus, "nfo-файл создан")
	oldNFOPath := filepath.Join(seriesDir, paBrowserOldNFOFile)
	require.FileExists(t, oldNFOPath)

	// 5. Переход в «Правка названия», смена названия и пересчёт предпросмотра.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+detailPath+`/edit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`input#pa-title`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Clear(`input#pa-title`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.SendKeys(`input#pa-title`, paBrowserNewTitle)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+detailPath+`/edit"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`section[data-section="preview-plan"]`)))
	previewSnap := readDOM()
	assertBase(&previewSnap)
	require.Contains(t, previewSnap.PreviewText, paBrowserNewFile)
	require.Contains(t, previewSnap.PreviewText, "nfo-файл")

	// 6. DryRun.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+detailPath+`/edit/apply"] button[name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="dry_run"]`)))
	drySnap := readDOM()
	assertBase(&drySnap)
	require.Equal(t, "dry_run", drySnap.StateKind)
	stubFiles, renames := qb.snapshot()
	require.Equal(t, []string{paBrowserOldFile}, stubFiles)
	require.Len(t, renames, 1) // только первичное обогащение
	require.FileExists(t, oldNFOPath)

	// 7. Применить.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+detailPath+`/edit/apply"] button[name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="completed"]`)))
	appliedSnap := readDOM()
	assertBase(&appliedSnap)
	require.Equal(t, "completed", appliedSnap.StateKind)

	stubFiles, renames = qb.snapshot()
	require.Equal(t, []string{paBrowserNewFile}, stubFiles)
	require.Len(t, renames, 2)
	require.Equal(t, paBrowserSeriesHash+":"+paBrowserOldFile+"->"+paBrowserNewFile, renames[1])

	newNFOPath := filepath.Join(seriesDir, paBrowserNewNFOFile)
	require.NoFileExists(t, oldNFOPath)
	require.FileExists(t, newNFOPath)
	//nolint:gosec // G304: чтение тестового nfo-файла из t.TempDir()
	rawNFO, err := os.ReadFile(newNFOPath)
	require.NoError(t, err)
	var nfoDoc struct {
		ShowTitle string `xml:"showtitle"`
		Season    int    `xml:"season"`
		Episode   int    `xml:"episode"`
	}
	require.NoError(t, xml.Unmarshal(rawNFO, &nfoDoc))
	require.Equal(t, paBrowserNewTitle, nfoDoc.ShowTitle)
	require.Equal(t, 1, nfoDoc.Season)
	require.Equal(t, 1, nfoDoc.Episode)

	// 8. Проверка JSON-отчёта: исходное имя сохранено неизменным.
	reportStatus, _, reportBody := fetchHTTPText(t, origin+detailPath+"/report")
	require.Equal(t, http.StatusOK, reportStatus)
	var report domain.HistoryReport
	require.NoError(t, json.Unmarshal([]byte(reportBody), &report))
	require.Equal(t, []domain.HistoryRename{{
		SourceName: paBrowserRawFile,
		TargetName: paBrowserNewFile,
	}}, report.Renames)

	// 9. Возврат на карточку и удаление nfo-файла.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+detailPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`form[action="`+detailPath+`/nfo/delete"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action="`+detailPath+`/nfo/delete"] button[type="submit"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`[data-state="nfo-status"]`)))
	delNFOSnap := readDOM()
	assertBase(&delNFOSnap)
	require.Contains(t, delNFOSnap.NFOStatus, "nfo-файл удалён")
	require.NoFileExists(t, newNFOPath)

	require.NoError(t, closeBrowser())
	assertPostActionsBrowserNetworkRequests(t, cfg.port, detailPath, captured())
	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)
}

func assertPostActionsBrowserNetworkRequests(t *testing.T, port int, detailPath string, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + e2eBasePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+origin+detailPath+"/poster")
	require.Contains(t, requests, "POST "+origin+detailPath+"/nfo")
	require.Contains(t, requests, "POST "+origin+detailPath+"/edit")
	require.Contains(t, requests, "POST "+origin+detailPath+"/edit/apply")
	require.Contains(t, requests, "POST "+origin+detailPath+"/nfo/delete")
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}
