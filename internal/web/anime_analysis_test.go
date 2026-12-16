package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
		require.Contains(t, statusText, "Получится")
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
