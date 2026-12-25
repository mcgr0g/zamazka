package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
)

func TestRunOverviewOnlyModeOnFailedStartupLogin(t *testing.T) {
	var unexpectedRequests atomic.Int32
	var logins atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == testQBLoginPath {
			logins.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		unexpectedRequests.Add(1)
		t.Errorf("unexpected qBittorrent request during failed startup/overview-only mode: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer qbServer.Close()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	mediaRoot := t.TempDir()
	epPath := filepath.Join(mediaRoot, "Frieren", "Season 01", "Frieren - S01E01.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(epPath), 0o750))
	require.NoError(t, os.WriteFile(epPath, []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02}, 0o600))

	// Засеиваем подготовленную стадию переупаковки и завершённую запись до запуска.
	seedStore, err := db.New(fixture.history, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	seedRepo := db.NewRepository(seedStore, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const stagedHash = "staged-failed-login"
	require.NoError(t, seedRepo.SaveAnime(t.Context(), &domain.Anime{
		ID:               "anime-staged-1",
		TorrentHash:      stagedHash,
		Title:            "Frieren",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             string(domain.ModeAuto),
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         t.TempDir(),
		TargetPath:       filepath.Dir(epPath),
	}))
	_, err = seedRepo.StageRemuxCompletion(t.Context(), &domain.RemuxCompletion{
		ID:          "stage-no-recover",
		TorrentHash: stagedHash,
		Tag:         "zamazano",
		Fact: domain.EnrichmentFact{
			ReportVersion: domain.HistoryReportVersion,
			Revision:      "rev-staged",
			Summary:       domain.HistorySummaryData{Title: "Frieren", Subtitle: "S01", Strategy: domain.StrategyRemux},
		},
	})
	require.NoError(t, err)

	kinoKey, err := seedRepo.SaveCompletedKino(t.Context(), &domain.Kino{
		ID:          "kino-overview-only-1",
		TorrentHash: "kino-hash-1",
		Title:       "Dune",
		Year:        "2021",
		Mode:        string(domain.ModeManual),
		Applied:     true,
		SavePath:    t.TempDir(),
	}, &domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      "rev-kino-1",
		CompletedAt:   time.Now().UTC(),
		Category:      "movie",
		Summary:       domain.HistorySummaryData{Title: "Dune", Subtitle: "2021", Category: "movie"},
	})
	require.NoError(t, err)
	require.NoError(t, seedStore.Close())

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// «Обзор» открывается без навигации в «Загрузки» и «История».
	ovStatus, _, ovBody := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, ovStatus)
	require.Contains(t, ovBody, "не выполнен")
	require.Contains(t, ovBody, "перезапуск")
	ovDoc, err := goquery.NewDocumentFromReader(strings.NewReader(ovBody))
	require.NoError(t, err)
	require.Zero(t, ovDoc.Find(`a[href$="/downloads"], a[href$="/history"]`).Length())

	// Прямые GET/POST запросы остальных сценариев возвращают 503 без вызова сервисов и qBittorrent.
	for _, path := range []string{
		"/downloads",
		"/downloads/delete?type=kino&hash=kino-hash-1",
		"/anime/retry?hash=" + stagedHash,
		"/analysis?type=kino&hash=kino-hash-1",
		"/analysis/snapshot?type=kino&hash=kino-hash-1",
		"/history",
		"/history/kino/" + kinoKey.ID,
		"/history/kino/" + kinoKey.ID + "/report",
		"/history/kino/" + kinoKey.ID + "/confirm/forget",
	} {
		status, _, body := fetchHTTPText(t, baseURL+path)
		require.Equal(t, http.StatusServiceUnavailable, status, "GET %s", path)
		require.Contains(t, body, "Только Обзор", "GET %s", path)
	}
	for _, postPath := range []string{
		"/downloads/delete",
		"/anime/retry",
		"/analysis",
		"/analysis/apply",
		"/history/kino/" + kinoKey.ID + "/confirm/forget",
	} {
		status, body := postHTTPForm(t, baseURL+postPath, url.Values{"confirm": {"1"}, "revision": {"rev-kino-1"}})
		require.Equal(t, http.StatusServiceUnavailable, status, "POST %s", postPath)
		require.Contains(t, body, "Только Обзор", "POST %s", postPath)
	}

	cancel()
	require.NoError(t, waitFinished())

	// При неудачном стартовом входе восстановление финализаций не запускалось, стадия сохранена, лишних запросов не было.
	checkStore, err := db.New(fixture.history, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	defer func() { _ = checkStore.Close() }()
	checkRepo := db.NewRepository(checkStore, slog.New(slog.NewTextHandler(io.Discard, nil)))
	stagedAfter, err := checkRepo.GetRemuxFinalization(t.Context(), stagedHash)
	require.NoError(t, err)
	require.NotNil(t, stagedAfter)
	completedAnime, err := checkRepo.ListCompleted(t.Context(), domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, completedAnime)

	require.Equal(t, int32(1), logins.Load())
	require.Zero(t, unexpectedRequests.Load())
}

func TestRunFullWiring_RecoversRemuxFinalizationAndKeepsLocalHistoryAfterQBDisconnect(t *testing.T) {
	mediaRoot := t.TempDir()
	targetDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
	epPath := filepath.Join(targetDir, "Frieren - S01E01.mkv")
	require.NoError(t, os.MkdirAll(targetDir, 0o750))
	require.NoError(t, os.WriteFile(epPath, []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02, 0x03, 0x04}, 0o600))

	evidence, err := historyfs.New().Capture(t.Context(), &domain.HistoryScope{
		Root:      mediaRoot,
		MediaRoot: mediaRoot,
		Paths:     []domain.HistoryPath{{Path: epPath, Kind: domain.ArtifactRemuxEpisode}},
	})
	require.NoError(t, err)
	require.Len(t, evidence.Items, 1)
	require.Equal(t, domain.HistoryPathPresent, evidence.Items[0].State)

	const stagedHash = "staged-startup-ok"
	var qbInfoCalls atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testQBLoginPath:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok-session", Path: "/"})
			_, _ = io.WriteString(w, "Ok.")
		case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
			qbInfoCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"hash":%q,"name":"Frieren","category":"ani-raw","save_path":"/dl/ani-raw","tags":"zamazano","state":"uploading"}]`, stagedHash)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/torrents/categories":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected qBittorrent request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	qbClosed := false
	defer func() {
		if !qbClosed {
			qbServer.Close()
		}
	}()

	fixture := newCLIConfigFixture(t, qbServer.URL, false)
	// Обеспечиваем отсутствие mkvmerge в PATH — восстановление финализации не должно требовать mkvmerge.
	t.Setenv("PATH", t.TempDir())

	seedStore, err := db.New(fixture.history, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	seedRepo := db.NewRepository(seedStore, slog.New(slog.NewTextHandler(io.Discard, nil)))

	require.NoError(t, seedRepo.SaveAnime(t.Context(), &domain.Anime{
		ID:               "anime-rec-id",
		TorrentHash:      stagedHash,
		Title:            "Frieren",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             string(domain.ModeAuto),
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         "/dl/ani-raw",
		TargetPath:       targetDir,
	}))
	require.NoError(t, seedRepo.UpsertExternalArtifact(t.Context(), domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: stagedHash,
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    epPath,
		Identity:    evidence.Items[0].Identity,
	}))
	_, err = seedRepo.StageRemuxCompletion(t.Context(), &domain.RemuxCompletion{
		ID:          "stage-recover-startup",
		TorrentHash: stagedHash,
		Tag:         "zamazano",
		Fact: domain.EnrichmentFact{
			ReportVersion: domain.HistoryReportVersion,
			Revision:      "rev-rec-1",
			Category:      "ani-raw",
			Tag:           "zamazano",
			SourcePath:    "/dl/ani-raw",
			TargetPath:    targetDir,
			Summary: domain.HistorySummaryData{
				Title:           "Frieren",
				Subtitle:        "S01",
				Strategy:        domain.StrategyRemux,
				Category:        "ani-raw",
				RemuxTag:        "zamazano",
				BasePath:        targetDir,
				EpisodeCount:    1,
				FirstTargetName: "Frieren - S01E01.mkv",
				LastTargetName:  "Frieren - S01E01.mkv",
			},
			Files: []domain.HistoryFactFile{{
				Kind:     domain.ArtifactRemuxEpisode,
				Path:     epPath,
				Identity: evidence.Items[0].Identity,
			}},
			Scopes: []domain.HistoryScope{{
				Root:        mediaRoot,
				MediaRoot:   mediaRoot,
				PrivateDirs: []string{filepath.Dir(targetDir), targetDir},
			}},
		},
	})
	require.NoError(t, err)

	kinoDir := t.TempDir()
	kinoKey, err := seedRepo.SaveCompletedKino(t.Context(), &domain.Kino{
		ID:          "kino-local-1",
		TorrentHash: "kino-local-hash",
		Title:       "Inception",
		Year:        "2010",
		Mode:        string(domain.ModeManual),
		Applied:     true,
		SavePath:    kinoDir,
	}, &domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      "rev-kino-local",
		CompletedAt:   time.Now().UTC(),
		Category:      "movie",
		SourcePath:    kinoDir,
		TargetPath:    kinoDir,
		Summary:       domain.HistorySummaryData{Title: "Inception", Subtitle: "2010", Category: "movie", BasePath: kinoDir},
		Renames:       []domain.HistoryRename{{SourceName: "inception.mkv", TargetName: "Inception (2010).mkv"}},
	})
	require.NoError(t, err)
	require.NoError(t, seedStore.Close())

	port := reserveLoopbackPort(t)
	t.Setenv("WEB_PORT", strconv.Itoa(port))

	cancel, waitFinished := startRunUntilReady(t, fixture.log)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d/zamazka", port)

	// 1. «Обзор» и «Загрузки» содержат ссылку в «История».
	ovStatus, _, ovBody := fetchHTTPText(t, baseURL+"/")
	require.Equal(t, http.StatusOK, ovStatus)
	ovDoc, err := goquery.NewDocumentFromReader(strings.NewReader(ovBody))
	require.NoError(t, err)
	require.Equal(t, 1, ovDoc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())

	dlConnectedStatus, _, dlConnectedBody := fetchHTTPText(t, baseURL+"/downloads?type=kino")
	require.Equal(t, http.StatusOK, dlConnectedStatus)
	dlConnectedDoc, err := goquery.NewDocumentFromReader(strings.NewReader(dlConnectedBody))
	require.NoError(t, err)
	require.Equal(t, 1, dlConnectedDoc.Find(`nav[aria-label="Основная навигация"] a[href="/zamazka/history"]`).Length())

	// 2. Засеянная стадия переупаковки была завершена на старте без mkvmerge и появилась в истории аниме.
	animeHistStatus, _, animeHistBody := fetchHTTPText(t, baseURL+"/history?type=anime")
	require.Equal(t, http.StatusOK, animeHistStatus)
	require.Contains(t, animeHistBody, "Frieren")

	// 3. Обрываем связь с qBittorrent после успешного старта.
	qbServer.Close()
	qbClosed = true

	// Сетевой экран «Загрузки» сообщает ошибку подключения (не 503 «Только Обзор»).
	dlStatus, _, dlBody := fetchHTTPText(t, baseURL+"/downloads?type=kino")
	require.Equal(t, http.StatusOK, dlStatus)
	require.Contains(t, dlBody, "Не удалось подключиться к qBittorrent")

	// Локальные сценарии истории (список, сводка, выгрузка отчёта и «Забыть») продолжают работать без qBittorrent.
	kinoListStatus, _, kinoListBody := fetchHTTPText(t, baseURL+"/history?type=kino")
	require.Equal(t, http.StatusOK, kinoListStatus)
	require.Contains(t, kinoListBody, "Inception")

	detailStatus, _, detailBody := fetchHTTPText(t, baseURL+"/history/kino/"+kinoKey.ID)
	require.Equal(t, http.StatusOK, detailStatus)
	require.Contains(t, detailBody, "Inception")

	reportStatus, reportHeaders, reportBody := fetchHTTPText(t, baseURL+"/history/kino/"+kinoKey.ID+"/report")
	require.Equal(t, http.StatusOK, reportStatus)
	require.Equal(t, "no-store", reportHeaders.Get("Cache-Control"))
	var rep domain.HistoryReport
	require.NoError(t, json.Unmarshal([]byte(reportBody), &rep))
	require.Equal(t, "Inception", rep.Title)
	assertCLINoSecrets(t, reportBody, nil, cliEnvPassword, cliFilePassword, "cli-test-user")

	confirmStatus, _, confirmBody := fetchHTTPText(t, baseURL+"/history/kino/"+kinoKey.ID+"/confirm/forget")
	require.Equal(t, http.StatusOK, confirmStatus)
	require.Contains(t, confirmBody, "не будут удалены")

	forgetStatus, forgetBody := postHTTPForm(t, baseURL+"/history/kino/"+kinoKey.ID+"/confirm/forget", url.Values{
		"confirm":  {"1"},
		"revision": {"rev-kino-local"},
	})
	require.Equal(t, http.StatusOK, forgetStatus)
	require.Contains(t, forgetBody, "Операция выполнена")

	afterForgetStatus, _, afterForgetBody := fetchHTTPText(t, baseURL+"/history?type=kino")
	require.Equal(t, http.StatusOK, afterForgetStatus)
	require.NotContains(t, afterForgetBody, "Inception")

	// Файл на диске для «Забыть» и восстановленный MKV остались нетронутыми.
	_, epErr := os.Stat(epPath)
	require.NoError(t, epErr)
	require.GreaterOrEqual(t, qbInfoCalls.Load(), int32(1))

	cancel()
	require.NoError(t, waitFinished())
}
