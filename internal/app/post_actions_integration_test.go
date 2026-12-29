package app

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/app/qbadapter"
	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
	"zamazka/internal/infra/posterfetch"
	"zamazka/internal/infra/postfs"
	"zamazka/internal/infra/qbittorrent"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/mediaparse"
	"zamazka/internal/syncguard"
	"zamazka/internal/usecase/environment"
	"zamazka/internal/usecase/postactions"
	"zamazka/internal/usecase/processinghistory"
	"zamazka/internal/web"
)

const (
	paTestBasePath      = "/zamazka"
	paTestRemoveTagPath = "/api/v2/torrents/removeTags"
	paTestSerialHash    = "pa-serial-hash-1"
	paTestSerialRawFile = "Old.Show.S01E01.1080p.mkv"
	paTestSerialOldFile = "Old Show - S01E01.mkv"
	paTestSerialNewFile = "New Show - S01E01.mkv"

	paTestRemuxHash    = "pa-remux-hash-1"
	paTestRemuxRawFile = "src/[Sub] OldTitle - 01.mkv"
	paTestRemuxOldFile = "OldTitle - S01E01.mkv"
	paTestRemuxNewFile = "NewTitle - S01E01.mkv"
)

var paRevisionInputRe = regexp.MustCompile(`name="revision"\s+value="([^"]+)"`)

type paQBStub struct {
	mu          sync.Mutex
	server      *httptest.Server
	downloads   map[string]*qbtypes.Download
	files       map[string][]qbtypes.File
	renameCalls []string
	removeTags  []string
}

func newPAQBStub(t *testing.T) *paQBStub {
	t.Helper()
	stub := &paQBStub{
		downloads: make(map[string]*qbtypes.Download),
		files:     make(map[string][]qbtypes.File),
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

func (s *paQBStub) addTorrent(dl *qbtypes.Download, files []qbtypes.File) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := *dl
	s.downloads[dl.Hash] = &copied
	s.files[dl.Hash] = append([]qbtypes.File(nil), files...)
}

func (s *paQBStub) snapshotMutations() (renames, removeTags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.renameCalls...), append([]string(nil), s.removeTags...)
}

func (s *paQBStub) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	defer s.mu.Unlock()

	switch r.URL.Path {
	case testTorrentsInfoPath:
		cat := r.URL.Query().Get("category")
		out := make([]qbtypes.Download, 0, len(s.downloads))
		for _, dl := range s.downloads {
			if cat == "" || dl.Category == cat {
				out = append(out, *dl)
			}
		}
		require.NoError(t, json.NewEncoder(w).Encode(out))
	case testTorrentsFilesPath:
		hash := r.URL.Query().Get("hash")
		out, ok := s.files[hash]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		require.NoError(t, json.NewEncoder(w).Encode(out))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *paQBStub) handlePost(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if r.URL.Path == testQBLoginPath {
		http.SetCookie(w, &http.Cookie{Name: "pa-sid", Value: "pa-session", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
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
		files := s.files[hash]
		for i := range files {
			if files[i].Name == oldPath {
				files[i].Name = newPath
			}
		}
		if dl, ok := s.downloads[hash]; ok && len(files) == 1 {
			dl.ContentPath = filepath.Join(dl.SavePath, filepath.FromSlash(newPath))
		}
	case paTestRemoveTagPath:
		hashes := r.PostForm.Get("hashes")
		tags := r.PostForm.Get("tags")
		s.removeTags = append(s.removeTags, hashes+":"+tags)
		if dl, ok := s.downloads[hashes]; ok {
			dl.Tags = ""
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, "Ok.")
}

func makePAJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, G: 50, B: 20, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func makePAWebP() []byte {
	const (
		headerLen = 16
		payload   = 12
		totalLen  = headerLen + payload
		riffSize  = uint32(totalLen - 8)
	)
	buf := make([]byte, totalLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], riffSize)
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], "VP8 ")
	return buf
}

type paIntegrationEnv struct {
	store      *db.Store
	repo       *db.Repository
	qbStub     *paQBStub
	historySvc *processinghistory.Service
	server     *httptest.Server
	client     *http.Client
}

func newPAIntegrationEnv(t *testing.T) *paIntegrationEnv {
	t.Helper()
	discardLog := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := db.New(t.TempDir(), discardLog)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	repo := db.NewRepository(store, discardLog)

	qbStub := newPAQBStub(t)
	qbClient, err := qbittorrent.New(&config.QBittorrentConfig{
		Address:    qbStub.server.URL,
		Username:   "admin",
		Password:   "adminadmin",
		ApiVersion: "v3",
		Timeout:    2 * time.Second,
	}, discardLog)
	require.NoError(t, err)
	require.NoError(t, qbClient.Login(t.Context()))

	guard := syncguard.New()
	historyCleaner := historyfs.New()

	movieParser := mediaparse.NewMovieParser(
		[]mediaparse.ParseStrategy{{Name: "movie", FilePattern: "%t (%y)"}},
		mediaparse.MediaExtensions{Video: []string{"mkv", "mp4"}},
	)
	seriesParser := mediaparse.NewSeriesParser(
		[]mediaparse.ParseStrategy{{Name: "series", FilePattern: "%t.S%sE%e.%*"}},
		mediaparse.MediaExtensions{Video: []string{"mkv", "mp4"}},
	)
	animeParser := mediaparse.NewAnimeParser(
		[]mediaparse.ParseStrategy{{Name: "anime", FilePattern: "[%*] %t - %e%*", FolderPattern: "%t"}},
		mediaparse.MediaExtensions{Video: []string{"mkv", "mp4"}, Audio: []string{"mka"}, Subtitles: []string{"ass"}},
		mediaparse.DefaultAnimeExtrasRules(),
	)

	postSvc, err := postactions.NewService(&postactions.Dependencies{
		Repo:         repo,
		Torrents:     qbadapter.NewPostActions(qbClient),
		Fetcher:      posterfetch.NewForTest(true),
		Files:        postfs.New(),
		Guard:        guard,
		MovieParser:  movieParser,
		SeriesParser: seriesParser,
		AnimeParser:  animeParser,
		Log:          discardLog,
	})
	require.NoError(t, err)

	historySvc, err := processinghistory.NewService(
		repo,
		qbadapter.NewHistory(qbClient),
		historyCleaner,
		guard,
		discardLog,
	)
	require.NoError(t, err)

	handler, err := web.NewHandler(paTestBasePath, web.Dependencies{
		Overview: environment.Info{
			Version:          "test",
			ConnectionStatus: environment.ConnectionConnected,
		},
		History:     historySvc,
		PostActions: postSvc,
		Logger:      discardLog,
	})
	require.NoError(t, err)

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &paIntegrationEnv{
		store:      store,
		repo:       repo,
		qbStub:     qbStub,
		historySvc: historySvc,
		server:     srv,
		client:     srv.Client(),
	}
}

func (e *paIntegrationEnv) get(t *testing.T, path string) (statusCode int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.URL+path, http.NoBody)
	require.NoError(t, err)
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}

func (e *paIntegrationEnv) postForm(t *testing.T, path string, form url.Values) (statusCode int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.server.URL+path, strings.NewReader(form.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.server.URL)
	resp, err := e.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}

func extractRevision(t *testing.T, htmlBody string) string {
	t.Helper()
	matches := paRevisionInputRe.FindStringSubmatch(htmlBody)
	require.Len(t, matches, 2, "expected hidden revision input in HTML response")
	return matches[1]
}

func parseEpisodeXML(t *testing.T, path string) (showTitle string, season, episode int) {
	t.Helper()
	//nolint:gosec // G304: чтение тестового nfo-файла из t.TempDir()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc struct {
		XMLName   xml.Name `xml:"episodedetails"`
		Title     string   `xml:"title"`
		ShowTitle string   `xml:"showtitle"`
		Season    int      `xml:"season"`
		Episode   int      `xml:"episode"`
	}
	require.NoError(t, xml.Unmarshal(raw, &doc))
	return doc.ShowTitle, doc.Season, doc.Episode
}

func TestPostActionsIntegrationSingleEpisodeSerial(t *testing.T) {
	env := newPAIntegrationEnv(t)
	ctx := t.Context()

	jpegBytes := makePAJPEG(t)
	posterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegBytes)
	}))
	t.Cleanup(posterSrv.Close)

	saveDir := t.TempDir()
	oldVideoPath := filepath.Join(saveDir, paTestSerialOldFile)
	require.NoError(t, os.WriteFile(oldVideoPath, []byte("video-payload"), 0o600))

	env.qbStub.addTorrent(&qbtypes.Download{
		Hash:        paTestSerialHash,
		Name:        "Old Show S01",
		Category:    "series",
		SavePath:    saveDir,
		ContentPath: oldVideoPath,
		Size:        1024,
		NumFiles:    1,
		Progress:    1,
		State:       "uploading",
	}, []qbtypes.File{
		{Name: paTestSerialOldFile, Size: 1024},
	})

	serialRow := &domain.Serial{
		ID:            "serial-pa-int-1",
		TorrentHash:   paTestSerialHash,
		Title:         "Old Show",
		Mode:          string(domain.ModeAuto),
		CustomPattern: "%t.S%sE%e.%*",
		SavePath:      saveDir,
		PlanJSON:      `{"input_snapshot":{"files":["` + paTestSerialRawFile + `"]}}`,
		PlanDigest:    "sha256:serial-plan",
	}
	fact := &domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		CompletedAt:   time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
		Category:      "series",
		Steps:         []string{"rename files", "set category"},
		SourcePath:    saveDir,
		TargetPath:    saveDir,
		Summary: domain.HistorySummaryData{
			Title:           "Old Show",
			Subtitle:        "S01",
			BasePath:        saveDir,
			EpisodeCount:    1,
			FirstTargetName: paTestSerialOldFile,
			LastTargetName:  paTestSerialOldFile,
		},
		Renames: []domain.HistoryRename{
			{SourceName: paTestSerialRawFile, TargetName: paTestSerialOldFile},
		},
		Scopes: []domain.HistoryScope{{
			Root:        saveDir,
			PrivateDirs: []string{saveDir},
		}},
	}
	key, err := env.repo.SaveCompletedSerial(ctx, serialRow, fact)
	require.NoError(t, err)

	base := paTestBasePath + "/history/serial/" + key.ID

	// 1. Открываем карточку в истории.
	status, body := env.get(t, base)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "Old Show")
	rev := extractRevision(t, body)

	// 2. Скачиваем постер (JPEG) с локального httptest.Server.
	posterURL := posterSrv.URL + "/cover.jpg"
	status, body = env.postForm(t, base+"/poster", url.Values{
		"revision":   {rev},
		"poster_url": {posterURL},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "Постер сохранён")
	oldPosterPath := filepath.Join(saveDir, "Old Show - S01E01-poster.jpg")
	//nolint:gosec // G304: чтение тестового постера из t.TempDir()
	gotPoster, err := os.ReadFile(oldPosterPath)
	require.NoError(t, err)
	require.Equal(t, jpegBytes, gotPoster)

	recAfterPoster, err := env.repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, posterURL, recAfterPoster.PosterURL)
	rev = extractRevision(t, body)

	// 3. Создаём nfo-файл и проверяем XML <episodedetails> на диске.
	status, body = env.postForm(t, base+"/nfo", url.Values{"revision": {rev}})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "nfo-файл создан")
	oldNFOPath := filepath.Join(saveDir, "Old Show - S01E01.nfo")
	showTitle, seasonNum, epNum := parseEpisodeXML(t, oldNFOPath)
	require.Equal(t, "Old Show", showTitle)
	require.Equal(t, 1, seasonNum)
	require.Equal(t, 1, epNum)
	rev = extractRevision(t, body)

	// 4. Предпросмотр переименования по новому названию и паттерну.
	status, body = env.postForm(t, base+"/edit", url.Values{
		"revision": {rev},
		"title":    {"New Show"},
		"season":   {"S01"},
		"pattern":  {"%t.S%sE%e.%*"},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `data-section="preview-plan"`)
	require.Contains(t, body, paTestSerialNewFile)
	require.Contains(t, body, `data-section="nfo-recreate-notice"`)
	require.Contains(t, body, `data-section="single-file-poster-rename"`)

	// 5. DryRun: диск, qBittorrent и БД не меняются.
	status, body = env.postForm(t, base+"/edit/apply", url.Values{
		"revision": {rev},
		"title":    {"New Show"},
		"season":   {"S01"},
		"pattern":  {"%t.S%sE%e.%*"},
		"dry_run":  {"1"},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `data-state="dry_run"`)
	renames, _ := env.qbStub.snapshotMutations()
	require.Empty(t, renames)
	require.FileExists(t, oldNFOPath)
	require.FileExists(t, oldPosterPath)
	recAfterDry, err := env.repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "Old Show", recAfterDry.Title)
	require.Equal(t, domain.HistoryRevision(rev), recAfterDry.Completed.Summary.Revision)

	// 6. Реальное применение: переименование в qBit, пересоздание .nfo, перенос постера.
	status, body = env.postForm(t, base+"/edit/apply", url.Values{
		"revision": {rev},
		"title":    {"New Show"},
		"season":   {"S01"},
		"pattern":  {"%t.S%sE%e.%*"},
		"dry_run":  {"0"},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `data-state="completed"`)

	renames, _ = env.qbStub.snapshotMutations()
	require.Equal(t, []string{paTestSerialHash + ":" + paTestSerialOldFile + "->" + paTestSerialNewFile}, renames)

	newNFOPath := filepath.Join(saveDir, "New Show - S01E01.nfo")
	newPosterPath := filepath.Join(saveDir, "New Show - S01E01-poster.jpg")
	require.NoFileExists(t, oldNFOPath)
	require.FileExists(t, newNFOPath)
	newShowTitle, newSeason, newEp := parseEpisodeXML(t, newNFOPath)
	require.Equal(t, "New Show", newShowTitle)
	require.Equal(t, 1, newSeason)
	require.Equal(t, 1, newEp)
	require.NoFileExists(t, oldPosterPath)
	require.FileExists(t, newPosterPath)

	// JSON-отчёт сохраняет неизменный исходный SourceName.
	status, reportBody := env.get(t, base+"/report")
	require.Equal(t, http.StatusOK, status)
	var report domain.HistoryReport
	require.NoError(t, json.Unmarshal([]byte(reportBody), &report))
	require.Equal(t, []domain.HistoryRename{{
		SourceName: paTestSerialRawFile,
		TargetName: paTestSerialNewFile,
	}}, report.Renames)

	// 7. Удаление nfo-файла с карточки.
	status, body = env.get(t, base)
	require.Equal(t, http.StatusOK, status)
	rev = extractRevision(t, body)

	status, body = env.postForm(t, base+"/nfo/delete", url.Values{"revision": {rev}})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "nfo-файл удалён")
	require.NoFileExists(t, newNFOPath)

	completed, err := env.repo.GetCompleted(ctx, key)
	require.NoError(t, err)
	require.False(t, completed.Summary.HasNFO)
}

func TestPostActionsIntegrationAnimeRemuxAndDeleteRemuxOnly(t *testing.T) {
	env := newPAIntegrationEnv(t)
	ctx := t.Context()

	webpBytes := makePAWebP()
	posterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write(webpBytes)
	}))
	t.Cleanup(posterSrv.Close)

	sourceDir := t.TempDir()
	mediaRoot := t.TempDir()
	oldShowDir := filepath.Join(mediaRoot, "OldTitle")
	oldSeasonDir := filepath.Join(oldShowDir, "Season 01")
	require.NoError(t, os.MkdirAll(oldSeasonDir, 0o750))
	oldMKVPath := filepath.Join(oldSeasonDir, paTestRemuxOldFile)
	require.NoError(t, os.WriteFile(oldMKVPath, []byte("mkv-remux-payload"), 0o600))

	cleaner := historyfs.New()
	ev, err := cleaner.Capture(ctx, &domain.HistoryScope{
		Root:  mediaRoot,
		Paths: []domain.HistoryPath{{Path: oldMKVPath}},
	})
	require.NoError(t, err)
	require.Len(t, ev.Items, 1)
	mkvIdentity := ev.Items[0].Identity

	env.qbStub.addTorrent(&qbtypes.Download{
		Hash:     paTestRemuxHash,
		Name:     "OldTitle Raw",
		Category: "ani-ready",
		SavePath: sourceDir,
		Tags:     "zamazano",
		Size:     2048,
		NumFiles: 1,
		Progress: 1,
		State:    "uploading",
	}, []qbtypes.File{
		{Name: paTestRemuxRawFile, Size: 2048},
	})

	animeRow := &domain.Anime{
		ID:               "anime-remux-pa-int-1",
		TorrentHash:      paTestRemuxHash,
		Title:            "OldTitle",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             string(domain.ModeAuto),
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         sourceDir,
		TargetPath:       oldSeasonDir,
		PlanJSON:         `{"input_snapshot":{"files":["` + paTestRemuxRawFile + `"]}}`,
		PlanDigest:       "sha256:remux-plan",
	}
	require.NoError(t, env.repo.SaveAnime(ctx, animeRow))

	fact := domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		CompletedAt:   time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC),
		Category:      "ani-ready",
		Tag:           "zamazano",
		TagOutcome:    domain.RemuxTagAssigned,
		Steps:         []string{"remux episodes", "assign tag"},
		SourcePath:    sourceDir,
		TargetPath:    oldSeasonDir,
		Summary: domain.HistorySummaryData{
			Title:           "OldTitle",
			Subtitle:        "S01",
			Strategy:        domain.StrategyRemux,
			BasePath:        oldSeasonDir,
			EpisodeCount:    1,
			FirstTargetName: paTestRemuxOldFile,
			LastTargetName:  paTestRemuxOldFile,
		},
		Renames: []domain.HistoryRename{
			{SourceName: paTestRemuxRawFile, TargetName: paTestRemuxOldFile},
		},
		Files: []domain.HistoryFactFile{{
			Kind:       domain.ArtifactRemuxEpisode,
			Path:       oldMKVPath,
			SourcePath: paTestRemuxRawFile,
			Identity:   mkvIdentity,
		}},
		Scopes: []domain.HistoryScope{{
			Root:      mediaRoot,
			MediaRoot: mediaRoot,
			Paths: []domain.HistoryPath{{
				Path:     oldMKVPath,
				Kind:     domain.ArtifactRemuxEpisode,
				Identity: mkvIdentity,
			}},
			PrivateDirs: []string{oldShowDir, oldSeasonDir},
		}},
	}
	require.NoError(t, env.repo.UpsertRemuxEpisode(ctx, paTestRemuxHash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    1,
		TargetName:       paTestRemuxOldFile,
		TargetFilePath:   oldMKVPath,
		VideoPath:        paTestRemuxRawFile,
		BuildFingerprint: "fp-remux-1",
		FileSize:         mkvIdentity.Size,
	}))
	stageID, err := env.repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: paTestRemuxHash,
		Tag:         "zamazano",
		Fact:        fact,
	})
	require.NoError(t, err)
	key, err := env.repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)

	var epRows int
	require.NoError(t, env.store.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM anime_remux_episodes WHERE torrent_hash = ?`, paTestRemuxHash,
	).Scan(&epRows))
	require.Zero(t, epRows)

	base := paTestBasePath + "/history/anime/" + key.ID

	// 1. Загружаем постер WebP и создаём nfo-файл для 1 серии.
	status, body := env.get(t, base)
	require.Equal(t, http.StatusOK, status)
	rev := extractRevision(t, body)

	status, body = env.postForm(t, base+"/poster", url.Values{
		"revision":   {rev},
		"poster_url": {posterSrv.URL + "/cover.webp"},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "Постер сохранён")
	oldPosterPath := filepath.Join(oldSeasonDir, "poster.webp")
	//nolint:gosec // G304: чтение тестового постера из t.TempDir()
	gotWebP, err := os.ReadFile(oldPosterPath)
	require.NoError(t, err)
	require.Equal(t, webpBytes, gotWebP)
	rev = extractRevision(t, body)

	status, body = env.postForm(t, base+"/nfo", url.Values{"revision": {rev}})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, "nfo-файл создан")
	oldNFOPath := filepath.Join(oldSeasonDir, "OldTitle - S01E01.nfo")
	require.FileExists(t, oldNFOPath)
	rev = extractRevision(t, body)

	// 2. Переименовываем с переносом в mediaRoot/NewTitle/Season 01/.
	status, body = env.postForm(t, base+"/edit/apply", url.Values{
		"revision": {rev},
		"title":    {"NewTitle"},
		"season":   {"S01"},
		"dry_run":  {"0"},
	})
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, `data-state="completed"`)

	newShowDir := filepath.Join(mediaRoot, "NewTitle")
	newSeasonDir := filepath.Join(newShowDir, "Season 01")
	newMKVPath := filepath.Join(newSeasonDir, paTestRemuxNewFile)
	newPosterPath := filepath.Join(newSeasonDir, "poster.webp")
	newNFOPath := filepath.Join(newSeasonDir, "NewTitle - S01E01.nfo")

	require.FileExists(t, newMKVPath)
	require.FileExists(t, newPosterPath)
	require.FileExists(t, newNFOPath)
	newShowTitle, newSeason, newEp := parseEpisodeXML(t, newNFOPath)
	require.Equal(t, "NewTitle", newShowTitle)
	require.Equal(t, 1, newSeason)
	require.Equal(t, 1, newEp)

	// Старые пустые каталоги убраны, qBittorrent не получил ни одного renameFile, anime_remux_episodes остаётся пустой.
	require.NoDirExists(t, oldSeasonDir)
	require.NoDirExists(t, oldShowDir)
	renames, _ := env.qbStub.snapshotMutations()
	require.Empty(t, renames)
	require.NoError(t, env.store.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM anime_remux_episodes WHERE torrent_hash = ?`, paTestRemuxHash,
	).Scan(&epRows))
	require.Zero(t, epRows)

	// 3. Подтверждённое удаление только результатов переупаковки удаляет MKV, poster_file, nfo_file и опустевшие каталоги.
	latest, err := env.repo.GetCompleted(ctx, key)
	require.NoError(t, err)
	outcome, err := env.historySvc.Execute(ctx, domain.HistoryCommand{
		Key:      key,
		Revision: latest.Summary.Revision,
		Action:   domain.HistoryActionDeleteRemuxFiles,
	})
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)

	require.NoFileExists(t, newMKVPath)
	require.NoFileExists(t, newPosterPath)
	require.NoFileExists(t, newNFOPath)
	require.NoDirExists(t, newSeasonDir)
	require.NoDirExists(t, newShowDir)
	require.DirExists(t, mediaRoot)

	_, removeTags := env.qbStub.snapshotMutations()
	require.Equal(t, []string{paTestRemuxHash + ":zamazano"}, removeTags)
}
