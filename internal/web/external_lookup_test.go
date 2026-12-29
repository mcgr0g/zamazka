package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type fakeLookupService struct {
	state            domain.ExternalLookupConfigState
	analysisFn       func(ctx context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error)
	postActionFn     func(ctx context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error)
	analysisCalls    []*domain.ExternalLookupAnalysisRequest
	postActionCalls  []*domain.ExternalLookupPostActionRequest
	healthCallsCount int
}

func (s *fakeLookupService) ConfigState() domain.ExternalLookupConfigState {
	return s.state
}

func (s *fakeLookupService) CheckHealth(context.Context) domain.ExternalLookupHealthResult {
	s.healthCallsCount++
	return domain.ExternalLookupHealthResult{}
}

func (s *fakeLookupService) LookupForAnalysis(ctx context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
	cp := *req
	s.analysisCalls = append(s.analysisCalls, &cp)
	if s.analysisFn != nil {
		return s.analysisFn(ctx, req)
	}
	return &domain.ExternalLookupResult{Source: req.Source}, nil
}

func (s *fakeLookupService) LookupForPostAction(ctx context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error) {
	cp := *req
	s.postActionCalls = append(s.postActionCalls, &cp)
	if s.postActionFn != nil {
		return s.postActionFn(ctx, req)
	}
	return &domain.ExternalLookupResult{Source: req.Source}, nil
}

func readyLookupState() domain.ExternalLookupConfigState {
	return domain.ExternalLookupConfigState{
		Status:          domain.ExternalLookupReady,
		Provider:        testLookupProvider,
		DisplayEndpoint: testLookupEndpoint,
		Language:        testLookupLang,
	}
}

func parseDoc(t *testing.T, body string) *goquery.Document {
	t.Helper()
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	require.NoError(t, err)
	return doc
}

func formHiddenValues(form *goquery.Selection) url.Values {
	vals := url.Values{}
	form.Find(`input[type="hidden"]`).Each(func(_ int, s *goquery.Selection) {
		name, ok := s.Attr("name")
		if !ok || name == "" {
			return
		}
		val, _ := s.Attr("value")
		vals.Add(name, val)
	})
	return vals
}

func findFormByActionAndButton(doc *goquery.Document, action, buttonText string) *goquery.Selection {
	var matched *goquery.Selection
	doc.Find("form").EachWithBreak(func(_ int, f *goquery.Selection) bool {
		act, _ := f.Attr("action")
		if act != action {
			return true
		}
		if buttonText == "" || strings.Contains(f.Find(`button[type="submit"]`).Text(), buttonText) {
			matched = f
			return false
		}
		return true
	})
	return matched
}

func TestExternalLookupBlock_AllFourFormsStatesAndDefaultSource(t *testing.T) {
	const (
		hash       = "h-block"
		histType   = domain.CategorySerial
		histID     = "uuid-block"
		histTarget = "/zamazka/history/serial/uuid-block/edit"
	)

	makeHandler := func(state domain.ExternalLookupConfigState) (http.Handler, *fakeLookupService) {
		lookup := &fakeLookupService{state: state}
		h, err := NewHandler("/zamazka", Dependencies{
			ExternalLookup: lookup,
			MovieAnalysis: &fakeMovieAnalysisService{
				analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
					return domain.MovieAnalysisResult{
						TorrentHash: req.TorrentHash,
						State:       domain.MovieAnalysisStateSuccess,
						Title:       req.Title,
					}, nil
				},
			},
			SeriesAnalysis: &fakeSeriesAnalysisService{
				analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
					return domain.SeriesAnalysisResult{
						TorrentHash: req.TorrentHash,
						State:       domain.SeriesAnalysisStateSuccess,
						Title:       "Frieren",
					}, nil
				},
			},
			AnimeAnalysis: &fakeAnimeAnalysisService{
				analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
					return domain.AnimeAnalysisResult{
						TorrentHash: req.TorrentHash,
						State:       domain.AnimeAnalysisStateSuccess,
						Title:       "Dungeon Meshi",
					}, nil
				},
			},
			PostActions: &stubPostActionsService{
				loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
					return &domain.PostActionEditView{
						Key:         key,
						ContentType: key.ContentType,
						Available:   true,
						Revision:    "rev-1",
						Title:       "Saved Series",
					}, nil
				},
			},
		})
		require.NoError(t, err)
		return h, lookup
	}

	pages := []struct {
		name           string
		path           string
		wantAction     string
		wantFilesLabel string
		wantDefault    string
	}{
		{"movie empty title defaults to files", "/zamazka/analysis?type=kino&hash=" + hash, "/zamazka/analysis/lookup", lookupFilesLabelAnalysis, "files"},
		{"series non-empty title defaults to title", "/zamazka/analysis?type=serial&hash=" + hash, "/zamazka/analysis/lookup", lookupFilesLabelAnalysis, "title"},
		{"anime non-empty title defaults to title", "/zamazka/analysis?type=anime&hash=" + hash, "/zamazka/analysis/lookup", lookupFilesLabelAnalysis, "title"},
		{"post-action edit uses history files label", histTarget, "/zamazka/history/serial/uuid-block/edit/lookup", lookupFilesLabelPostAction, "title"},
	}

	t.Run("ready", func(t *testing.T) {
		h, lookup := makeHandler(readyLookupState())
		for _, p := range pages {
			rec := doWelcomeRequest(t, h, http.MethodGet, p.path)
			require.Equal(t, http.StatusOK, rec.Code, p.name)
			doc := parseDoc(t, rec.Body.String())

			btn := doc.Find(`button[formaction="` + p.wantAction + `"]`)
			require.Equal(t, 1, btn.Length(), p.name)
			_, hasNovalidate := btn.Attr("formnovalidate")
			require.True(t, hasNovalidate, p.name)
			require.Contains(t, btn.Text(), "Найти во внешнем поиске")

			sel := doc.Find(`select[name="lookup_source"]`)
			require.Equal(t, 1, sel.Length(), p.name)
			require.Contains(t, sel.Text(), p.wantFilesLabel)
			selectedVal, exists := sel.Find("option[selected]").Attr("value")
			require.True(t, exists, p.name)
			require.Equal(t, p.wantDefault, selectedVal, p.name)
		}
		require.Empty(t, lookup.analysisCalls)
		require.Empty(t, lookup.postActionCalls)
		require.Zero(t, lookup.healthCallsCount)
	})

	t.Run("disabled", func(t *testing.T) {
		h, lookup := makeHandler(domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled})
		for _, p := range pages {
			rec := doWelcomeRequest(t, h, http.MethodGet, p.path)
			require.Equal(t, http.StatusOK, rec.Code, p.name)
			body := rec.Body.String()
			require.Contains(t, body, "Внешний поиск названия")
			require.Contains(t, body, "Выключен")
			require.Contains(t, body, "EXT_LOOKUP_*")
			require.NotContains(t, body, "Найти во внешнем поиске")
		}
		require.Empty(t, lookup.analysisCalls)
		require.Empty(t, lookup.postActionCalls)
	})

	t.Run("misconfigured", func(t *testing.T) {
		h, lookup := makeHandler(domain.ExternalLookupConfigState{
			Status:          domain.ExternalLookupMisconfigured,
			MisconfigReason: domain.ExternalLookupMisconfigMissingEndpoint,
		})
		for _, p := range pages {
			rec := doWelcomeRequest(t, h, http.MethodGet, p.path)
			require.Equal(t, http.StatusOK, rec.Code, p.name)
			body := rec.Body.String()
			require.Contains(t, body, "Внешний поиск названия")
			require.Contains(t, body, "Недонастроен")
			require.Contains(t, body, externalLookupMisconfigText(domain.ExternalLookupMisconfigMissingEndpoint))
			require.NotContains(t, body, "Найти во внешнем поиске")
		}
		require.Empty(t, lookup.analysisCalls)
		require.Empty(t, lookup.postActionCalls)
	})
}

func TestExternalLookup_AnimeFullLongTitleSourceRetryConfirmAndCancel(t *testing.T) {
	longTitle := "Изгнанный читер-чародей наслаждается беззаботной второй жизнью: " +
		"Я могу накладывать «очки усиления» не только на оружие, но и на что угодно, " +
		"в любой момент отменяя эффект по собственной воле, а с теми, кто остался в гильдии, всё ещё всё в порядке в 2026 году?"
	require.Greater(t, len([]rune(longTitle)), 230)

	var lastAnalyzeReq domain.AnimeAnalysisRequest
	applyCalled := false
	lookup := &fakeLookupService{
		state: readyLookupState(),
		analysisFn: func(_ context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
			return &domain.ExternalLookupResult{
				Source: req.Source,
				Query:  "Tsuihou Sareta anime",
				Candidates: []domain.ExternalLookupCandidate{
					{Title: longTitle, Context: "shikimori.one · ТВ-сериал"},
					{Title: "Tsuihou Sareta Cheat", Context: "myanimelist.net"},
				},
			}, nil
		},
	}

	h, err := NewHandler("/zamazka", Dependencies{
		ExternalLookup: lookup,
		AnimeAnalysis: &fakeAnimeAnalysisService{
			analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
				lastAnalyzeReq = req
				return domain.AnimeAnalysisResult{
					State:           domain.AnimeAnalysisStateSuccess,
					TorrentHash:     req.TorrentHash,
					DefaultStrategy: domain.StrategyFlatRename,
					MatchedPattern:  "[%g] %t - %e",
					EditablePattern: req.Pattern,
					Title:           req.Title,
					Season:          req.Season,
					Plan: &domain.AnimeEnrichmentPlan{
						TorrentHash:     req.TorrentHash,
						DefaultStrategy: domain.StrategyFlatRename,
					},
					VoiceGroups: []domain.AnimeGroupSummary{
						{Name: "AniLibria", Enabled: true, Order: 1},
					},
					SubtitleGroups: []domain.AnimeGroupSummary{
						{Name: "SovetRomantica", Enabled: true, Order: 1},
					},
					ConflictGroups: []domain.AnimeEpisodeConflictGroup{
						{
							EpisodeNumber: 1,
							EpisodeCode:   "E01",
							Videos: []domain.AnimeFileEntry{
								{Path: "ep1-a.mkv", Role: domain.AnimeFileRoleMain},
								{Path: "ep1-b.mkv", Role: domain.AnimeFileRoleSkip},
							},
						},
					},
				}, nil
			},
		},
		AnimeApplyHandler: func(http.ResponseWriter, *http.Request, domain.AnimeEnrichmentPlan, bool) {
			applyCalled = true
		},
	})
	require.NoError(t, err)

	origForm := url.Values{
		"type":                {"anime"},
		"hash":                {"ani-1"},
		"manual":              {"1"},
		"matched_pattern":     {"[%g] %t - %e"},
		"pattern":             {"[%*] %t - %e"},
		"title":               {"Original Anime Title"},
		"season":              {"2"},
		"selected_strategy":   {string(domain.StrategyRemux)},
		"voice_group_name_0":  {"AniLibria"},
		"voice_group_order_0": {"3"},
		"sub_group_name_0":    {"SovetRomantica"},
		"sub_group_enabled_0": {"1"},
		"sub_group_order_0":   {"2"},
		"ep_num_0":            {"1"},
		"ep_0_path_0":         {"ep1-a.mkv"},
		"ep_0_role_0":         {"skip"},
		"ep_0_path_1":         {"ep1-b.mkv"},
		"ep_0_role_1":         {"main"},
		"lookup_source":       {"folder"},
	}

	rec := doPostForm(t, h, "/zamazka/analysis/lookup", origForm)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, "Искали по (из имени корневой папки):")
	require.Contains(t, body, "Tsuihou Sareta anime")
	require.Contains(t, body, longTitle)
	require.NotContains(t, body, "text-overflow: ellipsis")
	require.NotContains(t, body, "white-space: nowrap")
	require.Contains(t, body, "overflow-wrap: anywhere")
	require.Contains(t, body, "word-break: break-word")
	require.Len(t, lookup.analysisCalls, 1)
	require.Equal(t, domain.ExternalLookupSourceFolder, lookup.analysisCalls[0].Source)
	require.False(t, applyCalled)

	doc := parseDoc(t, body)
	// Confirm form preserves everything except title, which comes from radio button.
	confirmForm := findFormByActionAndButton(doc, "/zamazka/analysis", "Подставить выбранное")
	require.NotNil(t, confirmForm)
	confirmVals := formHiddenValues(confirmForm)
	require.Equal(t, "1", confirmVals.Get("lookup_return"))
	require.Empty(t, confirmVals.Get("title"))
	require.Empty(t, confirmVals.Get("lookup_source"))
	require.Equal(t, string(domain.StrategyRemux), confirmVals.Get("selected_strategy"))
	require.Equal(t, "[%*] %t - %e", confirmVals.Get("pattern"))
	confirmVals.Set("title", longTitle)

	confirmRec := doPostForm(t, h, "/zamazka/analysis", confirmVals)
	require.Equal(t, http.StatusOK, confirmRec.Code)
	require.Equal(t, longTitle, lastAnalyzeReq.Title)
	require.Equal(t, "[%*] %t - %e", lastAnalyzeReq.Pattern)
	require.Equal(t, "2", lastAnalyzeReq.Season)
	require.Equal(t, []domain.AnimeGroupPreference{{Name: "AniLibria", Enabled: false, Order: 3}}, lastAnalyzeReq.VoiceGroups)
	require.Equal(t, []domain.AnimeGroupPreference{{Name: "SovetRomantica", Enabled: true, Order: 2}}, lastAnalyzeReq.SubtitleGroups)
	require.Equal(t, []domain.AnimeEpisodeSelection{{
		EpisodeNumber: 1,
		Videos: []domain.AnimeVideoSelection{
			{Path: "ep1-a.mkv", Role: domain.AnimeVideoRoleSkip},
			{Path: "ep1-b.mkv", Role: domain.AnimeVideoRoleMain},
		},
	}}, lastAnalyzeReq.EpisodeSelections)
	require.False(t, applyCalled)

	confirmDoc := parseDoc(t, confirmRec.Body.String())
	stratSel, exists := confirmDoc.Find(`select[name="strategy"] option[selected]`).Attr("value")
	require.True(t, exists)
	require.Equal(t, string(domain.StrategyRemux), stratSel)
	hiddenStrat, _ := confirmDoc.Find(`input[name="selected_strategy"]`).Attr("value")
	require.Equal(t, string(domain.StrategyRemux), hiddenStrat)

	// Retry form switches source cleanly.
	retryForm := findFormByActionAndButton(doc, "/zamazka/analysis/lookup", "Искать снова")
	require.NotNil(t, retryForm)
	retryVals := formHiddenValues(retryForm)
	retryVals.Set("lookup_source", "files")
	retryRec := doPostForm(t, h, "/zamazka/analysis/lookup", retryVals)
	require.Equal(t, http.StatusOK, retryRec.Code)
	require.Len(t, lookup.analysisCalls, 2)
	require.Equal(t, domain.ExternalLookupSourceFiles, lookup.analysisCalls[1].Source)

	// Cancel ("Оставить прежнее" and "‹ Назад") preserves original title.
	for _, btnLabel := range []string{"Оставить прежнее", "‹ Назад"} {
		cancelForm := findFormByActionAndButton(doc, "/zamazka/analysis", btnLabel)
		require.NotNil(t, cancelForm, btnLabel)
		cancelVals := formHiddenValues(cancelForm)
		require.Equal(t, "1", cancelVals.Get("lookup_return"))
		require.Equal(t, "Original Anime Title", cancelVals.Get("title"))
		cancelRec := doPostForm(t, h, "/zamazka/analysis", cancelVals)
		require.Equal(t, http.StatusOK, cancelRec.Code)
		require.Equal(t, "Original Anime Title", lastAnalyzeReq.Title)
		require.False(t, applyCalled)
	}
}

func TestExternalLookup_UnrecognizedEmptyPatternOnReturn(t *testing.T) {
	t.Run("movie keeps title year version and roles without ErrAnalysisEmptyPattern", func(t *testing.T) {
		var gotReq domain.MovieAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			MovieAnalysis: &fakeMovieAnalysisService{
				analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
					gotReq = req
					if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
						return domain.MovieAnalysisResult{}, domain.ErrAnalysisEmptyPattern
					}
					return domain.MovieAnalysisResult{
						State:       domain.MovieAnalysisStateUnrecognized,
						TorrentHash: req.TorrentHash,
						RecognizedVideos: []domain.MovieFileEntry{
							{Path: "a.mkv", Role: domain.MovieFileRoleMain},
							{Path: "b.mkv", Role: domain.MovieFileRoleSkip},
						},
					}, nil
				},
			},
		})
		require.NoError(t, err)

		vals := url.Values{
			"type":            {"kino"},
			"hash":            {"mov-unrec"},
			"manual":          {"0"},
			"matched_pattern": {""},
			"pattern":         {""},
			"title":           {"Picked Movie Title"},
			"year":            {"2025"},
			"version":         {"Director's Cut"},
			"video_path_0":    {"a.mkv"},
			"role_0":          {"skip"},
			"video_path_1":    {"b.mkv"},
			"role_1":          {"main"},
			"lookup_return":   {"1"},
		}
		rec := doPostForm(t, h, "/zamazka/analysis", vals)
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, gotReq.ManualSubmitted)
		require.True(t, gotReq.MetadataSubmitted)
		doc := parseDoc(t, rec.Body.String())
		titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
		yearVal, _ := doc.Find(`input[name="year"]`).Attr("value")
		verVal, _ := doc.Find(`input[name="version"]`).Attr("value")
		require.Equal(t, "Picked Movie Title", titleVal)
		require.Equal(t, "2025", yearVal)
		require.Equal(t, "Director's Cut", verVal)
		role1Val, _ := doc.Find(`select[name="role_1"] option[selected]`).Attr("value")
		require.Equal(t, "main", role1Val)
	})

	t.Run("series keeps title season and episode selections without ErrAnalysisEmptyPattern", func(t *testing.T) {
		var gotReq domain.SeriesAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			SeriesAnalysis: &fakeSeriesAnalysisService{
				analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
					gotReq = req
					if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
						return domain.SeriesAnalysisResult{}, domain.ErrAnalysisEmptyPattern
					}
					return domain.SeriesAnalysisResult{
						State:       domain.SeriesAnalysisStateUnrecognized,
						TorrentHash: req.TorrentHash,
						EpisodeGroups: []domain.SeriesEpisodeGroup{
							{
								EpisodeNumber: 1,
								EpisodeCode:   "E01",
								HasConflict:   true,
								Videos: []domain.SeriesFileEntry{
									{Path: "s1e1-a.mkv", Role: domain.SeriesFileRoleMain},
									{Path: "s1e1-b.mkv", Role: domain.SeriesFileRoleSkip},
								},
							},
						},
					}, nil
				},
			},
		})
		require.NoError(t, err)

		vals := url.Values{
			"type":            {"serial"},
			"hash":            {"ser-unrec"},
			"manual":          {"0"},
			"matched_pattern": {""},
			"pattern":         {""},
			"title":           {"Picked Series Title"},
			"season":          {"3"},
			"ep_num_0":        {"1"},
			"ep_0_path_0":     {"s1e1-a.mkv"},
			"ep_0_role_0":     {"skip"},
			"ep_0_path_1":     {"s1e1-b.mkv"},
			"ep_0_role_1":     {"main"},
			"lookup_return":   {"1"},
		}
		rec := doPostForm(t, h, "/zamazka/analysis", vals)
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, gotReq.ManualSubmitted)
		doc := parseDoc(t, rec.Body.String())
		titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
		seasonVal, _ := doc.Find(`input[name="season"]`).Attr("value")
		require.Equal(t, "Picked Series Title", titleVal)
		require.Equal(t, "3", seasonVal)
		epRole1, _ := doc.Find(`select[name="ep_0_role_1"] option[selected]`).Attr("value")
		require.Equal(t, "main", epRole1)
	})

	t.Run("anime keeps title season groups roles and strategy without ErrAnalysisEmptyPattern", func(t *testing.T) {
		var gotReq domain.AnimeAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			AnimeAnalysis: &fakeAnimeAnalysisService{
				analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
					gotReq = req
					if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
						return domain.AnimeAnalysisResult{}, domain.ErrAnalysisEmptyPattern
					}
					return domain.AnimeAnalysisResult{
						State:           domain.AnimeAnalysisStateUnrecognized,
						TorrentHash:     req.TorrentHash,
						DefaultStrategy: domain.StrategyFlatRename,
						VoiceGroups:     []domain.AnimeGroupSummary{{Name: "StudioBand", Enabled: true, Order: 1}},
						SubtitleGroups:  []domain.AnimeGroupSummary{{Name: "SubA", Enabled: true, Order: 1}},
						ConflictGroups: []domain.AnimeEpisodeConflictGroup{
							{
								EpisodeNumber: 2,
								EpisodeCode:   "E02",
								Videos: []domain.AnimeFileEntry{
									{Path: "e2-a.mkv", Role: domain.AnimeFileRoleMain},
									{Path: "e2-b.mkv", Role: domain.AnimeFileRoleSkip},
								},
							},
						},
					}, nil
				},
			},
		})
		require.NoError(t, err)

		vals := url.Values{
			"type":                {"anime"},
			"hash":                {"ani-unrec"},
			"manual":              {"0"},
			"matched_pattern":     {""},
			"pattern":             {""},
			"title":               {"Picked Anime Title"},
			"season":              {"4"},
			"selected_strategy":   {string(domain.StrategyRemux)},
			"voice_group_name_0":  {"StudioBand"},
			"voice_group_order_0": {"2"},
			"sub_group_name_0":    {"SubA"},
			"sub_group_enabled_0": {"1"},
			"sub_group_order_0":   {"1"},
			"ep_num_0":            {"2"},
			"ep_0_path_0":         {"e2-a.mkv"},
			"ep_0_role_0":         {"extra"},
			"ep_0_path_1":         {"e2-b.mkv"},
			"ep_0_role_1":         {"main"},
			"lookup_return":       {"1"},
		}
		rec := doPostForm(t, h, "/zamazka/analysis", vals)
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, gotReq.ManualSubmitted)
		doc := parseDoc(t, rec.Body.String())
		titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
		seasonVal, _ := doc.Find(`input[name="season"]`).Attr("value")
		stratVal, _ := doc.Find(`input[name="selected_strategy"]`).Attr("value")
		require.Equal(t, "Picked Anime Title", titleVal)
		require.Equal(t, "4", seasonVal)
		require.Equal(t, string(domain.StrategyRemux), stratVal)
		ep0Role, _ := doc.Find(`select[name="ep_0_role_0"] option[selected]`).Attr("value")
		ep1Role, _ := doc.Find(`select[name="ep_0_role_1"] option[selected]`).Attr("value")
		require.Equal(t, "extra", ep0Role)
		require.Equal(t, "main", ep1Role)
		vgOrder, _ := doc.Find(`input[name="voice_group_order_0"]`).Attr("value")
		require.Equal(t, "2", vgOrder)
		_, vgChecked := doc.Find(`input[name="voice_group_enabled_0"]`).Attr("checked")
		require.False(t, vgChecked)
	})
}

func TestExternalLookup_AnalysisErrorPages(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		lookupErr   error
		wantStatus  int
		wantText    string
	}{
		{"movie torrent not found", "kino", domain.ErrAnalysisDownloadNotFound, http.StatusNotFound, "не найдена"},
		{"series qb unavailable", "serial", domain.ErrAnalysisQBittorrentUnavailable, http.StatusServiceUnavailable, "qBittorrent"},
		{"anime qb rejected", "anime", domain.ErrAnalysisQBittorrentRejected, http.StatusBadGateway, "отклонил"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &fakeLookupService{
				state: readyLookupState(),
				analysisFn: func(context.Context, *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
					return nil, tc.lookupErr
				},
			}
			h, err := NewHandler("/zamazka", Dependencies{
				ExternalLookup: lookup,
				MovieAnalysis:  &fakeMovieAnalysisService{},
			})
			require.NoError(t, err)

			rec := doPostForm(t, h, "/zamazka/analysis/lookup", url.Values{
				"type":          {tc.contentType},
				"hash":          {"missing-h"},
				"lookup_source": {"files"},
			})
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Contains(t, rec.Body.String(), tc.wantText)
			require.NotContains(t, rec.Body.String(), "Подставить выбранное")
			require.NotContains(t, rec.Body.String(), "Искать снова")
		})
	}
}

func TestExternalLookup_PostActionBlockedAndAvailableRoundtrip(t *testing.T) {
	t.Run("blocked card does not call LookupForPostAction", func(t *testing.T) {
		lookup := &fakeLookupService{state: readyLookupState()}
		postSvc := &stubPostActionsService{
			loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:           key,
					ContentType:   key.ContentType,
					Available:     false,
					BlockedReason: "Файлы раздачи отсутствуют на диске.",
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{
			ExternalLookup: lookup,
			PostActions:    postSvc,
		})
		require.NoError(t, err)

		rec := doPostForm(t, h, "/zamazka/history/kino/uuid-blocked/edit/lookup", url.Values{
			"revision":      {"rev-1"},
			"title":         {"Old"},
			"lookup_source": {"title"},
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Empty(t, lookup.postActionCalls)
		require.Contains(t, rec.Body.String(), "Действия над файлами заблокированы")
		require.Contains(t, rec.Body.String(), "Файлы раздачи отсутствуют на диске.")
	})

	t.Run("available card preserves revision and scalar fields on confirm and cancel", func(t *testing.T) {
		lookup := &fakeLookupService{
			state: readyLookupState(),
			postActionFn: func(_ context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error) {
				return &domain.ExternalLookupResult{
					Source: req.Source,
					Query:  "Blade Runner",
					Candidates: []domain.ExternalLookupCandidate{
						{Title: "Бегущий по лезвию", Context: "1982"},
					},
				}, nil
			},
		}
		postSvc := &stubPostActionsService{
			loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:         key,
					ContentType: key.ContentType,
					Available:   true,
					Revision:    "rev-42",
					Title:       "Blade Runner",
				}, nil
			},
			previewFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:          req.Key,
					ContentType:  req.Key.ContentType,
					Available:    true,
					Revision:     req.Revision,
					Title:        req.Title,
					Year:         req.Year,
					MovieVersion: req.MovieVersion,
					Season:       req.Season,
					Pattern:      req.Pattern,
				}, nil
			},
		}
		h, err := NewHandler("/zamazka", Dependencies{
			ExternalLookup: lookup,
			PostActions:    postSvc,
		})
		require.NoError(t, err)

		rec := doPostForm(t, h, "/zamazka/history/kino/uuid-ok/edit/lookup", url.Values{
			"revision":      {"rev-42"},
			"title":         {"Blade Runner"},
			"year":          {"1982"},
			"movie_version": {"Final Cut"},
			"season":        {"01"},
			"pattern":       {"%t (%y) %v"},
			"lookup_source": {"files"},
		})
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, lookup.postActionCalls, 1)
		require.Equal(t, domain.ExternalLookupSourceFiles, lookup.postActionCalls[0].Source)

		doc := parseDoc(t, rec.Body.String())
		confirmForm := findFormByActionAndButton(doc, "/zamazka/history/kino/uuid-ok/edit", "Применить")
		require.Nil(t, confirmForm)
		confirmForm = findFormByActionAndButton(doc, "/zamazka/history/kino/uuid-ok/edit", "Подставить выбранное")
		require.NotNil(t, confirmForm)
		confirmVals := formHiddenValues(confirmForm)
		confirmVals.Set("title", "Бегущий по лезвию")
		confirmRec := doPostForm(t, h, "/zamazka/history/kino/uuid-ok/edit", confirmVals)
		require.Equal(t, http.StatusOK, confirmRec.Code)
		require.Len(t, postSvc.previewCalls, 1)
		require.Equal(t, domain.HistoryRevision("rev-42"), postSvc.previewCalls[0].Revision)
		require.Equal(t, "Бегущий по лезвию", postSvc.previewCalls[0].Title)
		require.Equal(t, "1982", postSvc.previewCalls[0].Year)
		require.Equal(t, "Final Cut", postSvc.previewCalls[0].MovieVersion)
		require.Equal(t, "01", postSvc.previewCalls[0].Season)
		require.Equal(t, "%t (%y) %v", postSvc.previewCalls[0].Pattern)
		require.Empty(t, postSvc.applyCalls)

		cancelForm := findFormByActionAndButton(doc, "/zamazka/history/kino/uuid-ok/edit", "Оставить прежнее")
		require.NotNil(t, cancelForm)
		cancelRec := doPostForm(t, h, "/zamazka/history/kino/uuid-ok/edit", formHiddenValues(cancelForm))
		require.Equal(t, http.StatusOK, cancelRec.Code)
		require.Len(t, postSvc.previewCalls, 2)
		require.Equal(t, "Blade Runner", postSvc.previewCalls[1].Title)
		require.Equal(t, domain.HistoryRevision("rev-42"), postSvc.previewCalls[1].Revision)
		require.Empty(t, postSvc.applyCalls)
	})
}

func TestExternalLookup_ResultStatesEmptyErrorsAndNoSecretLeaks(t *testing.T) {
	rawDetail := "upstream-diagnostic-detail-999"
	cases := []struct {
		name      string
		res       *domain.ExternalLookupResult
		wantText  string
		wantClass string
		wantRetry bool
	}{
		{
			name:      "empty candidates",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Query: "unknown"},
			wantText:  "Подходящих вариантов не найдено",
			wantRetry: false,
		},
		{
			name:      "bot challenge",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Query: "test", Err: errors.Join(domain.ErrExternalLookupBotChallenge, errors.New(rawDetail))},
			wantText:  "проверку защиты от автоматических запросов",
			wantClass: "is-danger",
			wantRetry: true,
		},
		{
			name:      "timeout",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Err: errors.Join(domain.ErrExternalLookupTimeout, errors.New(rawDetail))},
			wantText:  "Превышено время ожидания ответа от внешнего сервиса.",
			wantClass: "is-danger",
			wantRetry: true,
		},
		{
			name:      "bad response",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Err: errors.Join(domain.ErrExternalLookupBadResponse, errors.New(rawDetail))},
			wantText:  "Внешний сервис вернул некорректный ответ.",
			wantClass: "is-danger",
			wantRetry: true,
		},
		{
			name:      "unavailable",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Err: errors.Join(domain.ErrExternalLookupUnavailable, errors.New(rawDetail))},
			wantText:  "Внешний сервис сейчас недоступен.",
			wantClass: "is-danger",
			wantRetry: true,
		},
		{
			name:      "empty query",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceFiles, Err: domain.ErrExternalLookupEmptyQuery},
			wantText:  "Не удалось сформировать непустой поисковый запрос",
			wantClass: "is-info",
			wantRetry: true,
		},
		{
			name:      "disabled",
			res:       &domain.ExternalLookupResult{Source: domain.ExternalLookupSourceTitleField, Err: domain.ErrExternalLookupDisabled},
			wantText:  "Внешний поиск отключён в конфигурации.",
			wantClass: "is-warning",
			wantRetry: false,
		},
		{
			name: "misconfigured",
			res: &domain.ExternalLookupResult{
				Source: domain.ExternalLookupSourceTitleField,
				ConfigState: domain.ExternalLookupConfigState{
					Status:          domain.ExternalLookupMisconfigured,
					MisconfigReason: domain.ExternalLookupMisconfigInvalidTimeout,
				},
				Err: domain.ErrExternalLookupMisconfigured,
			},
			wantText:  externalLookupMisconfigText(domain.ExternalLookupMisconfigInvalidTimeout),
			wantClass: "is-warning",
			wantRetry: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &fakeLookupService{
				state: readyLookupState(),
				analysisFn: func(context.Context, *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
					return tc.res, nil
				},
			}
			h, err := NewHandler("/zamazka", Dependencies{
				ExternalLookup: lookup,
				MovieAnalysis:  &fakeMovieAnalysisService{},
			})
			require.NoError(t, err)

			rec := doPostForm(t, h, "/zamazka/analysis/lookup", url.Values{
				"type":  {"kino"},
				"hash":  {"h1"},
				"title": {"Keep Me"},
			})
			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			require.Contains(t, body, tc.wantText)
			require.NotContains(t, body, rawDetail)
			require.Contains(t, body, "Вернуться без изменений")
			if tc.wantClass != "" {
				require.Contains(t, body, tc.wantClass)
			}
			if tc.wantRetry {
				require.Contains(t, body, "Повторить")
			} else {
				require.NotContains(t, body, ">Повторить<")
			}
		})
	}
}

func TestExternalLookup_XSSEscapingAndCrossOriginAndNilService(t *testing.T) {
	xss := `<script>alert("x")</script>`
	escaped := `&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;`
	lookup := &fakeLookupService{
		state: readyLookupState(),
		analysisFn: func(_ context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
			return &domain.ExternalLookupResult{
				Source: req.Source,
				Query:  xss,
				Candidates: []domain.ExternalLookupCandidate{
					{Title: xss, Context: xss},
				},
			}, nil
		},
	}
	h, err := NewHandler("/zamazka", Dependencies{
		ExternalLookup: lookup,
		MovieAnalysis:  &fakeMovieAnalysisService{},
		PostActions:    &stubPostActionsService{},
	})
	require.NoError(t, err)

	rec := doPostForm(t, h, "/zamazka/analysis/lookup", url.Values{
		"type":    {"kino"},
		"hash":    {"h1"},
		"pattern": {xss},
		"title":   {xss},
	})
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.NotContains(t, body, xss)
	require.Contains(t, body, escaped)

	for _, target := range []string{"/zamazka/analysis/lookup", "/zamazka/history/serial/uuid-1/edit/lookup"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("type=kino&hash=h1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		csrfRec := httptest.NewRecorder()
		h.ServeHTTP(csrfRec, req)
		require.Equal(t, http.StatusForbidden, csrfRec.Code, target)
	}
	require.Len(t, lookup.analysisCalls, 1)
	require.Empty(t, lookup.postActionCalls)

	// Nil ExternalLookup does not panic on direct POST.
	hNil, err := NewHandler("/zamazka", Dependencies{
		MovieAnalysis: &fakeMovieAnalysisService{},
		PostActions:   &stubPostActionsService{},
	})
	require.NoError(t, err)
	recNilAnalysis := doPostForm(t, hNil, "/zamazka/analysis/lookup", url.Values{"type": {"kino"}, "hash": {"h1"}})
	require.Equal(t, http.StatusServiceUnavailable, recNilAnalysis.Code)
	recNilPost := doPostForm(t, hNil, "/zamazka/history/serial/uuid-1/edit/lookup", url.Values{"revision": {"r1"}})
	require.Equal(t, http.StatusServiceUnavailable, recNilPost.Code)
}

func TestCollectPreservedFormFields(t *testing.T) {
	form := url.Values{
		"z":             {"last"},
		"a":             {"one", "two"},
		"lookup_source": {"files"},
		"lookup_action": {"search"},
		"lookup_return": {"1"},
		"title":         {"secret"},
	}
	got := collectPreservedFormFields(form, "title")
	require.Equal(t, []preservedFormField{
		{Name: "a", Value: "one"},
		{Name: "a", Value: "two"},
		{Name: "z", Value: "last"},
	}, got)
	require.Nil(t, collectPreservedFormFields(nil))
}

func TestExternalLookup_UnrecognizedInitialPatternOnReturn(t *testing.T) {
	const (
		defaultPat = "[%*]%t S%s ep.%e%*"
		editedPat  = "[%*] %t %e [%*]"
	)

	t.Run("movie", func(t *testing.T) {
		var gotReq domain.MovieAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			MovieAnalysis: &fakeMovieAnalysisService{
				analyzeFn: func(_ context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
					gotReq = req
					return domain.MovieAnalysisResult{
						State:           domain.MovieAnalysisStateUnrecognized,
						TorrentHash:     req.TorrentHash,
						EditablePattern: defaultPat,
					}, nil
				},
			},
		})
		require.NoError(t, err)

		for _, tc := range []struct {
			name       string
			pattern    string
			lookupRet  string
			wantManual bool
		}{
			{name: "unchanged initial pattern on lookup return stays auto", pattern: defaultPat, lookupRet: "1", wantManual: false},
			{name: "edited pattern on lookup return becomes manual", pattern: editedPat, lookupRet: "1", wantManual: true},
			{name: "regular post without lookup return stays manual", pattern: defaultPat, lookupRet: "", wantManual: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vals := url.Values{
					"type":            {"kino"},
					"hash":            {"mov-init"},
					"manual":          {"0"},
					"matched_pattern": {""},
					"initial_pattern": {defaultPat},
					"pattern":         {tc.pattern},
					"title":           {"Picked Movie"},
				}
				if tc.lookupRet != "" {
					vals.Set("lookup_return", tc.lookupRet)
				}
				rec := doPostForm(t, h, "/zamazka/analysis", vals)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, tc.wantManual, gotReq.ManualSubmitted)
				if tc.lookupRet == "1" {
					doc := parseDoc(t, rec.Body.String())
					titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
					initVal, _ := doc.Find(`input[name="initial_pattern"]`).Attr("value")
					require.Equal(t, "Picked Movie", titleVal)
					require.Equal(t, defaultPat, initVal)
				}
			})
		}
	})

	t.Run("series", func(t *testing.T) {
		var gotReq domain.SeriesAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			SeriesAnalysis: &fakeSeriesAnalysisService{
				analyzeFn: func(_ context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
					gotReq = req
					return domain.SeriesAnalysisResult{
						State:           domain.SeriesAnalysisStateUnrecognized,
						TorrentHash:     req.TorrentHash,
						EditablePattern: defaultPat,
					}, nil
				},
			},
		})
		require.NoError(t, err)

		for _, tc := range []struct {
			name       string
			pattern    string
			lookupRet  string
			wantManual bool
		}{
			{name: "unchanged initial pattern on lookup return stays auto", pattern: defaultPat, lookupRet: "1", wantManual: false},
			{name: "edited pattern on lookup return becomes manual", pattern: editedPat, lookupRet: "1", wantManual: true},
			{name: "regular post without lookup return stays manual", pattern: defaultPat, lookupRet: "", wantManual: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vals := url.Values{
					"type":            {"serial"},
					"hash":            {"ser-init"},
					"manual":          {"0"},
					"matched_pattern": {""},
					"initial_pattern": {defaultPat},
					"pattern":         {tc.pattern},
					"title":           {"Picked Series"},
					"season":          {"2"},
				}
				if tc.lookupRet != "" {
					vals.Set("lookup_return", tc.lookupRet)
				}
				rec := doPostForm(t, h, "/zamazka/analysis", vals)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, tc.wantManual, gotReq.ManualSubmitted)
				if tc.lookupRet == "1" {
					doc := parseDoc(t, rec.Body.String())
					titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
					seasonVal, _ := doc.Find(`input[name="season"]`).Attr("value")
					initVal, _ := doc.Find(`input[name="initial_pattern"]`).Attr("value")
					require.Equal(t, "Picked Series", titleVal)
					require.Equal(t, "2", seasonVal)
					require.Equal(t, defaultPat, initVal)
				}
			})
		}
	})

	t.Run("anime", func(t *testing.T) {
		var gotReq domain.AnimeAnalysisRequest
		h, err := NewHandler("/zamazka", Dependencies{
			AnimeAnalysis: &fakeAnimeAnalysisService{
				analyzeFn: func(_ context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
					gotReq = req
					return domain.AnimeAnalysisResult{
						State:           domain.AnimeAnalysisStateUnrecognized,
						TorrentHash:     req.TorrentHash,
						EditablePattern: defaultPat,
					}, nil
				},
			},
		})
		require.NoError(t, err)

		for _, tc := range []struct {
			name       string
			pattern    string
			lookupRet  string
			wantManual bool
		}{
			{name: "unchanged initial pattern on lookup return stays auto", pattern: defaultPat, lookupRet: "1", wantManual: false},
			{name: "edited pattern on lookup return becomes manual", pattern: editedPat, lookupRet: "1", wantManual: true},
			{name: "regular post without lookup return stays manual", pattern: defaultPat, lookupRet: "", wantManual: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vals := url.Values{
					"type":            {"anime"},
					"hash":            {"ani-init"},
					"manual":          {"0"},
					"matched_pattern": {""},
					"initial_pattern": {defaultPat},
					"pattern":         {tc.pattern},
					"title":           {"Picked Anime"},
					"season":          {"1"},
				}
				if tc.lookupRet != "" {
					vals.Set("lookup_return", tc.lookupRet)
				}
				rec := doPostForm(t, h, "/zamazka/analysis", vals)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, tc.wantManual, gotReq.ManualSubmitted)
				if tc.lookupRet == "1" {
					doc := parseDoc(t, rec.Body.String())
					titleVal, _ := doc.Find(`input[name="title"]`).Attr("value")
					seasonVal, _ := doc.Find(`input[name="season"]`).Attr("value")
					initVal, _ := doc.Find(`input[name="initial_pattern"]`).Attr("value")
					require.Equal(t, "Picked Anime", titleVal)
					require.Equal(t, "1", seasonVal)
					require.Equal(t, defaultPat, initVal)
				}
			})
		}
	})
}
