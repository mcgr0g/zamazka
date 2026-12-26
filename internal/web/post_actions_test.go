package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type stubPostActionsService struct {
	inspectFn func(ctx context.Context, key domain.HistoryKey) (*domain.PostActionCardState, error)
	loadFn    func(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error)
	previewFn func(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error)
	applyFn   func(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error)
	posterFn  func(ctx context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error)
	saveNFOFn func(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)
	delNFOFn  func(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error)

	previewCalls []*domain.PostActionRenameRequest
	applyCalls   []*domain.PostActionRenameRequest
	posterCalls  []*domain.PostActionPosterRequest
	saveNFOCalls []*domain.PostActionNFORequest
	delNFOCalls  []*domain.PostActionNFORequest
}

func (s *stubPostActionsService) InspectCardState(ctx context.Context, key domain.HistoryKey) (*domain.PostActionCardState, error) {
	if s.inspectFn != nil {
		return s.inspectFn(ctx, key)
	}
	return &domain.PostActionCardState{
		Available: true,
		Revision:  domain.HistoryRevision("rev-1"),
	}, nil
}

func (s *stubPostActionsService) LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
	if s.loadFn != nil {
		return s.loadFn(ctx, key)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubPostActionsService) PreviewRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
	s.previewCalls = append(s.previewCalls, req)
	if s.previewFn != nil {
		return s.previewFn(ctx, req)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubPostActionsService) ApplyRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
	s.applyCalls = append(s.applyCalls, req)
	if s.applyFn != nil {
		return s.applyFn(ctx, req)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubPostActionsService) SavePoster(ctx context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error) {
	s.posterCalls = append(s.posterCalls, req)
	if s.posterFn != nil {
		return s.posterFn(ctx, req)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubPostActionsService) SaveNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	s.saveNFOCalls = append(s.saveNFOCalls, req)
	if s.saveNFOFn != nil {
		return s.saveNFOFn(ctx, req)
	}
	return nil, domain.ErrHistoryNotFound
}

func (s *stubPostActionsService) DeleteNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	s.delNFOCalls = append(s.delNFOCalls, req)
	if s.delNFOFn != nil {
		return s.delNFOFn(ctx, req)
	}
	return nil, domain.ErrHistoryNotFound
}

func newTestPostActionsHandler(t *testing.T, basePath string, hist *stubHistoryService, post *stubPostActionsService) http.Handler {
	t.Helper()
	var pa PostActionsService
	if post != nil {
		pa = post
	}
	h, err := NewHandler(basePath, Dependencies{
		Overview:    sampleWelcomeInfo(),
		History:     hist,
		PostActions: pa,
	})
	require.NoError(t, err)
	return h
}

func TestPostActionsCardStates(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "uuid-s1"}
	hist := &stubHistoryService{
		detailFn: func(_ context.Context, _ domain.HistoryKey) (domain.HistorySummary, error) {
			return sampleHistorySummary(domain.CategorySerial, "uuid-s1", ""), nil
		},
	}

	t.Run("active single-episode card with NFO and poster", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, got domain.HistoryKey) (*domain.PostActionCardState, error) {
				require.Equal(t, key, got)
				return &domain.PostActionCardState{
					Available:      true,
					Revision:       domain.HistoryRevision("rev-42"),
					PosterURL:      "https://example.com/poster.jpg",
					HasPoster:      true,
					PosterFileName: "poster.jpg",
					NFOEligible:    true,
					HasNFO:         true,
					NFOFileName:    "Frieren - S01E01.nfo",
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/edit"]`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/history/serial/uuid-s1/poster"]`).Length())
		require.Equal(t, "https://example.com/poster.jpg", doc.Find(`input[name="poster_url"]`).AttrOr("value", ""))
		require.Equal(t, "rev-42", doc.Find(`form[action="/zamazka/history/serial/uuid-s1/poster"] input[name="revision"]`).AttrOr("value", ""))
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/history/serial/uuid-s1/nfo"]`).Length())
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/history/serial/uuid-s1/nfo/delete"]`).Length())
		require.Contains(t, rec.Body.String(), "poster.jpg")
		require.Contains(t, rec.Body.String(), "Frieren - S01E01.nfo")
		require.Contains(t, rec.Body.String(), "Обновить nfo-файл")
		require.Contains(t, rec.Body.String(), "Удалить nfo-файл")
	})

	t.Run("ineligible NFO shows badge and reason", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return &domain.PostActionCardState{
					Available:           true,
					Revision:            domain.HistoryRevision("rev-10"),
					NFOEligible:         false,
					NFOIneligibleReason: "Доступно только для сериала или аниме с ровно одной серией (сейчас 7).",
					IsSingleFileTorrent: true,
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Zero(t, doc.Find(`form[action$="/nfo"]`).Length())
		require.Zero(t, doc.Find(`form[action$="/nfo/delete"]`).Length())
		require.Contains(t, rec.Body.String(), "Недоступно")
		require.Contains(t, rec.Body.String(), "ровно одной серией")
		require.Contains(t, rec.Body.String(), "-poster.")
	})

	t.Run("remux card shows remux poster hint and eligible uncreated NFO", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return &domain.PostActionCardState{
					Available:   true,
					Revision:    domain.HistoryRevision("rev-remux"),
					IsRemux:     true,
					NFOEligible: true,
					HasNFO:      false,
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Contains(t, rec.Body.String(), "целевой каталог медиатеки")
		require.Contains(t, rec.Body.String(), "без повторной переупаковки")
		require.Equal(t, 1, doc.Find(`form[action="/zamazka/history/serial/uuid-s1/nfo"]`).Length())
		require.Contains(t, rec.Body.String(), "Создать nfo-файл")
		require.Zero(t, doc.Find(`form[action="/zamazka/history/serial/uuid-s1/nfo/delete"]`).Length())
	})

	t.Run("blocked post-actions keep report delete and forget enabled", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return &domain.PostActionCardState{
					Available:     false,
					BlockedCode:   domain.PostActionBlockedTorrentAbsent,
					BlockedReason: "Загрузка отсутствует в qBittorrent.",
					Revision:      domain.HistoryRevision("rev-1"),
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="post-actions-blocked"]`).Length())
		require.Contains(t, rec.Body.String(), "Загрузка отсутствует в qBittorrent.")
		require.Zero(t, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/edit"]`).Length())
		_, posterDisabled := doc.Find(`input[name="poster_url"]`).Attr("disabled")
		require.True(t, posterDisabled)
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/report"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/confirm/delete"]`).Length())
		require.Equal(t, 1, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/confirm/forget"]`).Length())
	})

	t.Run("InspectCardState error does not break detail card", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return nil, errors.New("db hiccup")
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "Sample Title")
		require.Contains(t, rec.Body.String(), "Заблокировано")
		require.Contains(t, rec.Body.String(), `href="/zamazka/history/serial/uuid-s1/report"`)
	})

	t.Run("nil postActions preserves legacy card without forms", func(t *testing.T) {
		h := newTestPostActionsHandler(t, "/zamazka", hist, nil)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-s1")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Zero(t, doc.Find("form").Length())
		require.Zero(t, doc.Find(`[data-section="post-actions"]`).Length())
	})
}

func TestPostActionsEditAndPreview(t *testing.T) {
	hist := &stubHistoryService{}

	t.Run("GET edit renders form for movie with year and version", func(t *testing.T) {
		post := &stubPostActionsService{
			loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:             key,
					Revision:        domain.HistoryRevision("rev-m1"),
					ContentType:     domain.CategoryKino,
					Title:           "Arrival",
					Year:            "2016",
					MovieVersion:    "Extended",
					EditablePattern: "%t.%y.%*",
					OriginalNames:   []string{"Arrival.2016.1080p.mkv"},
					Available:       true,
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/kino/uuid-m1/edit")
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, "/zamazka/history/kino/uuid-m1/edit", doc.Find("form").AttrOr("action", ""))
		require.Equal(t, "2016", doc.Find(`input[name="year"]`).AttrOr("value", ""))
		require.Equal(t, "Extended", doc.Find(`input[name="movie_version"]`).AttrOr("value", ""))
		require.Zero(t, doc.Find(`input[name="season"]`).Length())
		require.Contains(t, rec.Body.String(), "Arrival.2016.1080p.mkv")
		require.Contains(t, rec.Body.String(), "%v")

		headRec := doHistoryRequest(t, h, http.MethodHead, "/zamazka/history/kino/uuid-m1/edit")
		require.Equal(t, http.StatusOK, headRec.Code)
		require.Empty(t, headRec.Body.String())
	})

	t.Run("GET edit blocked hides form", func(t *testing.T) {
		post := &stubPostActionsService{
			loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:           key,
					ContentType:   domain.CategorySerial,
					Title:         "Dark",
					Available:     false,
					BlockedReason: "Загрузка отсутствует в qBittorrent.",
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryRequest(t, h, http.MethodGet, "/zamazka/history/serial/uuid-d1/edit")
		require.Equal(t, http.StatusOK, rec.Code)
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="blocked"]`).Length())
		require.Zero(t, doc.Find("form").Length())
	})

	t.Run("POST edit preview for remux shows dir move NFO recreate and apply form", func(t *testing.T) {
		post := &stubPostActionsService{
			previewFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
				require.Equal(t, "Sousou no Frieren", req.Title)
				require.Equal(t, "01", req.Season)
				require.Equal(t, "[SubsPlease] %t - %e.%*", req.Pattern)
				require.False(t, req.DryRun)
				return &domain.PostActionEditView{
					Key:              req.Key,
					Revision:         req.Revision,
					ContentType:      domain.CategoryAnime,
					Strategy:         domain.StrategyRemux,
					Title:            req.Title,
					Season:           "S01",
					EditablePattern:  req.Pattern,
					OriginalNames:    []string{"[SubsPlease] Frieren - 01.mkv"},
					Available:        true,
					CurrentTargetDir: "/media/anime/Frieren/Season 01",
					PlannedTargetDir: "/media/anime/Sousou no Frieren/Season 01",
					DirWillMove:      true,
					HasNFO:           true,
					NFOFileName:      "Frieren - S01E01.nfo",
					WillRecreateNFO:  true,
					SingleFilePosterRename: &domain.PostActionPlannedRename{
						CurrentPath: "Frieren-poster.jpg",
						TargetPath:  "Sousou no Frieren-poster.jpg",
						Kind:        "poster",
					},
					PlannedRenames: []domain.PostActionPlannedRename{
						{
							CurrentPath: "Frieren - S01E01.mkv",
							TargetPath:  "Sousou no Frieren - S01E01.mkv",
							Kind:        "episode",
							EpisodeCode: "E01",
						},
					},
					HasChanges: true,
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, "/zamazka/history/anime/uuid-r1/edit", url.Values{
			"revision": {"rev-r1"},
			"title":    {"Sousou no Frieren"},
			"season":   {"01"},
			"pattern":  {"[SubsPlease] %t - %e.%*"},
		}, nil)
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-section="dir-move"]`).Length())
		require.Equal(t, 1, doc.Find(`[data-section="preview-plan"]`).Length())
		require.Equal(t, 1, doc.Find(`[data-section="nfo-recreate-notice"]`).Length())
		require.Equal(t, 1, doc.Find(`[data-section="single-file-poster-rename"]`).Length())
		applyForm := doc.Find(`form[action="/zamazka/history/anime/uuid-r1/edit/apply"]`)
		require.Equal(t, 1, applyForm.Length())
		require.Equal(t, 1, applyForm.Find(`button[name="dry_run"][value="1"]`).Length())
		require.Equal(t, 1, applyForm.Find(`button[name="dry_run"][value="0"]`).Length())
	})

	t.Run("POST edit validation error returns 422 and disables apply buttons", func(t *testing.T) {
		post := &stubPostActionsService{
			previewFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
				return &domain.PostActionEditView{
					Key:             req.Key,
					Revision:        req.Revision,
					ContentType:     domain.CategorySerial,
					Title:           req.Title,
					Season:          req.Season,
					EditablePattern: req.Pattern,
					Available:       true,
					ValidationError: "raw parser error",
				}, domain.ErrPostActionInvalidPattern
			},
		}
		h := newTestPostActionsHandler(t, "", hist, post)
		rec := doHistoryPost(t, h, "/history/serial/uuid-s1/edit", url.Values{
			"revision": {"rev-1"},
			"title":    {"Dark"},
			"season":   {"01"},
			"pattern":  {"%t_bad"},
		}, nil)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="validation-error"]`).Length())
		require.Zero(t, doc.Find(`form[action$="/edit/apply"]`).Length())
		require.Equal(t, "%t_bad", doc.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.NotContains(t, rec.Body.String(), "raw parser error")
	})

	t.Run("oversized edit form returns 400", func(t *testing.T) {
		post := &stubPostActionsService{}
		h := newTestPostActionsHandler(t, "", hist, post)
		big := strings.Repeat("a", maxHistoryFormBytes+1024)
		rec := doHistoryPost(t, h, "/history/serial/uuid-s1/edit", url.Values{"title": {big}}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, post.previewCalls)
	})
}

func TestPostActionsEditApplyOutcomesAndErrors(t *testing.T) {
	hist := &stubHistoryService{}
	target := "/zamazka/history/serial/uuid-s1/edit/apply"
	sameOrigin := map[string]string{"Origin": "http://example.com"}

	t.Run("DryRun renders blueprint and apply form preserving parameters", func(t *testing.T) {
		post := &stubPostActionsService{
			applyFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
				require.True(t, req.DryRun)
				return &domain.PostActionRenameOutcome{
					Key:              req.Key,
					DryRun:           true,
					Completed:        true,
					Title:            req.Title,
					Subtitle:         "S05",
					CurrentTargetDir: "/media/series/ST",
					NewTargetDir:     "/media/series/ST",
					Operations: []domain.PostActionPlannedRename{
						{CurrentPath: "ST - S05E01.mkv", TargetPath: "ST (2016) - S05E01.mkv", Kind: "episode", EpisodeCode: "E01"},
					},
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, target, url.Values{
			"revision": {"rev-7"},
			"title":    {"ST (2016)"},
			"season":   {"05"},
			"pattern":  {"%t.S%sE%e.%*"},
			"dry_run":  {"1"},
		}, sameOrigin)
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="dry_run"]`).Length())
		form := doc.Find(`form[action="/zamazka/history/serial/uuid-s1/edit/apply"]`)
		require.Equal(t, 1, form.Length())
		require.Equal(t, "rev-7", form.Find(`input[name="revision"]`).AttrOr("value", ""))
		require.Equal(t, "ST (2016)", form.Find(`input[name="title"]`).AttrOr("value", ""))
		require.Equal(t, "05", form.Find(`input[name="season"]`).AttrOr("value", ""))
		require.Equal(t, "%t.S%sE%e.%*", form.Find(`input[name="pattern"]`).AttrOr("value", ""))
		require.Equal(t, 1, form.Find(`button[name="dry_run"][value="0"]`).Length())
		require.Equal(t, 2, doc.Find(`a[href="/zamazka/history/serial/uuid-s1/edit"]`).Length())
	})

	t.Run("completed apply links back to card", func(t *testing.T) {
		post := &stubPostActionsService{
			applyFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
				require.False(t, req.DryRun)
				return &domain.PostActionRenameOutcome{
					Key:               req.Key,
					NewRevision:       domain.HistoryRevision("rev-8"),
					Completed:         true,
					HistoryUpdated:    true,
					ExternalSucceeded: true,
					Title:             req.Title,
					Operations: []domain.PostActionPlannedRename{
						{CurrentPath: "a.mkv", TargetPath: "b.mkv", Kind: "episode"},
					},
					Warnings: []string{"empty_dir_cleanup_failed"},
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, target, url.Values{
			"revision": {"rev-7"},
			"title":    {"ST (2016)"},
			"dry_run":  {"0"},
		}, sameOrigin)
		require.Equal(t, http.StatusOK, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="completed"]`).Length())
		require.Contains(t, rec.Body.String(), "Не удалось убрать один из пустых прежних каталогов")
		require.Equal(t, 2, doc.Find(`a[href="/zamazka/history/serial/uuid-s1"]`).Length())
	})

	t.Run("partial failure renders executed and remaining steps", func(t *testing.T) {
		post := &stubPostActionsService{
			applyFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
				return &domain.PostActionRenameOutcome{
					Key:             req.Key,
					FailedStepLabel: "E05",
					ExecutedSteps: []domain.PostActionStep{
						{Kind: domain.PostActionStepRenameFile, Outcome: domain.PostActionStepDone, SourcePath: "old1.mkv", TargetPath: "new1.mkv"},
					},
					RemainingSteps: []domain.PostActionStep{
						{Kind: domain.PostActionStepRenameFile, Outcome: domain.PostActionStepNotPerformed, SourcePath: "old5.mkv", TargetPath: "new5.mkv"},
					},
				}, domain.ErrPostActionPartialFailure
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, target, url.Values{
			"revision": {"rev-7"},
			"title":    {"ST"},
			"dry_run":  {"0"},
		}, sameOrigin)
		require.Equal(t, http.StatusInternalServerError, rec.Code)

		doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
		require.NoError(t, err)
		require.Equal(t, 1, doc.Find(`[data-state="partial-failure"]`).Length())
		require.Contains(t, doc.Find(`[data-section="executed-steps"]`).Text(), "new1.mkv")
		require.Contains(t, doc.Find(`[data-section="remaining-steps"]`).Text(), "new5.mkv")
		require.Contains(t, rec.Body.String(), "E05")
	})

	t.Run("revision conflict returns 409", func(t *testing.T) {
		post := &stubPostActionsService{
			applyFn: func(_ context.Context, _ *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
				return nil, domain.ErrHistoryRevisionConflict
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, target, url.Values{
			"revision": {"stale"},
			"title":    {"ST"},
			"dry_run":  {"0"},
		}, sameOrigin)
		require.Equal(t, http.StatusConflict, rec.Code)
	})

	t.Run("missing revision on non-dry-run returns 400", func(t *testing.T) {
		post := &stubPostActionsService{}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, target, url.Values{
			"title":   {"ST"},
			"dry_run": {"0"},
		}, sameOrigin)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, post.applyCalls)
	})
}

func TestPostActionsPosterAndNFO(t *testing.T) {
	sameOrigin := map[string]string{"Origin": "http://example.com"}
	hist := &stubHistoryService{
		detailFn: func(_ context.Context, _ domain.HistoryKey) (domain.HistorySummary, error) {
			return sampleHistorySummary(domain.CategorySerial, "uuid-s1", ""), nil
		},
	}

	t.Run("POST poster success renders saved status", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return &domain.PostActionCardState{
					Available:      true,
					Revision:       domain.HistoryRevision("rev-2"),
					PosterURL:      "https://img.example/p.jpg",
					HasPoster:      true,
					PosterFileName: "poster.jpg",
				}, nil
			},
			posterFn: func(_ context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error) {
				require.Equal(t, "https://img.example/p.jpg", req.PosterURL)
				return &domain.PostActionPosterOutcome{
					Key:         req.Key,
					NewRevision: domain.HistoryRevision("rev-2"),
					PosterURL:   req.PosterURL,
					FileName:    "poster.jpg",
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)
		rec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/poster", url.Values{
			"revision":   {"rev-1"},
			"poster_url": {"https://img.example/p.jpg"},
		}, sameOrigin)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "Постер сохранён")
		require.Contains(t, rec.Body.String(), "poster.jpg")
	})

	t.Run("POST poster errors preserve submitted URL and map statuses", func(t *testing.T) {
		cases := []struct {
			name   string
			err    error
			status int
		}{
			{"invalid url", domain.ErrPostActionInvalidPosterURL, http.StatusUnprocessableEntity},
			{"blocked url", domain.ErrPostActionPosterURLBlocked, http.StatusUnprocessableEntity},
			{"too large", domain.ErrPostActionPosterTooLarge, http.StatusUnprocessableEntity},
			{"invalid image", domain.ErrPostActionPosterInvalidImage, http.StatusUnprocessableEntity},
			{"fetch failed", domain.ErrPostActionPosterFetchFailed, http.StatusBadGateway},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				badURL := "https://bad.example/not-an-image"
				post := &stubPostActionsService{
					inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
						return &domain.PostActionCardState{
							Available: true,
							Revision:  domain.HistoryRevision("rev-1"),
							PosterURL: "https://old.example/old.jpg",
						}, nil
					},
					posterFn: func(_ context.Context, _ *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error) {
						return nil, tc.err
					},
				}
				h := newTestPostActionsHandler(t, "/zamazka", hist, post)
				rec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/poster", url.Values{
					"revision":   {"rev-1"},
					"poster_url": {badURL},
				}, sameOrigin)
				require.Equal(t, tc.status, rec.Code)

				doc, err := goquery.NewDocumentFromReader(strings.NewReader(rec.Body.String()))
				require.NoError(t, err)
				require.Equal(t, badURL, doc.Find(`input[name="poster_url"]`).AttrOr("value", ""))
				require.Equal(t, 1, doc.Find(`[data-state="poster-status"]`).Length())
			})
		}
	})

	t.Run("POST nfo save and delete outcomes and errors", func(t *testing.T) {
		post := &stubPostActionsService{
			inspectFn: func(_ context.Context, _ domain.HistoryKey) (*domain.PostActionCardState, error) {
				return &domain.PostActionCardState{
					Available:   true,
					Revision:    domain.HistoryRevision("rev-3"),
					NFOEligible: true,
					HasNFO:      true,
					NFOFileName: "Show - S01E01.nfo",
				}, nil
			},
			saveNFOFn: func(_ context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
				return &domain.PostActionNFOOutcome{
					Key:         req.Key,
					NewRevision: domain.HistoryRevision("rev-3"),
					Action:      "created",
					FileName:    "Show - S01E01.nfo",
				}, nil
			},
			delNFOFn: func(_ context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
				return &domain.PostActionNFOOutcome{
					Key:           req.Key,
					NewRevision:   domain.HistoryRevision("rev-4"),
					Action:        "deleted",
					FileName:      "Show - S01E01.nfo",
					AlreadyAbsent: true,
				}, nil
			},
		}
		h := newTestPostActionsHandler(t, "/zamazka", hist, post)

		saveRec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/nfo", url.Values{"revision": {"rev-2"}}, sameOrigin)
		require.Equal(t, http.StatusOK, saveRec.Code)
		require.Contains(t, saveRec.Body.String(), "Show - S01E01.nfo")

		delRec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/nfo/delete", url.Values{"revision": {"rev-3"}}, sameOrigin)
		require.Equal(t, http.StatusOK, delRec.Code)
		require.Contains(t, delRec.Body.String(), "уже отсутствовал")

		// 422 ineligible
		post.saveNFOFn = func(_ context.Context, _ *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
			return nil, domain.ErrPostActionNFONotEligible
		}
		ineligRec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/nfo", url.Values{"revision": {"rev-3"}}, sameOrigin)
		require.Equal(t, http.StatusUnprocessableEntity, ineligRec.Code)

		// 500 filesystem failure on delete
		post.delNFOFn = func(_ context.Context, _ *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
			return nil, domain.ErrPostActionFilesystemFailed
		}
		fsErrRec := doHistoryPost(t, h, "/zamazka/history/serial/uuid-s1/nfo/delete", url.Values{"revision": {"rev-3"}}, sameOrigin)
		require.Equal(t, http.StatusInternalServerError, fsErrRec.Code)
	})
}

func TestPostActionsCSRFProtection(t *testing.T) {
	hist := &stubHistoryService{}
	post := &stubPostActionsService{}
	h := newTestPostActionsHandler(t, "/zamazka", hist, post)
	crossSite := map[string]string{
		"Origin":         "https://evil.example",
		"Sec-Fetch-Site": "cross-site",
	}

	for _, path := range []string{
		"/zamazka/history/serial/uuid-s1/edit/apply",
		"/zamazka/history/serial/uuid-s1/poster",
		"/zamazka/history/serial/uuid-s1/nfo",
		"/zamazka/history/serial/uuid-s1/nfo/delete",
	} {
		rec := doHistoryPost(t, h, path, url.Values{"revision": {"rev-1"}, "title": {"X"}}, crossSite)
		require.Equal(t, http.StatusForbidden, rec.Code, "expected 403 for %s", path)
	}
	require.Empty(t, post.applyCalls)
	require.Empty(t, post.posterCalls)
	require.Empty(t, post.saveNFOCalls)
	require.Empty(t, post.delNFOCalls)
}

func TestPostActionsTemplatesEscapeXSS(t *testing.T) {
	xss := `<script>alert("pa-xss")</script>`
	hist := &stubHistoryService{
		detailFn: func(_ context.Context, _ domain.HistoryKey) (domain.HistorySummary, error) {
			return sampleHistorySummary(domain.CategorySerial, "uuid-xss", ""), nil
		},
	}
	post := &stubPostActionsService{
		loadFn: func(_ context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
			return &domain.PostActionEditView{
				Key:           key,
				ContentType:   domain.CategorySerial,
				Title:         xss,
				OriginalNames: []string{xss},
				Available:     true,
			}, nil
		},
		applyFn: func(_ context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
			return &domain.PostActionRenameOutcome{
				Key:       req.Key,
				Completed: true,
				Title:     xss,
			}, nil
		},
	}
	h := newTestPostActionsHandler(t, "", hist, post)

	editRec := doHistoryRequest(t, h, http.MethodGet, "/history/serial/uuid-xss/edit")
	require.NotContains(t, editRec.Body.String(), xss)

	resRec := doHistoryPost(t, h, "/history/serial/uuid-xss/edit/apply", url.Values{
		"revision": {"rev-1"},
		"title":    {xss},
		"dry_run":  {"0"},
	}, map[string]string{"Origin": "http://example.com"})
	require.NotContains(t, resRec.Body.String(), xss)
}
