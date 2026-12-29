package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func newAnimeTestHandler(t *testing.T, svc AnimeAnalysisService, apply AnimeApplyHandler) http.Handler {
	t.Helper()

	h, err := NewHandler("/zamazka", Dependencies{
		AnimeAnalysis:     svc,
		AnimeApplyHandler: apply,
	})
	require.NoError(t, err)
	return h
}

func TestAnimeAnalysisGet_ThreeStatesAndScreenMap(t *testing.T) {
	t.Parallel()

	const (
		hashOK   = "ok"
		hashConf = "conf"
	)

	svc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			switch req.TorrentHash {
			case hashOK:
				return domain.AnimeAnalysisResult{
					State:               domain.AnimeAnalysisStateSuccess,
					TorrentHash:         "ok",
					TorrentName:         "One Punch Man TV-2",
					Category:            "ani-raw",
					TotalSize:           8192,
					TotalFiles:          6,
					IsIncomplete:        true,
					DefaultStrategy:     domain.StrategyRemux,
					Title:               "One Punch Man",
					Season:              "2",
					SeasonCode:          "S02",
					MatchedStrategyName: "AnimeGroup",
					MatchedPattern:      "[%g] %t S%s ep.%e%*",
					EditablePattern:     "[%g] %t S%s ep.%e%*",
					SampleFile:          "One Punch Man TV-2/[anti-raws] One Punch Man S02 ep.01.mkv",
					PosterFile:          "One Punch Man TV-2/poster.jpg",
					ExtraFiles: []domain.AnimeFileEntry{
						{Path: "One Punch Man TV-2/extra/NCOP.mkv", Size: 512, Role: domain.AnimeFileRoleExtra},
						{Path: "One Punch Man TV-2/extra/NCED.mkv", Size: 512, Role: domain.AnimeFileRoleExtra},
					},
					FontFiles: []domain.AnimeFileEntry{
						{Path: "One Punch Man TV-2/Fonts/Main.ttf", Size: 128, Role: domain.AnimeFileRoleFont},
					},
					VoiceGroups: []domain.AnimeGroupSummary{
						{Kind: domain.AnimeTrackKindAudio, Name: "SHIZA Project", Enabled: true, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
						{Kind: domain.AnimeTrackKindAudio, Name: "AniPlague", Enabled: true, Order: 2, CoverageCount: 2, TotalEpisodes: 2},
					},
					SubtitleGroups: []domain.AnimeGroupSummary{
						{Kind: domain.AnimeTrackKindSubtitles, Name: "Crunchyroll", Enabled: true, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
					},
					AllFiles: []domain.AnimeFileEntry{
						{Path: "One Punch Man TV-2/ep.01.mkv", Size: 3000, Role: domain.AnimeFileRoleMain},
						{Path: "One Punch Man TV-2/ep.02.mkv", Size: 3000, Role: domain.AnimeFileRoleMain},
						{Path: "One Punch Man TV-2/extra/NCOP.mkv", Size: 512, Role: domain.AnimeFileRoleExtra},
						{Path: "One Punch Man TV-2/extra/NCED.mkv", Size: 512, Role: domain.AnimeFileRoleExtra},
						{Path: "One Punch Man TV-2/poster.jpg", Size: 64, Role: domain.AnimeFileRolePoster},
						{Path: "One Punch Man TV-2/readme.txt", Size: 32, Role: domain.AnimeFileRoleIgnoredNonMedia},
					},
					Warnings:                  []string{"Загрузка ещё не завершена (неполный прогресс)"},
					HasIncompleteRemuxHistory: true,
					ReusableEpisodesCount:     1,
					BuildEpisodesCount:        1,
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash:               "ok",
						Title:                     "One Punch Man",
						SeasonCode:                "S02",
						DefaultStrategy:           domain.StrategyRemux,
						MatchedPattern:            "[%g] %t S%s ep.%e%*",
						FirstTargetName:           "One Punch Man - S02E01.mkv",
						LastTargetName:            "One Punch Man - S02E02.mkv",
						RangeSummary:              "One Punch Man - S02E01.mkv ... One Punch Man - S02E02.mkv",
						HasIncompleteRemuxHistory: true,
						ReusableEpisodesCount:     1,
						BuildEpisodesCount:        1,
						PosterFile:                "One Punch Man TV-2/poster.jpg",
						ExtraFiles:                []string{"One Punch Man TV-2/extra/NCOP.mkv", "One Punch Man TV-2/extra/NCED.mkv"},
						FontFiles:                 []string{"One Punch Man TV-2/Fonts/Main.ttf"},
						SelectedVoiceGroups:       []string{"SHIZA Project", "AniPlague"},
						SelectedSubtitleGroups:    []string{"Crunchyroll"},
						Episodes: []domain.AnimeEpisodePlan{
							{
								EpisodeNumber:   1,
								EpisodeCode:     "E01",
								VideoSourcePath: "One Punch Man TV-2/ep.01.mkv",
								RemuxTargetName: "One Punch Man - S02E01.mkv",
								FlatVideoTarget: "One Punch Man - S02E01.mkv",
								RemuxStatus:     domain.AnimeEpisodeRemuxStatusReuseReady,
								ReuseReady:      true,
								Tracks: []domain.AnimeEpisodeTrackPlan{
									{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA Project", Language: "ru", SourcePath: "RUS Sound/SHIZA Project/ep.01.mka"},
								},
							},
							{
								EpisodeNumber:   2,
								EpisodeCode:     "E02",
								VideoSourcePath: "One Punch Man TV-2/ep.02.mkv",
								RemuxTargetName: "One Punch Man - S02E02.mkv",
								FlatVideoTarget: "One Punch Man - S02E02.mkv",
								RemuxStatus:     domain.AnimeEpisodeRemuxStatusNeedsBuild,
								ReuseReady:      false,
							},
						},
					},
				}, nil
			case hashConf:
				return domain.AnimeAnalysisResult{
					State:           domain.AnimeAnalysisStateConflicts,
					TorrentHash:     "conf",
					TorrentName:     "One Punch Man Conflicts",
					Category:        "ani-raw",
					TotalSize:       10240,
					TotalFiles:      7,
					DefaultStrategy: domain.StrategyFlatRename,
					Title:           "One Punch Man",
					Season:          "2",
					SeasonCode:      "S02",
					MatchedPattern:  "%* S%s ep.%e%*",
					EditablePattern: "%* S%s ep.%e%*",
					SampleFile:      "RUS/[anti-raws]One Punch Man S2 ep.01[BDRemux].mkv",
					Conflicts:       []string{"Для эпизода E01 найдено 3 видеофайла", "Пропущен эпизод E02"},
					Warnings:        []string{"Параметры сборки изменились для E01 — требуется пересборка."},
					VoiceGroups: []domain.AnimeGroupSummary{
						{
							Kind:                  domain.AnimeTrackKindAudio,
							Name:                  "AniPlague",
							Enabled:               true,
							Order:                 1,
							CoverageCount:         1,
							TotalEpisodes:         2,
							MissingEpisodeNumbers: []int{3},
						},
					},
					SubtitleGroups: []domain.AnimeGroupSummary{
						{
							Kind:          domain.AnimeTrackKindSubtitles,
							Name:          "Cafesubs",
							Enabled:       false,
							Order:         1,
							CoverageCount: 2,
							TotalEpisodes: 2,
						},
					},
					ConflictGroups: []domain.AnimeEpisodeConflictGroup{
						{
							EpisodeNumber: 1,
							EpisodeCode:   "E01",
							SelectedMain:  "ep.01[BDRemux].mkv",
							TargetName:    "One Punch Man - S02E01.mkv",
							HasConflict:   true,
							Videos: []domain.AnimeFileEntry{
								{Path: "ep.01[BDRemux].mkv", Size: 4000, Role: domain.AnimeFileRoleMain},
								{Path: "ep.01 alt.mkv", Size: 2500, Role: domain.AnimeFileRoleExtra},
								{Path: "ep.01 sample.mkv", Size: 500, Role: domain.AnimeFileRoleSkip},
							},
							VideoRoles: map[string]domain.AnimeVideoRole{
								"ep.01[BDRemux].mkv": domain.AnimeVideoRoleMain,
								"ep.01 alt.mkv":      domain.AnimeVideoRoleExtra,
								"ep.01 sample.mkv":   domain.AnimeVideoRoleSkip,
							},
						},
					},
					MissingEpisodes: []int{2},
					UnmatchedTracks: []domain.AnimeFileEntry{
						{Path: "RUS Sound/SHIZA Project/ep.99.mka", Size: 100, Role: domain.AnimeFileRoleUnmatchedTrack, GroupName: "SHIZA Project", TrackKind: domain.AnimeTrackKindAudio},
					},
					UnrecognizedMedia: []domain.AnimeFileEntry{
						{Path: "Unknown/bonus_weird.mkv", Size: 200, Role: domain.AnimeFileRoleUnrecognized},
					},
					HasIncompleteRemuxHistory: true,
					ReusableEpisodesCount:     0,
					BuildEpisodesCount:        2,
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash:               "conf",
						Title:                     "One Punch Man",
						SeasonCode:                "S02",
						DefaultStrategy:           domain.StrategyFlatRename,
						MatchedPattern:            "%* S%s ep.%e%*",
						FirstTargetName:           "One Punch Man - S02E01.mkv",
						LastTargetName:            "One Punch Man - S02E03.mkv",
						RangeSummary:              "One Punch Man - S02E01.mkv ... One Punch Man - S02E03.mkv",
						PartialAssembly:           true,
						HasIncompleteRemuxHistory: true,
						ReusableEpisodesCount:     0,
						BuildEpisodesCount:        2,
						MissingEpisodes:           []int{2},
						Episodes: []domain.AnimeEpisodePlan{
							{
								EpisodeNumber:   1,
								EpisodeCode:     "E01",
								VideoSourcePath: "ep.01[BDRemux].mkv",
								RemuxTargetName: "One Punch Man - S02E01.mkv",
								FlatVideoTarget: "One Punch Man - S02E01.mkv",
								RemuxStatus:     domain.AnimeEpisodeRemuxStatusNeedsRebuild,
								ReuseReady:      false,
							},
						},
					},
				}, nil
			case "blocked":
				return domain.AnimeAnalysisResult{
					State:                 domain.AnimeAnalysisStateConflicts,
					TorrentHash:           "blocked",
					TorrentName:           "No Title Anime",
					Category:              "ani-raw",
					TotalFiles:            2,
					DefaultStrategy:       domain.StrategyRemux,
					EditablePattern:       "%* - %e",
					SampleFile:            "ep.01.mkv",
					Conflicts:             []string{"Не удалось определить название аниме."},
					PlanUnavailableReason: "Укажите название аниме, чтобы сформировать итоговые имена Jellyfin.",
				}, nil
			default:
				return domain.AnimeAnalysisResult{
					State:                 domain.AnimeAnalysisStateUnrecognized,
					TorrentHash:           "unrec",
					TorrentName:           "[SubsPlease] Mystery Anime (01-12)",
					Category:              "ani-raw",
					TotalFiles:            12,
					DefaultStrategy:       domain.StrategyRemux,
					EditablePattern:       "[%g] %t - %e%*",
					SampleFile:            "Subs/[SubsPlease] Mystery Anime - 01 [1080p].mkv",
					Warnings:              []string{"Ни один настроенный паттерн имён файлов не подошёл."},
					PlanUnavailableReason: "Ни один настроенный паттерн имён файлов не подошёл.",
					AllFiles: []domain.AnimeFileEntry{
						{Path: "Subs/[SubsPlease] Mystery Anime - 01 [1080p].mkv", Size: 2048, Role: domain.AnimeFileRoleUnrecognized},
					},
				}, nil
			}
		},
	}

	h := newAnimeTestHandler(t, svc, nil)

	t.Run("success state renders screen-map header, plan, MKV reuse summary, groups, and placeholders", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=ok", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 0, doc.Find("script").Length())
		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
		headerText := doc.Find("header.nested-header").Text()
		require.Contains(t, headerText, "Анализ аниме")
		require.NotContains(t, headerText, "One Punch Man TV-2")
		require.Equal(t, "/zamazka/downloads?type=anime", doc.Find(`header a[href="/zamazka/downloads?type=anime"]`).AttrOr("href", ""))

		statusText := doc.Find(`[data-state="success"]`).Text()
		require.Contains(t, statusText, "Распознано")
		require.Equal(t, "Распознано", strings.TrimSpace(doc.Find(`[data-state="success"] .tag.is-success`).Text()))
		require.Contains(t, statusText, "One Punch Man TV-2")
		require.Contains(t, statusText, "не завершена")

		pageText := doc.Text()
		require.Contains(t, pageText, "План обогащения")
		require.Contains(t, pageText, "One Punch Man")
		require.Contains(t, pageText, "S02")
		require.Contains(t, pageText, "ani-raw")
		require.Contains(t, pageText, "remux")
		require.Contains(t, pageText, "poster.jpg")
		require.Contains(t, pageText, "One Punch Man - S02E01.mkv")
		require.Contains(t, pageText, "One Punch Man - S02E02.mkv")
		require.NotContains(t, pageText, "1-й:")
		require.NotContains(t, pageText, "Последний:")
		require.Contains(t, pageText, "переиспользованию")
		require.Contains(t, pageText, "Готов к переиспользованию")
		require.Contains(t, pageText, "Требуется сборка")
		require.Contains(t, pageText, "NCOP.mkv")
		require.Contains(t, pageText, "Main.ttf")
		require.Contains(t, pageText, "readme.txt")

		require.Equal(t, 1, doc.Find(`details`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="1"]`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Length())

		// Voice and subtitle groups inside main form
		mainForm := doc.Find(`form[action="/zamazka/analysis"]`)
		require.Equal(t, 1, mainForm.Length())
		require.Equal(t, "SHIZA Project", mainForm.Find(`input[name="voice_group_name_0"]`).AttrOr("value", ""))
		_, voice0Checked := mainForm.Find(`input[type="checkbox"][name="voice_group_enabled_0"]`).Attr("checked")
		require.True(t, voice0Checked)
		require.Equal(t, "1", mainForm.Find(`input[type="number"][name="voice_group_order_0"]`).AttrOr("value", ""))
		require.Equal(t, "Crunchyroll", mainForm.Find(`input[name="sub_group_name_0"]`).AttrOr("value", ""))
		require.Contains(t, mainForm.Text(), "SHIZA Project")
		require.Contains(t, mainForm.Text(), "AniPlague")
		require.Contains(t, mainForm.Text(), "Crunchyroll")
		require.Contains(t, mainForm.Text(), "2 из 2")

		// Manual edit inputs and placeholders
		require.Equal(t, "[%g] %t S%s ep.%e%*", mainForm.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, "One Punch Man", mainForm.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "2", mainForm.Find(`input[name="season"]`).AttrOr("value", ""))
		for _, ph := range []string{"%t", "%s", "%e", "%g", "%v", "%*"} {
			require.Contains(t, mainForm.Text(), ph)
		}

		require.Equal(t, "/zamazka/analysis/snapshot?type=anime&hash=ok", doc.Find(`a[href="/zamazka/analysis/snapshot?type=anime&hash=ok"]`).AttrOr("href", ""))
	})

	t.Run("conflicts state renders disputed video roles, missing episodes, dropped items, and group coverage", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=conf", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="conflicts"]`).Length())
		require.Contains(t, doc.Find(`[data-state="conflicts"]`).Text(), "Нестыковки")
		require.Contains(t, doc.Text(), "flat_rename")
		require.Contains(t, doc.Text(), "Требуется пересборка")
		require.Contains(t, doc.Text(), "1 из 2")
		require.Contains(t, doc.Text(), "E03")
		_, sub0Checked := doc.Find(`input[type="checkbox"][name="sub_group_enabled_0"]`).Attr("checked")
		require.False(t, sub0Checked)

		require.Equal(t, "1", doc.Find(`input[name="ep_num_0"]`).AttrOr("value", ""))
		require.Equal(t, "ep.01[BDRemux].mkv", doc.Find(`input[name="ep_0_path_0"]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_0"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "extra", doc.Find(`select[name="ep_0_role_1"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "skip", doc.Find(`select[name="ep_0_role_2"] option[selected]`).AttrOr("value", ""))

		pageText := doc.Text()
		require.Contains(t, pageText, "E02")
		require.Contains(t, pageText, "RUS Sound/SHIZA Project/ep.99.mka")
		require.Contains(t, pageText, "Unknown/bonus_weird.mkv")
		require.Contains(t, pageText, "RUS/[anti-raws]One Punch Man S2 ep.01[BDRemux].mkv")
		require.Contains(t, doc.Find(`form[action="/zamazka/analysis/apply"] button[name="dry_run"][value="0"]`).Text(), "Применить частичную сборку")
	})

	t.Run("blocked plan hides apply form and shows PlanUnavailableReason", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=blocked", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="conflicts"]`).Length())
		require.Contains(t, doc.Text(), "Укажите название аниме")
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
	})

	t.Run("unrecognized state hides apply form, shows sample path and default pattern", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=unrec", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[data-state="unrecognized"]`).Length())
		require.Contains(t, doc.Find(`[data-state="unrecognized"]`).Text(), "Не распознано")
		require.Contains(t, doc.Text(), "Ни один настроенный паттерн имён файлов не подошёл")
		require.Equal(t, "[%g] %t - %e%*", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Contains(t, doc.Text(), "Subs/[SubsPlease] Mystery Anime - 01 [1080p].mkv")
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
		require.Equal(t, "/zamazka/analysis/snapshot?type=anime&hash=unrec", doc.Find(`a[href="/zamazka/analysis/snapshot?type=anime&hash=unrec"]`).AttrOr("href", ""))
	})
}

func TestAnimeAnalysisGet_ErrorsAndUnavailable(t *testing.T) {
	t.Parallel()

	const hashUnavail = "unavail"

	svc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			switch req.TorrentHash {
			case hashUnavail:
				return domain.AnimeAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
			case "missing":
				return domain.AnimeAnalysisResult{}, fmt.Errorf("wrapped: %w", domain.ErrAnalysisDownloadNotFound)
			default:
				return domain.AnimeAnalysisResult{}, errors.New("unexpected internal failure")
			}
		},
	}

	h := newAnimeTestHandler(t, svc, nil)

	t.Run("503 on qBittorrent unavailable with retry and back links and no plan", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=unavail", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 0, doc.Find(".app-bottom-nav").Length())
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "qBittorrent")
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/analysis?type=anime&hash=unavail"]`).Length())
		require.Equal(t, 1, doc.Find(`header a[href="/zamazka/downloads?type=anime"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/downloads?type=anime"]`).Length())
		require.NotContains(t, doc.Text(), "План обогащения")
	})

	t.Run("404 on missing download without retry link and without plan", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=missing", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotFound, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "не найдена")
		require.Equal(t, 0, doc.Find(`[role="alert"] a[href="/zamazka/analysis?type=anime&hash=missing"]`).Length())
		require.Equal(t, 1, doc.Find(`header a[href="/zamazka/downloads?type=anime"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/downloads?type=anime"]`).Length())
		require.NotContains(t, doc.Text(), "План обогащения")
	})

	t.Run("500 on unexpected error with retry and back links and no plan", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=boom", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Equal(t, 1, doc.Find(`[role="alert"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/analysis?type=anime&hash=boom"]`).Length())
		require.Equal(t, 1, doc.Find(`[role="alert"] a[href="/zamazka/downloads?type=anime"]`).Length())
		require.NotContains(t, doc.Text(), "План обогащения")
	})

	t.Run("501 when AnimeAnalysis service is nil", func(t *testing.T) {
		t.Parallel()

		nilHandler, err := NewHandler("/zamazka", Dependencies{
			Downloads: &stubDownloadsService{},
		})
		require.NoError(t, err)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=a1", http.NoBody)
		rec := httptest.NewRecorder()
		nilHandler.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotImplemented, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`header a[href="/zamazka/downloads?type=anime"]`).Length())
		require.Equal(t, 1, doc.Find(`section a[href="/zamazka/downloads?type=anime"]`).Length())
	})
}

func TestAnimeAnalysisPost_RecalculateGroupsRolesAndValidation422(t *testing.T) {
	t.Parallel()

	baseResult := func() domain.AnimeAnalysisResult {
		return domain.AnimeAnalysisResult{
			State:               domain.AnimeAnalysisStateConflicts,
			TorrentHash:         "conf12345678",
			TorrentName:         "One Punch Man TV-2",
			Category:            "ani-raw",
			TotalSize:           10240,
			TotalFiles:          6,
			DefaultStrategy:     domain.StrategyRemux,
			Title:               "One Punch Man",
			Season:              "2",
			SeasonCode:          "S02",
			MatchedStrategyName: "AnimeGroup",
			MatchedPattern:      "[%g] %t S%s ep.%e%*",
			EditablePattern:     "[%g] %t S%s ep.%e%*",
			SampleFile:          "RUS/[anti-raws]One Punch Man S2 ep.01[BDRemux].mkv",
			PosterFile:          "poster.jpg",
			VoiceGroups: []domain.AnimeGroupSummary{
				{Kind: domain.AnimeTrackKindAudio, Name: "SHIZA Project", Enabled: true, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
				{Kind: domain.AnimeTrackKindAudio, Name: "AniPlague", Enabled: true, Order: 2, CoverageCount: 2, TotalEpisodes: 2},
			},
			SubtitleGroups: []domain.AnimeGroupSummary{
				{Kind: domain.AnimeTrackKindSubtitles, Name: "Crunchyroll", Enabled: false, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
				{Kind: domain.AnimeTrackKindSubtitles, Name: "Cafesubs", Enabled: true, Order: 2, CoverageCount: 2, TotalEpisodes: 2},
			},
			ConflictGroups: []domain.AnimeEpisodeConflictGroup{
				{
					EpisodeNumber: 1,
					EpisodeCode:   "E01",
					SelectedMain:  "ep.01[BDRemux].mkv",
					TargetName:    "One Punch Man - S02E01.mkv",
					HasConflict:   true,
					Videos: []domain.AnimeFileEntry{
						{Path: "ep.01[BDRemux].mkv", Size: 4000, Role: domain.AnimeFileRoleMain},
						{Path: "ep.01 alt.mkv", Size: 2500, Role: domain.AnimeFileRoleExtra},
						{Path: "ep.01 sample.mkv", Size: 500, Role: domain.AnimeFileRoleSkip},
					},
					VideoRoles: map[string]domain.AnimeVideoRole{
						"ep.01[BDRemux].mkv": domain.AnimeVideoRoleMain,
						"ep.01 alt.mkv":      domain.AnimeVideoRoleExtra,
						"ep.01 sample.mkv":   domain.AnimeVideoRoleSkip,
					},
				},
			},
		}
	}

	var lastReq domain.AnimeAnalysisRequest
	svc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			lastReq = req
			if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
				return domain.AnimeAnalysisResult{}, domain.ErrAnalysisEmptyPattern
			}
			for _, sel := range req.EpisodeSelections {
				mainCount := 0
				for _, v := range sel.Videos {
					if v.Role == domain.AnimeVideoRoleMain {
						mainCount++
					}
				}
				if mainCount > 1 {
					return domain.AnimeAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
				}
			}

			res := baseResult()
			if !req.ManualSubmitted {
				return res, nil
			}

			res.State = domain.AnimeAnalysisStateConflicts
			res.Title = req.Title
			res.Season = req.Season
			res.SeasonCode = "S0" + req.Season
			res.MatchedPattern = req.Pattern
			res.EditablePattern = req.Pattern
			res.HasIncompleteRemuxHistory = true
			res.ReusableEpisodesCount = 1
			res.BuildEpisodesCount = 1
			res.Warnings = []string{"Состав дорожек для E01 изменился — требуется пересборка."}
			res.VoiceGroups = []domain.AnimeGroupSummary{
				{Kind: domain.AnimeTrackKindAudio, Name: "AniPlague", Enabled: true, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
				{Kind: domain.AnimeTrackKindAudio, Name: "SHIZA Project", Enabled: false, Order: 2, CoverageCount: 2, TotalEpisodes: 2},
			}
			res.SubtitleGroups = []domain.AnimeGroupSummary{
				{Kind: domain.AnimeTrackKindSubtitles, Name: "Crunchyroll", Enabled: true, Order: 1, CoverageCount: 2, TotalEpisodes: 2},
				{Kind: domain.AnimeTrackKindSubtitles, Name: "Cafesubs", Enabled: false, Order: 2, CoverageCount: 2, TotalEpisodes: 2},
			}
			res.ConflictGroups[0].SelectedMain = "ep.01 alt.mkv"
			res.ConflictGroups[0].TargetName = req.Title + " - S0" + req.Season + "E01.mkv"
			res.ConflictGroups[0].VideoRoles = map[string]domain.AnimeVideoRole{
				"ep.01[BDRemux].mkv": domain.AnimeVideoRoleExtra,
				"ep.01 alt.mkv":      domain.AnimeVideoRoleMain,
				"ep.01 sample.mkv":   domain.AnimeVideoRoleSkip,
			}
			res.Plan = &domain.AnimeEnrichmentPlan{
				TorrentHash:               req.TorrentHash,
				Title:                     req.Title,
				SeasonCode:                res.SeasonCode,
				DefaultStrategy:           domain.StrategyRemux,
				MatchedPattern:            req.Pattern,
				FirstTargetName:           req.Title + " - S0" + req.Season + "E01.mkv",
				LastTargetName:            req.Title + " - S0" + req.Season + "E02.mkv",
				RangeSummary:              req.Title + " - S0" + req.Season + "E01.mkv ... " + req.Title + " - S0" + req.Season + "E02.mkv",
				HasIncompleteRemuxHistory: true,
				ReusableEpisodesCount:     1,
				BuildEpisodesCount:        1,
				PosterFile:                "poster.jpg",
				ExtraFiles:                []string{"ep.01[BDRemux].mkv"},
				SelectedVoiceGroups:       []string{"AniPlague"},
				SelectedSubtitleGroups:    []string{"Crunchyroll"},
				Episodes: []domain.AnimeEpisodePlan{
					{
						EpisodeNumber:   1,
						EpisodeCode:     "E01",
						VideoSourcePath: "ep.01 alt.mkv",
						RemuxTargetName: req.Title + " - S0" + req.Season + "E01.mkv",
						RemuxStatus:     domain.AnimeEpisodeRemuxStatusNeedsRebuild,
						ReuseReady:      false,
						Tracks: []domain.AnimeEpisodeTrackPlan{
							{Kind: domain.AnimeTrackKindAudio, Group: "AniPlague", Language: "ru", SourcePath: "RUS/AniPlague/ep.01.mka"},
						},
					},
					{
						EpisodeNumber:   2,
						EpisodeCode:     "E02",
						VideoSourcePath: "ep.02.mkv",
						RemuxTargetName: req.Title + " - S0" + req.Season + "E02.mkv",
						RemuxStatus:     domain.AnimeEpisodeRemuxStatusReuseReady,
						ReuseReady:      true,
					},
				},
			}
			return res, nil
		},
	}

	h := newAnimeTestHandler(t, svc, nil)

	t.Run("recalculates with manual fields, group reorder/toggle, video roles, MKV reuse, apply hidden fields, and snapshot URL", func(t *testing.T) {
		form := url.Values{
			"type":                  {"anime"},
			"hash":                  {"conf12345678"},
			"pattern":               {"%t - S%sE%e [%g]"},
			"title":                 {"One Punch Man Custom"},
			"season":                {"3"},
			"voice_group_name_0":    {"SHIZA Project"},
			"voice_group_order_0":   {"2"},
			"voice_group_name_1":    {"AniPlague"},
			"voice_group_enabled_1": {"1"},
			"voice_group_order_1":   {"1"},
			"sub_group_name_0":      {"Crunchyroll"},
			"sub_group_enabled_0":   {"1"},
			"sub_group_order_0":     {"1"},
			"sub_group_name_1":      {"Cafesubs"},
			"sub_group_order_1":     {"2"},
			"ep_num_0":              {"1"},
			"ep_0_path_0":           {"ep.01[BDRemux].mkv"},
			"ep_0_role_0":           {"extra"},
			"ep_0_path_1":           {"ep.01 alt.mkv"},
			"ep_0_role_1":           {"main"},
			"ep_0_path_2":           {"ep.01 sample.mkv"},
			"ep_0_role_2":           {"skip"},
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.True(t, lastReq.ManualSubmitted)
		require.Equal(t, "%t - S%sE%e [%g]", lastReq.Pattern)
		require.Equal(t, "One Punch Man Custom", lastReq.Title)
		require.Equal(t, "3", lastReq.Season)
		require.Equal(t, []domain.AnimeGroupPreference{
			{Name: "SHIZA Project", Enabled: false, Order: 2},
			{Name: "AniPlague", Enabled: true, Order: 1},
		}, lastReq.VoiceGroups)
		require.Equal(t, []domain.AnimeGroupPreference{
			{Name: "Crunchyroll", Enabled: true, Order: 1},
			{Name: "Cafesubs", Enabled: false, Order: 2},
		}, lastReq.SubtitleGroups)
		require.Equal(t, []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "ep.01[BDRemux].mkv", Role: domain.AnimeVideoRoleExtra},
					{Path: "ep.01 alt.mkv", Role: domain.AnimeVideoRoleMain},
					{Path: "ep.01 sample.mkv", Role: domain.AnimeVideoRoleSkip},
				},
			},
		}, lastReq.EpisodeSelections)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		pageText := doc.Text()
		require.Contains(t, pageText, "One Punch Man Custom - S03E01.mkv")
		require.Contains(t, pageText, "One Punch Man Custom - S03E02.mkv")
		require.Contains(t, pageText, "Требуется пересборка")
		require.Contains(t, pageText, "Готов к переиспользованию")
		require.Contains(t, pageText, "Состав дорожек для E01 изменился")

		// Updated group order and checkbox state in form
		recalcForm := doc.Find(`form[action="/zamazka/analysis"]`)
		require.Equal(t, "AniPlague", recalcForm.Find(`input[name="voice_group_name_0"]`).AttrOr("value", ""))
		_, aniChecked := recalcForm.Find(`input[name="voice_group_enabled_0"]`).Attr("checked")
		require.True(t, aniChecked)
		require.Equal(t, "SHIZA Project", recalcForm.Find(`input[name="voice_group_name_1"]`).AttrOr("value", ""))
		_, shizaChecked := recalcForm.Find(`input[name="voice_group_enabled_1"]`).Attr("checked")
		require.False(t, shizaChecked)

		// Apply form uses multipart/form-data with plan_json and omits duplicate hidden fields
		applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
		require.Equal(t, 1, applyForm.Length())
		require.Equal(t, "multipart/form-data", applyForm.AttrOr("enctype", ""))
		rawPlan := applyForm.Find(`input[name="plan_json"]`).AttrOr("value", "")
		require.NotEmpty(t, rawPlan)
		var applyPlan domain.AnimeEnrichmentPlan
		require.NoError(t, json.Unmarshal([]byte(rawPlan), &applyPlan))
		require.Equal(t, "One Punch Man Custom", applyPlan.Title)
		require.Equal(t, "S03", applyPlan.SeasonCode)
		require.Equal(t, "%t - S%sE%e [%g]", applyPlan.MatchedPattern)
		require.Equal(t, []string{"AniPlague"}, applyPlan.SelectedVoiceGroups)
		require.Equal(t, []string{"Crunchyroll"}, applyPlan.SelectedSubtitleGroups)
		require.Equal(t, []string{"ep.01[BDRemux].mkv"}, applyPlan.ExtraFiles)
		require.Equal(t, "ep.01 alt.mkv", applyPlan.Episodes[0].VideoSourcePath)
		require.Equal(t, 0, applyForm.Find(`input[name="manual"]`).Length())
		require.Equal(t, 0, applyForm.Find(`input[name="pattern"]`).Length())
		require.Equal(t, 0, applyForm.Find(`input[name="voice_group_name_0"]`).Length())
		require.Equal(t, 0, applyForm.Find(`input[name="sub_group_name_0"]`).Length())
		require.Equal(t, 0, applyForm.Find(`input[name="ep_0_role_0"]`).Length())

		// Snapshot URL carries manual params, groups, and video roles
		snapHref := doc.Find(`a[href*="/zamazka/analysis/snapshot"]`).AttrOr("href", "")
		require.NotEmpty(t, snapHref)
		parsedURL, err := url.Parse(snapHref)
		require.NoError(t, err)
		q := parsedURL.Query()
		require.Equal(t, "anime", q.Get("type"))
		require.Equal(t, "1", q.Get("manual"))
		require.Equal(t, "%t - S%sE%e [%g]", q.Get("pattern"))
		require.Equal(t, "One Punch Man Custom", q.Get("title"))
		require.Equal(t, "3", q.Get("season"))
		require.Equal(t, []string{"0:2:SHIZA Project", "1:1:AniPlague"}, q["vg"])
		require.Equal(t, []string{"1:1:Crunchyroll", "0:2:Cafesubs"}, q["sg"])
		require.Equal(t, []string{"1:extra:ep.01[BDRemux].mkv", "1:main:ep.01 alt.mkv", "1:skip:ep.01 sample.mkv"}, q["ep_role"])
	})

	t.Run("422 on empty pattern preserves title, season, group preferences, and conflict video roles", func(t *testing.T) {
		form := url.Values{
			"type":                  {"anime"},
			"hash":                  {"conf12345678"},
			"pattern":               {"   "},
			"title":                 {"Kept Title"},
			"season":                {"4"},
			"voice_group_name_0":    {"SHIZA Project"},
			"voice_group_order_0":   {"5"},
			"voice_group_name_1":    {"AniPlague"},
			"voice_group_enabled_1": {"1"},
			"voice_group_order_1":   {"1"},
			"sub_group_name_0":      {"Crunchyroll"},
			"sub_group_enabled_0":   {"1"},
			"sub_group_order_0":     {"3"},
			"ep_num_0":              {"1"},
			"ep_0_path_0":           {"ep.01[BDRemux].mkv"},
			"ep_0_role_0":           {"extra"},
			"ep_0_path_1":           {"ep.01 alt.mkv"},
			"ep_0_role_1":           {"main"},
			"ep_0_path_2":           {"ep.01 sample.mkv"},
			"ep_0_role_2":           {"skip"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "паттерн")
		require.Equal(t, "", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, "Kept Title", doc.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "4", doc.Find(`input[name="season"]`).AttrOr("value", ""))

		_, shizaChecked := doc.Find(`input[name="voice_group_enabled_0"]`).Attr("checked")
		require.False(t, shizaChecked)
		require.Equal(t, "5", doc.Find(`input[name="voice_group_order_0"]`).AttrOr("value", ""))
		_, aniChecked := doc.Find(`input[name="voice_group_enabled_1"]`).Attr("checked")
		require.True(t, aniChecked)
		require.Equal(t, "1", doc.Find(`input[name="voice_group_order_1"]`).AttrOr("value", ""))

		_, crunchyChecked := doc.Find(`input[name="sub_group_enabled_0"]`).Attr("checked")
		require.True(t, crunchyChecked)
		require.Equal(t, "3", doc.Find(`input[name="sub_group_order_0"]`).AttrOr("value", ""))

		require.Equal(t, "extra", doc.Find(`select[name="ep_0_role_0"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_1"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "skip", doc.Find(`select[name="ep_0_role_2"] option[selected]`).AttrOr("value", ""))
	})

	t.Run("422 on multiple main videos for one episode preserves all main selections and inputs", func(t *testing.T) {
		form := url.Values{
			"type":                  {"anime"},
			"hash":                  {"conf12345678"},
			"pattern":               {"[%g] %t S%s ep.%e%*"},
			"title":                 {"Multi Main Title"},
			"season":                {"2"},
			"voice_group_name_0":    {"SHIZA Project"},
			"voice_group_enabled_0": {"1"},
			"voice_group_order_0":   {"2"},
			"ep_num_0":              {"1"},
			"ep_0_path_0":           {"ep.01[BDRemux].mkv"},
			"ep_0_role_0":           {"main"},
			"ep_0_path_1":           {"ep.01 alt.mkv"},
			"ep_0_role_1":           {"main"},
			"ep_0_path_2":           {"ep.01 sample.mkv"},
			"ep_0_role_2":           {"extra"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)

		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "более одного")
		require.Equal(t, "[%g] %t S%s ep.%e%*", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, "Multi Main Title", doc.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "2", doc.Find(`input[name="season"]`).AttrOr("value", ""))
		require.Equal(t, "2", doc.Find(`input[aria-label="Порядок группы озвучки SHIZA Project"]`).AttrOr("value", ""))
		require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())

		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_0"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "main", doc.Find(`select[name="ep_0_role_1"] option[selected]`).AttrOr("value", ""))
		require.Equal(t, "extra", doc.Find(`select[name="ep_0_role_2"] option[selected]`).AttrOr("value", ""))

		snapshotHref := doc.Find(`a:contains("Скачать диагностический снимок")`).AttrOr("href", "")
		require.NotEmpty(t, snapshotHref)
		snapReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, snapshotHref, nil)
		snapRec := httptest.NewRecorder()
		h.ServeHTTP(snapRec, snapReq)
		require.Equal(t, http.StatusOK, snapRec.Code)
		require.Contains(t, snapRec.Header().Get("Content-Type"), "application/json")
	})
}

func TestAnimeAnalysis_SnapshotAndApply(t *testing.T) {
	t.Parallel()

	t.Run("snapshot downloads JSON without secrets and restores manual params, groups, and roles with colons", func(t *testing.T) {
		var capturedSnapReq domain.AnimeAnalysisRequest
		svc := &fakeAnimeAnalysisService{
			snapshotFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
				capturedSnapReq = req
				return domain.AnimeDiagnosticSnapshot{
					TorrentHash: req.TorrentHash,
					TorrentName: "One Punch Man TV-2",
					Category:    "ani-raw",
					State:       domain.AnimeAnalysisStateConflicts,
					Files: []domain.AnimeSnapshotFile{
						{Path: "Season 2: Ep/ep:01.mkv", Size: 4000, Role: domain.AnimeFileRoleMain},
					},
					VoiceGroups: []domain.AnimeSnapshotGroup{
						{Kind: domain.AnimeTrackKindAudio, Name: "SHIZA:Project", Enabled: false, Order: 2, CoverageCount: 1, TotalEpisodes: 2},
					},
				}, nil
			},
		}
		h := newAnimeTestHandler(t, svc, nil)

		q := url.Values{
			"type":    {"anime"},
			"hash":    {"1234567890abcdef"},
			"manual":  {"1"},
			"pattern": {"[%g] %t - %e%*"},
			"title":   {"One Punch Man"},
			"season":  {"2"},
			"vg":      {"0:2:SHIZA:Project", "1:1:AniPlague"},
			"sg":      {"1:1:Crunchyroll"},
			"ep_role": {"1:extra:Season 2: Ep/ep:01.mkv", "1:main:Season 2: Ep/ep:01 alt.mkv"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis/snapshot?"+q.Encode(), http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="snapshot-12345678.json"`, rec.Header().Get("Content-Disposition"))
		require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))

		require.True(t, capturedSnapReq.ManualSubmitted)
		require.Equal(t, "[%g] %t - %e%*", capturedSnapReq.Pattern)
		require.Equal(t, "One Punch Man", capturedSnapReq.Title)
		require.Equal(t, "2", capturedSnapReq.Season)
		require.Equal(t, []domain.AnimeGroupPreference{
			{Name: "SHIZA:Project", Enabled: false, Order: 2},
			{Name: "AniPlague", Enabled: true, Order: 1},
		}, capturedSnapReq.VoiceGroups)
		require.Equal(t, []domain.AnimeGroupPreference{
			{Name: "Crunchyroll", Enabled: true, Order: 1},
		}, capturedSnapReq.SubtitleGroups)
		require.Equal(t, []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "Season 2: Ep/ep:01.mkv", Role: domain.AnimeVideoRoleExtra},
					{Path: "Season 2: Ep/ep:01 alt.mkv", Role: domain.AnimeVideoRoleMain},
				},
			},
		}, capturedSnapReq.EpisodeSelections)

		var snap domain.AnimeDiagnosticSnapshot
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
		require.Equal(t, "1234567890abcdef", snap.TorrentHash)
		bodyText := rec.Body.String()
		require.NotContains(t, bodyText, "password")
		require.NotContains(t, bodyText, "username")
	})

	t.Run("apply returns 501 fallback when AnimeApplyHandler is nil", func(t *testing.T) {
		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				return domain.AnimeAnalysisResult{
					State:       domain.AnimeAnalysisStateSuccess,
					TorrentHash: req.TorrentHash,
					TorrentName: "One Punch Man TV-2",
					Category:    "ani-raw",
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash:  req.TorrentHash,
						Title:        "One Punch Man",
						SeasonCode:   "S02",
						RangeSummary: "One Punch Man - S02E01.mkv ... One Punch Man - S02E02.mkv",
					},
				}, nil
			},
		}
		h := newAnimeTestHandler(t, svc, nil)

		for _, dryRun := range []string{"1", "0"} {
			form := url.Values{
				"type":    {"anime"},
				"hash":    {"h123"},
				"dry_run": {dryRun},
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.Equal(t, http.StatusNotImplemented, rec.Code)
			doc, err := goquery.NewDocumentFromReader(rec.Body)
			require.NoError(t, err)
			require.Contains(t, doc.Text(), "One Punch Man - S02E01.mkv ... One Punch Man - S02E02.mkv")
			require.Equal(t, "/zamazka/analysis?type=anime&hash=h123", doc.Find(`a[href="/zamazka/analysis?type=anime&hash=h123"]`).AttrOr("href", ""))
		}
	})

	t.Run("apply reconstructs request, runs AnalyzeAnime, and forwards full plan and dryRun to AnimeApplyHandler", func(t *testing.T) {
		var analyzedReq domain.AnimeAnalysisRequest
		expectedPlan := domain.AnimeEnrichmentPlan{
			TorrentHash:            "h123",
			Title:                  "One Punch Man",
			SeasonCode:             "S02",
			DefaultStrategy:        domain.StrategyRemux,
			MatchedPattern:         "[%g] %t - %e%*",
			FirstTargetName:        "One Punch Man - S02E01.mkv",
			LastTargetName:         "One Punch Man - S02E02.mkv",
			RangeSummary:           "One Punch Man - S02E01.mkv ... One Punch Man - S02E02.mkv",
			PartialAssembly:        true,
			PosterFile:             "poster.jpg",
			ExtraFiles:             []string{"ep.01[BDRemux].mkv"},
			FontFiles:              []string{"Fonts/Main.ttf"},
			SelectedVoiceGroups:    []string{"AniPlague"},
			SelectedSubtitleGroups: []string{"Crunchyroll"},
			Episodes: []domain.AnimeEpisodePlan{
				{EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "ep.01 alt.mkv", RemuxTargetName: "One Punch Man - S02E01.mkv", RemuxStatus: domain.AnimeEpisodeRemuxStatusNeedsBuild},
				{EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: "ep.02.mkv", RemuxTargetName: "One Punch Man - S02E02.mkv", RemuxStatus: domain.AnimeEpisodeRemuxStatusReuseReady, ReuseReady: true},
			},
		}
		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				analyzedReq = req
				return domain.AnimeAnalysisResult{
					State:       domain.AnimeAnalysisStateConflicts,
					TorrentHash: req.TorrentHash,
					TorrentName: "One Punch Man",
					Category:    "ani-raw",
					Plan:        &expectedPlan,
				}, nil
			},
		}

		var gotPlan domain.AnimeEnrichmentPlan
		var gotDryRun bool
		h := newAnimeTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, dryRun bool) {
			gotPlan = plan
			gotDryRun = dryRun
			w.WriteHeader(http.StatusAccepted)
		})

		form := url.Values{
			"type":                  {"anime"},
			"hash":                  {"h123"},
			"manual":                {"1"},
			"pattern":               {"[%g] %t - %e%*"},
			"title":                 {"One Punch Man"},
			"season":                {"2"},
			"voice_group_name_0":    {"AniPlague"},
			"voice_group_enabled_0": {"1"},
			"voice_group_order_0":   {"1"},
			"sub_group_name_0":      {"Crunchyroll"},
			"sub_group_enabled_0":   {"1"},
			"sub_group_order_0":     {"1"},
			"ep_num_0":              {"1"},
			"ep_0_path_0":           {"ep.01[BDRemux].mkv"},
			"ep_0_role_0":           {"extra"},
			"ep_0_path_1":           {"ep.01 alt.mkv"},
			"ep_0_role_1":           {"main"},
			"dry_run":               {"1"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusAccepted, rec.Code)
		require.True(t, gotDryRun)
		require.True(t, analyzedReq.ManualSubmitted)
		require.Equal(t, "[%g] %t - %e%*", analyzedReq.Pattern)
		require.Equal(t, "One Punch Man", analyzedReq.Title)
		require.Equal(t, "2", analyzedReq.Season)
		require.Equal(t, []domain.AnimeGroupPreference{{Name: "AniPlague", Enabled: true, Order: 1}}, analyzedReq.VoiceGroups)
		require.Equal(t, []domain.AnimeGroupPreference{{Name: "Crunchyroll", Enabled: true, Order: 1}}, analyzedReq.SubtitleGroups)
		require.Equal(t, []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "ep.01[BDRemux].mkv", Role: domain.AnimeVideoRoleExtra},
					{Path: "ep.01 alt.mkv", Role: domain.AnimeVideoRoleMain},
				},
			},
		}, analyzedReq.EpisodeSelections)
		require.Equal(t, expectedPlan, gotPlan)
	})

	t.Run("displays strategy selector in apply form pre-selected from DefaultStrategy and forwards valid strategy", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			defaultStrategy domain.AnimeStrategy
			submitStrategy  domain.AnimeStrategy
			wantSelected    domain.AnimeStrategy
		}{
			{
				name:            "defaults to remux and forwards remux",
				defaultStrategy: domain.StrategyRemux,
				submitStrategy:  domain.StrategyRemux,
				wantSelected:    domain.StrategyRemux,
			},
			{
				name:            "defaults to flat_rename and allows switching to remux",
				defaultStrategy: domain.StrategyFlatRename,
				submitStrategy:  domain.StrategyRemux,
				wantSelected:    domain.StrategyRemux,
			},
			{
				name:            "defaults to remux and allows switching to flat_rename",
				defaultStrategy: domain.StrategyRemux,
				submitStrategy:  domain.StrategyFlatRename,
				wantSelected:    domain.StrategyFlatRename,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc := &fakeAnimeAnalysisService{
					analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
						return domain.AnimeAnalysisResult{
							State:           domain.AnimeAnalysisStateSuccess,
							TorrentHash:     req.TorrentHash,
							TorrentName:     "One Punch Man TV-2",
							Category:        "ani-raw",
							DefaultStrategy: tc.defaultStrategy,
							Plan: &domain.AnimeEnrichmentPlan{
								TorrentHash:     req.TorrentHash,
								Title:           "One Punch Man",
								SeasonCode:      "S02",
								DefaultStrategy: tc.defaultStrategy,
								RangeSummary:    "One Punch Man - S02E01.mkv",
								Episodes: []domain.AnimeEpisodePlan{
									{EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "ep.01.mkv", FlatVideoTarget: "One Punch Man - S02E01.mkv", RemuxTargetName: "One Punch Man - S02E01.mkv"},
								},
							},
						}, nil
					},
				}

				var gotPlan domain.AnimeEnrichmentPlan
				h := newAnimeTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, _ bool) {
					gotPlan = plan
					w.WriteHeader(http.StatusAccepted)
				})

				// Verify GET renders strategy selector pre-selected with DefaultStrategy.
				getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=h123", http.NoBody)
				getRec := httptest.NewRecorder()
				h.ServeHTTP(getRec, getReq)
				require.Equal(t, http.StatusOK, getRec.Code)

				doc, err := goquery.NewDocumentFromReader(getRec.Body)
				require.NoError(t, err)
				applyForm := doc.Find(`form[action="/zamazka/analysis/apply"]`)
				require.Equal(t, 1, applyForm.Length())
				strategySelect := applyForm.Find(`select[name="strategy"]`)
				require.Equal(t, 1, strategySelect.Length())
				require.Equal(t, 1, strategySelect.Find(`option[value="flat_rename"]`).Length())
				require.Equal(t, 1, strategySelect.Find(`option[value="remux"]`).Length())
				require.Equal(t, string(tc.defaultStrategy), strategySelect.Find(`option[selected]`).AttrOr("value", ""))

				// Verify POST forwards chosen strategy in plan.SelectedStrategy.
				form := url.Values{
					"type":     {"anime"},
					"hash":     {"h123"},
					"strategy": {string(tc.submitStrategy)},
					"dry_run":  {"0"},
				}
				postReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
				postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				postRec := httptest.NewRecorder()
				h.ServeHTTP(postRec, postReq)

				require.Equal(t, http.StatusAccepted, postRec.Code)
				require.Equal(t, tc.wantSelected, gotPlan.SelectedStrategy)
				require.Equal(t, tc.wantSelected, gotPlan.EffectiveStrategy())
			})
		}
	})

	t.Run("apply rejects invalid strategy with 422 without invoking apply handler", func(t *testing.T) {
		var applyCalled bool
		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				return domain.AnimeAnalysisResult{
					State:           domain.AnimeAnalysisStateSuccess,
					TorrentHash:     req.TorrentHash,
					TorrentName:     "One Punch Man TV-2",
					Category:        "ani-raw",
					DefaultStrategy: domain.StrategyRemux,
					EditablePattern: "[%g] %t - %e%*",
					Title:           "One Punch Man",
					Season:          "2",
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash:     req.TorrentHash,
						Title:           "One Punch Man",
						SeasonCode:      "S02",
						DefaultStrategy: domain.StrategyRemux,
						RangeSummary:    "One Punch Man - S02E01.mkv",
					},
				}, nil
			},
		}
		h := newAnimeTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, _ domain.AnimeEnrichmentPlan, _ bool) {
			applyCalled = true
			w.WriteHeader(http.StatusAccepted)
		})

		form := url.Values{
			"type":     {"anime"},
			"hash":     {"h123"},
			"manual":   {"1"},
			"pattern":  {"[%g] %t - %e%*"},
			"title":    {"One Punch Man"},
			"season":   {"2"},
			"strategy": {"invalid_mode"},
			"dry_run":  {"0"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.False(t, applyCalled)

		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[role="alert"]`).Length())
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "стратег")
		require.Equal(t, "remux", doc.Find(`form[action="/zamazka/analysis/apply"] select[name="strategy"] option[selected]`).AttrOr("value", ""))
		require.Contains(t, doc.Find(`a[href*="snapshot"]`).AttrOr("href", ""), "manual=1")
	})

	t.Run("defaults strategy selector to flat_rename when DefaultStrategy is empty and prioritizes AnimeApplyHandler over AnimeProcessing", func(t *testing.T) {
		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				return domain.AnimeAnalysisResult{
					State:       domain.AnimeAnalysisStateSuccess,
					TorrentHash: req.TorrentHash,
					TorrentName: "One Punch Man",
					Category:    "ani-raw",
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash: req.TorrentHash,
						Title:       "One Punch Man",
						SeasonCode:  "S01",
						Episodes: []domain.AnimeEpisodePlan{
							{EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "ep.01.mkv", FlatVideoTarget: "One Punch Man - S01E01.mkv"},
						},
					},
				}, nil
			},
		}

		var gotPlan domain.AnimeEnrichmentPlan
		var serviceCalled bool
		h, err := NewHandler("/zamazka", Dependencies{
			AnimeAnalysis: svc,
			AnimeProcessing: &stubAnimeProcessingService{
				processFn: func(_ context.Context, _ domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
					serviceCalled = true
					return domain.AnimeProcessResult{}, nil
				},
			},
			AnimeApplyHandler: func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, _ bool) {
				gotPlan = plan
				w.WriteHeader(http.StatusAccepted)
			},
		})
		require.NoError(t, err)

		getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=h123", http.NoBody)
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, getReq)
		require.Equal(t, http.StatusOK, getRec.Code)

		doc, err := goquery.NewDocumentFromReader(getRec.Body)
		require.NoError(t, err)
		require.Equal(t, "flat_rename", doc.Find(`form[action="/zamazka/analysis/apply"] select[name="strategy"] option[selected]`).AttrOr("value", ""))

		form := url.Values{
			"type":     {"anime"},
			"hash":     {"h123"},
			"strategy": {"remux"},
			"dry_run":  {"1"},
		}
		postReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		postRec := httptest.NewRecorder()
		h.ServeHTTP(postRec, postReq)

		require.Equal(t, http.StatusAccepted, postRec.Code)
		require.Equal(t, domain.StrategyRemux, gotPlan.SelectedStrategy)
		require.False(t, serviceCalled)
	})

	t.Run("apply blocks with 422 and PlanUnavailableReason when Plan is nil", func(t *testing.T) {
		var applyCalled bool
		svc := &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				return domain.AnimeAnalysisResult{
					State:                 domain.AnimeAnalysisStateConflicts,
					TorrentHash:           req.TorrentHash,
					TorrentName:           "No Title Anime",
					Category:              "ani-raw",
					EditablePattern:       "%* - %e",
					PlanUnavailableReason: "Укажите название аниме, чтобы сформировать итоговые имена Jellyfin.",
				}, nil
			},
		}
		h := newAnimeTestHandler(t, svc, func(w http.ResponseWriter, _ *http.Request, _ domain.AnimeEnrichmentPlan, _ bool) {
			applyCalled = true
			w.WriteHeader(http.StatusAccepted)
		})

		form := url.Values{
			"type":    {"anime"},
			"hash":    {"blocked"},
			"dry_run": {"0"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		require.False(t, applyCalled)
		doc, err := goquery.NewDocumentFromReader(rec.Body)
		require.NoError(t, err)
		require.Contains(t, doc.Find(`[role="alert"]`).Text(), "Укажите название аниме")
	})

	t.Run("apply returns 400 when hash is missing", func(t *testing.T) {
		h := newAnimeTestHandler(t, &fakeAnimeAnalysisService{}, nil)

		form := url.Values{
			"type": {"anime"},
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestAnimeAnalysis_StrategyRefinementVsManualPattern(t *testing.T) {
	t.Parallel()

	var lastReq domain.AnimeAnalysisRequest
	var lastSnapReq domain.AnimeAnalysisRequest
	svc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			lastReq = req
			if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
				return domain.AnimeAnalysisResult{}, domain.ErrAnalysisEmptyPattern
			}
			title := strings.TrimSpace(req.Title)
			if title == "" {
				title = "Frieren"
			}
			season := strings.TrimSpace(req.Season)
			if season == "" {
				season = "1"
			}
			strategyName := "Папка задаёт название"
			mode := domain.ModeAuto
			pattern := "ep.%e%*"
			if req.ManualSubmitted {
				strategyName = ""
				mode = domain.ModeManual
				pattern = strings.TrimSpace(req.Pattern)
			}
			return domain.AnimeAnalysisResult{
				State:               domain.AnimeAnalysisStateSuccess,
				TorrentHash:         req.TorrentHash,
				TorrentName:         "Frieren S1",
				Category:            "ani-raw",
				MatchedStrategyName: strategyName,
				MatchedPattern:      pattern,
				EditablePattern:     pattern,
				Title:               title,
				Season:              season,
				SeasonCode:          "S0" + season,
				VoiceGroups: []domain.AnimeGroupSummary{
					{Kind: domain.AnimeTrackKindAudio, Name: "AniLibria", Enabled: true, Order: 1, CoverageCount: 1, TotalEpisodes: 1},
					{Kind: domain.AnimeTrackKindAudio, Name: "SHIZA", Enabled: false, Order: 2, CoverageCount: 1, TotalEpisodes: 1},
				},
				Plan: &domain.AnimeEnrichmentPlan{
					TorrentHash:         req.TorrentHash,
					Title:               title,
					SeasonCode:          "S0" + season,
					Mode:                mode,
					DefaultStrategy:     domain.StrategyRemux,
					MatchedPattern:      pattern,
					FirstTargetName:     title + " - S0" + season + "E01.mkv",
					LastTargetName:      title + " - S0" + season + "E01.mkv",
					RangeSummary:        title + " - S0" + season + "E01.mkv",
					SelectedVoiceGroups: []string{"AniLibria"},
					Episodes: []domain.AnimeEpisodePlan{
						{EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "ep.01.mkv", RemuxTargetName: title + " - S0" + season + "E01.mkv"},
					},
				},
			}, nil
		},
		snapshotFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
			lastSnapReq = req
			return domain.AnimeDiagnosticSnapshot{TorrentHash: req.TorrentHash}, nil
		},
	}

	h := newAnimeTestHandler(t, svc, nil)

	// 1. Начальный GET рендерит manual=0 и matched_pattern в форме пересчёта.
	getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=h-s3", http.NoBody)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)
	getDoc, err := goquery.NewDocumentFromReader(getRec.Body)
	require.NoError(t, err)
	recalcForm := getDoc.Find(`form[action="/zamazka/analysis"]`)
	require.Equal(t, "0", recalcForm.Find(`input[name="manual"]`).AttrOr("value", ""))
	require.Equal(t, "ep.%e%*", recalcForm.Find(`input[name="matched_pattern"]`).AttrOr("value", ""))

	// 2. Пересчёт групп и названия без изменения паттерна сохраняет ManualSubmitted=false, MatchedStrategyName и ModeAuto.
	refineForm := url.Values{
		"type":                  {"anime"},
		"hash":                  {"h-s3"},
		"manual":                {"0"},
		"matched_pattern":       {"ep.%e%*"},
		"pattern":               {"ep.%e%*"},
		"title":                 {"Frieren Edited"},
		"season":                {"2"},
		"voice_group_name_0":    {"AniLibria"},
		"voice_group_enabled_0": {"1"},
		"voice_group_order_0":   {"1"},
		"voice_group_name_1":    {"SHIZA"},
		"voice_group_order_1":   {"2"},
	}
	postReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(refineForm.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	require.Equal(t, http.StatusOK, postRec.Code)
	require.False(t, lastReq.ManualSubmitted)
	require.Equal(t, "Frieren Edited", lastReq.Title)
	require.Equal(t, "2", lastReq.Season)

	postDoc, err := goquery.NewDocumentFromReader(postRec.Body)
	require.NoError(t, err)
	require.Contains(t, postDoc.Text(), "Папка задаёт название")
	require.Equal(t, "0", postDoc.Find(`form[action="/zamazka/analysis"] input[name="manual"]`).AttrOr("value", ""))
	require.Equal(t, 0, postDoc.Find(`form[action="/zamazka/analysis/apply"] input[name="manual"]`).Length())

	var planInForm domain.AnimeEnrichmentPlan
	require.NoError(t, json.Unmarshal([]byte(postDoc.Find(`form[action="/zamazka/analysis/apply"] input[name="plan_json"]`).AttrOr("value", "")), &planInForm))
	require.Equal(t, domain.ModeAuto, planInForm.Mode)

	// Ссылка на диагностический снимок сохраняет группы и title/season без manual=1.
	snapHref := postDoc.Find(`a[href*="/zamazka/analysis/snapshot"]`).AttrOr("href", "")
	snapURL, err := url.Parse(snapHref)
	require.NoError(t, err)
	require.Empty(t, snapURL.Query().Get("manual"))
	require.Equal(t, "Frieren Edited", snapURL.Query().Get("title"))
	require.Equal(t, "2", snapURL.Query().Get("season"))

	snapReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, snapHref, http.NoBody)
	snapRec := httptest.NewRecorder()
	h.ServeHTTP(snapRec, snapReq)
	require.Equal(t, http.StatusOK, snapRec.Code)
	require.False(t, lastSnapReq.ManualSubmitted)
	require.Equal(t, "Frieren Edited", lastSnapReq.Title)
	require.Equal(t, "2", lastSnapReq.Season)

	// 3. Очистка паттерна из auto-режима возвращает 422, но оставляет manual=0, чтобы возврат исходного паттерна сохранял ModeAuto.
	emptyForm := url.Values{
		"type":            {"anime"},
		"hash":            {"h-s3"},
		"manual":          {"0"},
		"matched_pattern": {"ep.%e%*"},
		"pattern":         {"   "},
		"title":           {"Frieren"},
		"season":          {"1"},
	}
	emptyReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(emptyForm.Encode()))
	emptyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	emptyRec := httptest.NewRecorder()
	h.ServeHTTP(emptyRec, emptyReq)
	require.Equal(t, http.StatusUnprocessableEntity, emptyRec.Code)
	emptyDoc, err := goquery.NewDocumentFromReader(emptyRec.Body)
	require.NoError(t, err)
	require.Equal(t, "0", emptyDoc.Find(`form[action="/zamazka/analysis"] input[name="manual"]`).AttrOr("value", ""))

	// 4. Изменение текста паттерна переводит разбор в ManualSubmitted=true и ModeManual.
	overrideForm := url.Values{
		"type":            {"anime"},
		"hash":            {"h-s3"},
		"manual":          {"0"},
		"matched_pattern": {"ep.%e%*"},
		"pattern":         {"[%g] %t - %e%*"},
		"title":           {"Frieren"},
		"season":          {"1"},
	}
	overrideReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(overrideForm.Encode()))
	overrideReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	overrideRec := httptest.NewRecorder()
	h.ServeHTTP(overrideRec, overrideReq)
	require.Equal(t, http.StatusOK, overrideRec.Code)
	require.True(t, lastReq.ManualSubmitted)
	overrideDoc, err := goquery.NewDocumentFromReader(overrideRec.Body)
	require.NoError(t, err)
	require.Equal(t, "1", overrideDoc.Find(`form[action="/zamazka/analysis"] input[name="manual"]`).AttrOr("value", ""))
	var manualPlan domain.AnimeEnrichmentPlan
	require.NoError(t, json.Unmarshal([]byte(overrideDoc.Find(`form[action="/zamazka/analysis/apply"] input[name="plan_json"]`).AttrOr("value", "")), &manualPlan))
	require.Equal(t, domain.ModeManual, manualPlan.Mode)

	// 5. Если изначально ни одна стратегия не сработала (matched_pattern пуст), пересчёт переводит в ManualSubmitted=true.
	unmatchedForm := url.Values{
		"type":            {"anime"},
		"hash":            {"h-s3"},
		"manual":          {"0"},
		"matched_pattern": {""},
		"pattern":         {"ep.%e%*"},
		"title":           {"Frieren"},
		"season":          {"1"},
	}
	unmatchedReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis", strings.NewReader(unmatchedForm.Encode()))
	unmatchedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	unmatchedRec := httptest.NewRecorder()
	h.ServeHTTP(unmatchedRec, unmatchedReq)
	require.Equal(t, http.StatusOK, unmatchedRec.Code)
	require.True(t, lastReq.ManualSubmitted)
}

func TestAnimeAnalysis_LargePlanMultipartAndFormLimit(t *testing.T) {
	t.Parallel()

	var gotPlan domain.AnimeEnrichmentPlan
	var gotDryRun bool
	h := newAnimeTestHandler(t, &fakeAnimeAnalysisService{}, func(w http.ResponseWriter, _ *http.Request, plan domain.AnimeEnrichmentPlan, dryRun bool) {
		gotPlan = plan
		gotDryRun = dryRun
		w.WriteHeader(http.StatusAccepted)
	})

	// Формируем крупный план > 1.5 MiB (тысячи файлов/шрифтов, который не помещался в прежний лимит 1 MiB).
	const fontCount = 9000
	fonts := make([]string, 0, fontCount)
	snapFiles := make([]domain.InputSnapshotFile, 0, fontCount)
	for i := range fontCount {
		p := fmt.Sprintf("Show/Fonts/VeryLongFontDirectoryNameForSeasonPack/SubFamily_%04d_Regular.ttf", i)
		fonts = append(fonts, p)
		snapFiles = append(snapFiles, domain.InputSnapshotFile{Path: p, Size: 12345, Kind: "font"})
	}
	largePlan := domain.AnimeEnrichmentPlan{
		TorrentHash:     "h-large-season",
		Title:           "Large Anime",
		SeasonCode:      "S01",
		DefaultStrategy: domain.StrategyRemux,
		FontFiles:       fonts,
		Episodes: []domain.AnimeEpisodePlan{
			{EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "Show/01.mkv", RemuxTargetName: "Large Anime - S01E01.mkv"},
		},
		Snapshot: domain.BuildInputSnapshot("h-large-season", snapFiles, "anime-v1", "cfg-1"),
	}
	rawPlan, err := json.Marshal(largePlan)
	require.NoError(t, err)
	require.Greater(t, len(rawPlan), 1<<20+512*1024)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("type", "anime"))
	require.NoError(t, mw.WriteField("hash", "h-large-season"))
	require.NoError(t, mw.WriteField("strategy", "remux"))
	require.NoError(t, mw.WriteField("dry_run", "0"))
	require.NoError(t, mw.WriteField("plan_json", string(rawPlan)))
	require.NoError(t, mw.Close())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/zamazka/analysis/apply", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code)
	require.False(t, gotDryRun)
	require.Equal(t, "h-large-season", gotPlan.TorrentHash)
	require.Len(t, gotPlan.FontFiles, fontCount)
	require.Equal(t, domain.StrategyRemux, gotPlan.SelectedStrategy)

	// Превышение лимита 16 MiB возвращает 413 Payload Too Large на /analysis и /analysis/apply (urlencoded и multipart).
	oversized := strings.Repeat("a", maxAnalysisFormBytes+1024)
	for _, endpoint := range []string{"/zamazka/analysis", "/zamazka/analysis/apply"} {
		overReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader("type=anime&hash=h1&pattern="+oversized))
		overReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		overRec := httptest.NewRecorder()
		h.ServeHTTP(overRec, overReq)
		require.Equal(t, http.StatusRequestEntityTooLarge, overRec.Code, endpoint)
		require.Contains(t, overRec.Body.String(), "16 МиБ", endpoint)

		var mpBody bytes.Buffer
		mpWriter := multipart.NewWriter(&mpBody)
		require.NoError(t, mpWriter.WriteField("type", "anime"))
		require.NoError(t, mpWriter.WriteField("hash", "h1"))
		require.NoError(t, mpWriter.WriteField("plan_json", oversized))
		require.NoError(t, mpWriter.Close())

		mpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, &mpBody)
		mpReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
		mpRec := httptest.NewRecorder()
		h.ServeHTTP(mpRec, mpReq)
		require.Equal(t, http.StatusRequestEntityTooLarge, mpRec.Code, endpoint+" multipart")
		require.Contains(t, mpRec.Body.String(), "16 МиБ", endpoint+" multipart")
	}
}

func TestAnimeAnalysis_PreparedFinalizationBlocksApply(t *testing.T) {
	t.Parallel()

	svc := &fakeAnimeAnalysisService{
		analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
			return domain.AnimeAnalysisResult{
				State:                   domain.AnimeAnalysisStateConflicts,
				TorrentHash:             req.TorrentHash,
				TorrentName:             "Frieren TV-1",
				Category:                "ani-raw",
				Title:                   "Frieren",
				SeasonCode:              "S01",
				EditablePattern:         "%* S%s ep.%e%*",
				HasPreparedFinalization: true,
				Warnings: []string{
					"Для этой загрузки уже подготовлена финализация переупаковки — подтверждение нового плана заблокировано.",
				},
				Plan:                  nil,
				PlanUnavailableReason: "Для этой загрузки уже подготовлена финализация переупаковки. Подтверждение нового плана заблокировано — перейдите в «Загрузки → Аниме», чтобы завершить или повторить финализацию.",
				AllFiles: []domain.AnimeFileEntry{
					{Path: "Frieren TV-1/Frieren S1 ep.01.mkv", Size: 5000, Role: domain.AnimeFileRoleMain, RoleReason: "Основной видеофайл"},
				},
			}, nil
		},
	}

	h := newAnimeTestHandler(t, svc, nil)

	// Прямой GET /analysis?type=anime&hash=H показывает предупреждение, скрывает форму подтверждения и оставляет ссылку в Загрузки.
	getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/zamazka/analysis?type=anime&hash=h-staged", http.NoBody)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	doc, err := goquery.NewDocumentFromReader(getRec.Body)
	require.NoError(t, err)
	banner := doc.Find(`[data-state="prepared-finalization"]`)
	require.Equal(t, 1, banner.Length())
	require.Contains(t, banner.Text(), "Ожидает финализации переупаковки")
	require.Equal(t, 0, doc.Find(`[data-state="conflicts"]`).Length())
	require.Equal(t, "/zamazka/downloads?type=anime", banner.Find("a").AttrOr("href", ""))
	require.Equal(t, 0, doc.Find(`form[action="/zamazka/analysis/apply"]`).Length())
	require.Contains(t, doc.Text(), "Подтверждение нового плана заблокировано")
	require.Equal(t, "/zamazka/analysis/snapshot?type=anime&hash=h-staged", doc.Find(`a[href*="/zamazka/analysis/snapshot"]`).AttrOr("href", ""))
}
