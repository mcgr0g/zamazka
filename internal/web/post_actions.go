package web

import (
	_ "embed"
	"errors"
	"net/http"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/post_action_edit.html
var postActionEditTemplateSource string

//go:embed templates/post_action_result.html
var postActionResultTemplateSource string

const (
	postActionFormTitle        = "title"
	postActionFormSeason       = "season"
	postActionFormYear         = "year"
	postActionFormMovieVersion = "movie_version"
	postActionFormPattern      = "pattern"
	postActionFormRevision     = "revision"
	postActionFormDryRun       = "dry_run"
	postActionFormPosterURL    = "poster_url"

	postActionBadgeSaved   = "Постер сохранён"
	postActionBadgeError   = "Ошибка"
	postActionBadgeCreated = "Создан"
	postActionBadgeUpdated = "Обновлён"
	postActionBadgeDeleted = "Удалён"
	postActionBadgeAbsent  = "Уже отсутствовал"

	postActionNFOCreatedMsg = "nfo-файл создан: "
	postActionNFOUpdatedMsg = "nfo-файл обновлён: "
	postActionNFODeletedMsg = "nfo-файл удалён: "
	postActionNFOAbsentMsg  = "Файл уже отсутствовал на диске, ссылка убрана из истории."

	postActionErrInvalidRequest = "Некорректный запрос для выполнения действия."
	postActionErrInvalidForm    = "Некорректные данные формы или превышен допустимый размер (64 КБ)."
	postActionErrMissingRev     = "Отсутствует ревизия карточки. Обновите страницу и повторите действие."

	postActionKindExtra = "extra"
	tagClassDanger      = "is-danger"
	tagClassWarning     = "is-warning"
	outcomeLabelUnknown = "исход неизвестен"
)

type placeholderHelpItem struct {
	Token       string
	Description string
}

type postActionRenameRow struct {
	SourcePath  string
	CurrentPath string
	TargetPath  string
	KindLabel   string
	EpisodeCode string
}

type postActionEditViewData struct {
	StylesheetURL          string
	PageTitle              string
	BackURL                string
	EditURL                string
	ApplyURL               string
	ContentTypeLabel       string
	StrategyLabel          string
	Title                  string
	Subtitle               string
	Season                 string
	Year                   string
	MovieVersion           string
	Pattern                string
	Revision               string
	IsMovie                bool
	IsRemux                bool
	Available              bool
	BlockedReason          string
	ErrorMessage           string
	ValidationError        string
	OriginalNames          []string
	Placeholders           []placeholderHelpItem
	CurrentTargetDir       string
	PlannedTargetDir       string
	DirWillMove            bool
	HasNFO                 bool
	NFOFileName            string
	WillRecreateNFO        bool
	SingleFilePosterRename *postActionRenameRow
	PlannedRenames         []postActionRenameRow
	HasPreview             bool
	HasChanges             bool
	Warnings               []string
	ExternalLookup         externalLookupBlockView
}

type postActionStepRow struct {
	KindLabel    string
	SourcePath   string
	TargetPath   string
	Label        string
	OutcomeLabel string
	OutcomeClass string
}

type postActionResultViewData struct {
	StylesheetURL    string
	PageTitle        string
	BackURL          string
	DetailURL        string
	EditURL          string
	ApplyURL         string
	IsDryRun         bool
	IsCompleted      bool
	IsError          bool
	IsPartialFailure bool
	HistoryUpdated   bool
	ErrorMessage     string
	ErrorBannerClass string
	FailedStepLabel  string
	Title            string
	Subtitle         string
	Revision         string
	Season           string
	Year             string
	MovieVersion     string
	Pattern          string
	CurrentTargetDir string
	NewTargetDir     string
	DirChanged       bool
	Operations       []postActionRenameRow
	ExecutedSteps    []postActionStepRow
	RemainingSteps   []postActionStepRow
	Warnings         []string
}

func (h *appHandler) handlePostActionEditGet(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = postActionErrInvalidRequest
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	view, err := h.postActions.LoadEditForm(r.Context(), key)
	if err != nil {
		status, msg := postActionErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to load post-action edit form", "content_type", key.ContentType, "id", key.ID, "err", err)
		}
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = msg
		h.renderTemplate(w, r, status, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	data := h.buildPostActionEditViewData(view, false)
	h.renderTemplate(w, r, http.StatusOK, h.pages.postActionEdit, data, "post_action_edit")
}

func (h *appHandler) handlePostActionEditPreview(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = postActionErrInvalidRequest
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	req, err := parsePostActionRenameForm(w, r, key)
	if err != nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = postActionErrInvalidForm
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	view, previewErr := h.postActions.PreviewRename(r.Context(), req)
	if previewErr != nil {
		status, msg := postActionErrorResponse(previewErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to preview post-action rename", "content_type", key.ContentType, "id", key.ID, "err", previewErr)
		}
		if view != nil {
			data := h.buildPostActionEditViewData(view, false)
			if data.Available {
				data.ValidationError = msg
			}
			h.renderTemplate(w, r, status, h.pages.postActionEdit, data, "post_action_edit")
			return
		}
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = msg
		h.renderTemplate(w, r, status, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	data := h.buildPostActionEditViewData(view, true)
	h.renderTemplate(w, r, http.StatusOK, h.pages.postActionEdit, data, "post_action_edit")
}

func (h *appHandler) handlePostActionEditApply(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.basePostActionResultViewData(key, nil)
		data.IsError = true
		data.ErrorMessage = postActionErrInvalidRequest
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionResult, data, "post_action_result")
		return
	}

	req, err := parsePostActionRenameForm(w, r, key)
	if err != nil {
		data := h.basePostActionResultViewData(key, nil)
		data.IsError = true
		data.ErrorMessage = postActionErrInvalidForm
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionResult, data, "post_action_result")
		return
	}

	if !req.DryRun && req.Revision.Empty() {
		data := h.basePostActionResultViewData(key, req)
		data.IsError = true
		data.ErrorMessage = postActionErrMissingRev
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionResult, data, "post_action_result")
		return
	}

	outcome, applyErr := h.postActions.ApplyRename(r.Context(), req)
	status := http.StatusOK
	if applyErr != nil {
		status, _ = postActionErrorResponse(applyErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("post-action rename apply failed", "content_type", key.ContentType, "id", key.ID, "dry_run", req.DryRun, "err", applyErr)
		}
	}

	data := h.buildPostActionResultViewData(key, req, outcome, applyErr)
	h.renderTemplate(w, r, status, h.pages.postActionResult, data, "post_action_result")
}

func (h *appHandler) handlePostActionPosterPost(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err = r.ParseForm(); err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidForm)
		return
	}

	revision := strings.TrimSpace(r.PostFormValue(postActionFormRevision))
	posterURL := strings.TrimSpace(r.PostFormValue(postActionFormPosterURL))
	if revision == "" {
		h.renderPostActionCardWithFeedback(w, r, key, http.StatusBadRequest, &cardFeedback{
			posterSubmitted: true,
			posterURLValue:  posterURL,
			posterIsError:   true,
			posterBadge:     postActionBadgeError,
			posterMessage:   postActionErrMissingRev,
			posterClass:     dangerBannerClass,
		})
		return
	}

	outcome, saveErr := h.postActions.SavePoster(r.Context(), &domain.PostActionPosterRequest{
		Key:       key,
		Revision:  domain.HistoryRevision(revision),
		PosterURL: posterURL,
	})
	if saveErr != nil {
		status, msg := postActionErrorResponse(saveErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("post-action save poster failed", "content_type", key.ContentType, "id", key.ID, "err", saveErr)
		}
		h.renderPostActionCardWithFeedback(w, r, key, status, &cardFeedback{
			posterSubmitted: true,
			posterURLValue:  posterURL,
			posterIsError:   true,
			posterBadge:     postActionBadgeError,
			posterMessage:   msg,
			posterClass:     dangerBannerClass,
		})
		return
	}

	msg := "Постер сохранён"
	if outcome != nil && outcome.FileName != "" {
		msg = outcome.FileName
	}
	h.renderPostActionCardWithFeedback(w, r, key, http.StatusOK, &cardFeedback{
		posterSubmitted: true,
		posterURLValue:  posterURL,
		posterIsError:   false,
		posterBadge:     postActionBadgeSaved,
		posterMessage:   msg,
		posterClass:     successBannerClass,
	})
}

func (h *appHandler) handlePostActionNFOSavePost(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err = r.ParseForm(); err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidForm)
		return
	}

	revision := strings.TrimSpace(r.PostFormValue(postActionFormRevision))
	if revision == "" {
		h.renderPostActionCardWithFeedback(w, r, key, http.StatusBadRequest, &cardFeedback{
			nfoIsError: true,
			nfoBadge:   postActionBadgeError,
			nfoMessage: postActionErrMissingRev,
			nfoClass:   dangerBannerClass,
		})
		return
	}

	outcome, saveErr := h.postActions.SaveNFO(r.Context(), &domain.PostActionNFORequest{
		Key:      key,
		Revision: domain.HistoryRevision(revision),
	})
	if saveErr != nil {
		status, msg := postActionErrorResponse(saveErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("post-action save nfo failed", "content_type", key.ContentType, "id", key.ID, "err", saveErr)
		}
		h.renderPostActionCardWithFeedback(w, r, key, status, &cardFeedback{
			nfoIsError: true,
			nfoBadge:   postActionBadgeError,
			nfoMessage: msg,
			nfoClass:   dangerBannerClass,
		})
		return
	}

	badge := postActionBadgeCreated
	msg := postActionNFOCreatedMsg
	if outcome != nil && outcome.Action == "updated" {
		badge = postActionBadgeUpdated
		msg = postActionNFOUpdatedMsg
	}
	if outcome != nil && outcome.FileName != "" {
		msg += outcome.FileName
	}
	h.renderPostActionCardWithFeedback(w, r, key, http.StatusOK, &cardFeedback{
		nfoBadge:   badge,
		nfoMessage: msg,
		nfoClass:   successBannerClass,
	})
}

func (h *appHandler) handlePostActionNFODeletePost(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidRequest)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err = r.ParseForm(); err != nil {
		h.renderHistoryDetailError(w, r, key, http.StatusBadRequest, postActionErrInvalidForm)
		return
	}

	revision := strings.TrimSpace(r.PostFormValue(postActionFormRevision))
	if revision == "" {
		h.renderPostActionCardWithFeedback(w, r, key, http.StatusBadRequest, &cardFeedback{
			nfoIsError: true,
			nfoBadge:   postActionBadgeError,
			nfoMessage: postActionErrMissingRev,
			nfoClass:   dangerBannerClass,
		})
		return
	}

	outcome, delErr := h.postActions.DeleteNFO(r.Context(), &domain.PostActionNFORequest{
		Key:      key,
		Revision: domain.HistoryRevision(revision),
	})
	if delErr != nil {
		status, msg := postActionErrorResponse(delErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("post-action delete nfo failed", "content_type", key.ContentType, "id", key.ID, "err", delErr)
		}
		h.renderPostActionCardWithFeedback(w, r, key, status, &cardFeedback{
			nfoIsError: true,
			nfoBadge:   postActionBadgeError,
			nfoMessage: msg,
			nfoClass:   dangerBannerClass,
		})
		return
	}

	if outcome != nil && outcome.AlreadyAbsent {
		h.renderPostActionCardWithFeedback(w, r, key, http.StatusOK, &cardFeedback{
			nfoBadge:   postActionBadgeAbsent,
			nfoMessage: postActionNFOAbsentMsg,
			nfoClass:   "is-info is-light",
		})
		return
	}

	msg := postActionNFODeletedMsg
	if outcome != nil && outcome.FileName != "" {
		msg += outcome.FileName
	}
	h.renderPostActionCardWithFeedback(w, r, key, http.StatusOK, &cardFeedback{
		nfoBadge:   postActionBadgeDeleted,
		nfoMessage: msg,
		nfoClass:   successBannerClass,
	})
}

type cardFeedback struct {
	posterSubmitted bool
	posterURLValue  string
	posterIsError   bool
	posterBadge     string
	posterMessage   string
	posterClass     string

	nfoIsError bool
	nfoBadge   string
	nfoMessage string
	nfoClass   string
}

func (h *appHandler) renderHistoryDetailError(w http.ResponseWriter, r *http.Request, key domain.HistoryKey, status int, msg string) {
	backURL := h.prefix + "/history"
	if key.ContentType != "" {
		backURL = h.historyListURL(key.ContentType)
	}
	data := historyDetailViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		PageTitle:     "Сводка обогащения",
		BackURL:       backURL,
		ErrorMessage:  msg,
	}
	h.renderTemplate(w, r, status, h.pages.historyDetail, data, "history_detail")
}

func (h *appHandler) renderPostActionCardWithFeedback(w http.ResponseWriter, r *http.Request, key domain.HistoryKey, status int, fb *cardFeedback) {
	summary, err := h.history.Detail(r.Context(), key)
	if err != nil {
		detailStatus, msg := historyReadErrorResponse(err)
		if detailStatus == http.StatusInternalServerError {
			h.logger.Error("failed to reload history detail after post-action", "content_type", key.ContentType, "id", key.ID, "err", err)
		}
		if status == http.StatusOK {
			status = detailStatus
		}
		h.renderHistoryDetailError(w, r, key, status, nonEmptyOr(fb.posterMessage, nonEmptyOr(fb.nfoMessage, msg)))
		return
	}

	data := h.buildHistoryDetailViewData(&summary)
	h.applyPostActionCardState(r, key, &summary, &data)
	if fb.posterSubmitted {
		data.PosterURLValue = fb.posterURLValue
		data.PosterIsError = fb.posterIsError
		data.PosterStatusBadge = fb.posterBadge
		data.PosterStatusMessage = fb.posterMessage
		data.PosterStatusClass = fb.posterClass
	}
	if fb.nfoMessage != "" {
		data.NFOIsError = fb.nfoIsError
		data.NFOStatusBadge = fb.nfoBadge
		data.NFOStatusMessage = fb.nfoMessage
		data.NFOStatusClass = fb.nfoClass
	}
	h.renderTemplate(w, r, status, h.pages.historyDetail, data, "history_detail")
}

func (h *appHandler) applyPostActionCardState(r *http.Request, key domain.HistoryKey, summary *domain.HistorySummary, data *historyDetailViewData) {
	if h.postActions == nil {
		return
	}
	data.PostActionsEnabled = true
	data.EditURL = h.postActionEditURL(key)
	data.PosterActionURL = h.postActionPosterURL(key)
	data.NFOSaveURL = h.postActionNFOSaveURL(key)
	data.NFODeleteURL = h.postActionNFODeleteURL(key)
	data.Revision = string(summary.Revision)

	state, err := h.postActions.InspectCardState(r.Context(), key)
	if err != nil {
		h.logger.Warn("failed to inspect post-action card state", "content_type", key.ContentType, "id", key.ID, "err", err)
		data.PostAvailable = false
		data.PostBlockedReason = "Не удалось проверить доступность действий над файлами. Повторите попытку позже."
		data.IsRemux = data.CanDeleteRemuxOnly
		data.PosterHint = posterHintText(data.IsRemux, false)
		return
	}

	data.PostAvailable = state.Available
	data.PostBlockedReason = state.BlockedReason
	if !state.Revision.Empty() {
		data.Revision = string(state.Revision)
	}
	data.PosterURLValue = state.PosterURL
	data.HasPoster = state.HasPoster
	data.PosterFileName = state.PosterFileName
	data.IsRemux = state.IsRemux
	data.IsSingleFileTorrent = state.IsSingleFileTorrent
	data.PosterHint = posterHintText(state.IsRemux, state.IsSingleFileTorrent)
	data.NFOEligible = state.NFOEligible
	data.NFOIneligibleReason = state.NFOIneligibleReason
	data.HasNFO = state.HasNFO
	data.NFOFileName = state.NFOFileName
}

func posterHintText(isRemux, isSingleFile bool) string {
	switch {
	case isRemux:
		return "Скачивается в целевой каталог медиатеки и при обновлении заменяет прежний постер этой карточки."
	case isSingleFile:
		return "Для одиночного файла без собственной папки постер сохраняется рядом как <Имя>-poster.<ext> (при обновлении заменяет прежний)."
	default:
		return "Скачивается файлом в каталог загрузки и при обновлении заменяет прежний постер этой карточки."
	}
}

func parsePostActionRenameForm(w http.ResponseWriter, r *http.Request, key domain.HistoryKey) (*domain.PostActionRenameRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	return &domain.PostActionRenameRequest{
		Key:          key,
		Revision:     domain.HistoryRevision(strings.TrimSpace(r.PostFormValue(postActionFormRevision))),
		Title:        strings.TrimSpace(r.PostFormValue(postActionFormTitle)),
		Season:       strings.TrimSpace(r.PostFormValue(postActionFormSeason)),
		Year:         strings.TrimSpace(r.PostFormValue(postActionFormYear)),
		MovieVersion: strings.TrimSpace(r.PostFormValue(postActionFormMovieVersion)),
		Pattern:      strings.TrimSpace(r.PostFormValue(postActionFormPattern)),
		DryRun:       strings.TrimSpace(r.PostFormValue(postActionFormDryRun)) == "1",
	}, nil
}

func (h *appHandler) basePostActionEditViewData(key domain.HistoryKey) postActionEditViewData {
	backURL := h.prefix + "/history"
	editURL := ""
	applyURL := ""
	if key.Valid() {
		backURL = h.historyDetailURL(key)
		editURL = h.postActionEditURL(key)
		applyURL = h.postActionEditApplyURL(key)
	}
	return postActionEditViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		PageTitle:        "Правка названия",
		BackURL:          backURL,
		EditURL:          editURL,
		ApplyURL:         applyURL,
		ContentTypeLabel: historyContentTypeLabel(key.ContentType),
		IsMovie:          key.ContentType == domain.CategoryKino,
		Placeholders:     postActionPlaceholders(key.ContentType),
	}
}

func (h *appHandler) buildPostActionEditViewData(view *domain.PostActionEditView, previewComputed bool) postActionEditViewData {
	data := h.basePostActionEditViewData(view.Key)
	data.PageTitle = "Правка названия — " + nonEmptyOr(view.Title, view.Key.ID)
	data.StrategyLabel = historyStrategyLabel(view.ContentType, view.Strategy)
	data.Title = view.Title
	data.Subtitle = view.Subtitle
	data.Season = view.Season
	data.Year = view.Year
	data.MovieVersion = view.MovieVersion
	data.Pattern = nonEmptyOr(view.EditablePattern, view.Pattern)
	data.Revision = string(view.Revision)
	data.IsMovie = view.ContentType == domain.CategoryKino
	data.IsRemux = view.ContentType == domain.CategoryAnime && view.Strategy == domain.StrategyRemux
	data.Available = view.Available
	data.BlockedReason = view.BlockedReason
	data.ValidationError = view.ValidationError
	data.OriginalNames = view.OriginalNames
	data.Placeholders = postActionPlaceholders(view.ContentType)
	data.CurrentTargetDir = view.CurrentTargetDir
	data.PlannedTargetDir = view.PlannedTargetDir
	data.DirWillMove = view.DirWillMove
	data.HasNFO = view.HasNFO
	data.NFOFileName = view.NFOFileName
	data.WillRecreateNFO = view.WillRecreateNFO
	data.HasChanges = view.HasChanges
	data.Warnings = translatePostActionWarnings(view.Warnings)
	data.PlannedRenames = toPostActionRenameRows(view.PlannedRenames)
	if view.SingleFilePosterRename != nil {
		row := toPostActionRenameRow(view.SingleFilePosterRename)
		data.SingleFilePosterRename = &row
	}
	data.HasPreview = previewComputed && view.Available && view.ValidationError == ""
	data.ExternalLookup = h.buildExternalLookupBlock(view.Title, h.postActionEditLookupURL(view.Key), lookupFilesLabelPostAction)
	return data
}

func (h *appHandler) basePostActionResultViewData(key domain.HistoryKey, req *domain.PostActionRenameRequest) postActionResultViewData {
	detailURL := h.prefix + "/history"
	editURL := ""
	applyURL := ""
	if key.Valid() {
		detailURL = h.historyDetailURL(key)
		editURL = h.postActionEditURL(key)
		applyURL = h.postActionEditApplyURL(key)
	}
	data := postActionResultViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		PageTitle:     "Результат правки",
		BackURL:       detailURL,
		DetailURL:     detailURL,
		EditURL:       editURL,
		ApplyURL:      applyURL,
	}
	if req != nil {
		data.Revision = string(req.Revision)
		data.Title = req.Title
		data.Season = req.Season
		data.Year = req.Year
		data.MovieVersion = req.MovieVersion
		data.Pattern = req.Pattern
	}
	return data
}

func (h *appHandler) buildPostActionResultViewData(
	key domain.HistoryKey,
	req *domain.PostActionRenameRequest,
	outcome *domain.PostActionRenameOutcome,
	applyErr error,
) postActionResultViewData {
	data := h.basePostActionResultViewData(key, req)
	if outcome != nil {
		if !outcome.NewRevision.Empty() {
			data.Revision = string(outcome.NewRevision)
		}
		data.IsDryRun = outcome.DryRun
		data.HistoryUpdated = outcome.HistoryUpdated
		data.Title = nonEmptyOr(outcome.Title, data.Title)
		data.Subtitle = outcome.Subtitle
		data.CurrentTargetDir = outcome.CurrentTargetDir
		data.NewTargetDir = outcome.NewTargetDir
		data.DirChanged = outcome.CurrentTargetDir != "" && outcome.NewTargetDir != "" &&
			filepath.Clean(outcome.CurrentTargetDir) != filepath.Clean(outcome.NewTargetDir)
		data.FailedStepLabel = outcome.FailedStepLabel
		data.Operations = toPostActionRenameRows(outcome.Operations)
		data.ExecutedSteps = toPostActionStepRows(outcome.ExecutedSteps)
		data.RemainingSteps = toPostActionStepRows(outcome.RemainingSteps)
		data.Warnings = translatePostActionWarnings(outcome.Warnings)
	}

	if applyErr != nil {
		_, msg := postActionErrorResponse(applyErr)
		data.IsError = true
		data.IsPartialFailure = len(data.ExecutedSteps) > 0 || len(data.RemainingSteps) > 0 ||
			errors.Is(applyErr, domain.ErrPostActionPartialFailure) ||
			errors.Is(applyErr, domain.ErrPostActionHistorySaveFailed)
		data.ErrorMessage = msg
		data.ErrorBannerClass = dangerBannerClass
		return data
	}

	if data.IsDryRun {
		data.BackURL = data.EditURL
		return data
	}
	data.IsCompleted = true
	return data
}

func postActionPlaceholders(contentType domain.DownloadCategory) []placeholderHelpItem {
	if contentType == domain.CategoryKino {
		return []placeholderHelpItem{
			{Token: "%t", Description: "название"},
			{Token: "%y", Description: "год"},
			{Token: "%v", Description: "версия / издание"},
			{Token: "%*", Description: "пропуск текста"},
		}
	}
	return []placeholderHelpItem{
		{Token: "%t", Description: "название"},
		{Token: "%s", Description: "сезон"},
		{Token: "%e", Description: "номер серии"},
		{Token: "%*", Description: "пропуск текста"},
	}
}

func toPostActionRenameRow(r *domain.PostActionPlannedRename) postActionRenameRow {
	return postActionRenameRow{
		SourcePath:  r.SourcePath,
		CurrentPath: r.CurrentPath,
		TargetPath:  r.TargetPath,
		KindLabel:   postActionRenameKindLabel(r.Kind),
		EpisodeCode: r.EpisodeCode,
	}
}

func toPostActionRenameRows(items []domain.PostActionPlannedRename) []postActionRenameRow {
	if len(items) == 0 {
		return nil
	}
	out := make([]postActionRenameRow, 0, len(items))
	for i := range items {
		out = append(out, toPostActionRenameRow(&items[i]))
	}
	return out
}

func toPostActionStepRows(items []domain.PostActionStep) []postActionStepRow {
	if len(items) == 0 {
		return nil
	}
	out := make([]postActionStepRow, 0, len(items))
	for i := range items {
		s := &items[i]
		label, class := postActionStepOutcomeLabel(s.Outcome)
		out = append(out, postActionStepRow{
			KindLabel:    postActionStepKindLabel(s.Kind),
			SourcePath:   s.SourcePath,
			TargetPath:   s.TargetPath,
			Label:        s.Label,
			OutcomeLabel: label,
			OutcomeClass: class,
		})
	}
	return out
}

func postActionRenameKindLabel(kind string) string {
	switch kind {
	case "movie":
		return "фильм"
	case "episode":
		return "серия"
	case "track":
		return "дорожка"
	case "poster":
		return "постер"
	case postActionKindExtra:
		return postActionKindExtra
	default:
		return kind
	}
}

func postActionStepKindLabel(kind domain.PostActionStepKind) string {
	switch kind {
	case domain.PostActionStepRenameFile:
		return "Переименование файла"
	case domain.PostActionStepMoveArtifact:
		return "Перенос файла"
	case domain.PostActionStepRenamePoster:
		return "Переименование постера"
	case domain.PostActionStepRecreateNFO:
		return "Пересоздание nfo-файла"
	case domain.PostActionStepRemoveOldNFO:
		return "Удаление старого nfo-файла"
	case domain.PostActionStepCleanupDir:
		return "Удаление пустого каталога"
	case domain.PostActionStepUpdateHistory:
		return "Обновление истории"
	default:
		return string(kind)
	}
}

func postActionStepOutcomeLabel(outcome domain.PostActionStepOutcome) (label, class string) {
	switch outcome {
	case domain.PostActionStepDone:
		return "выполнено", "is-success"
	case domain.PostActionStepAlreadyAbsent:
		return "уже отсутствовало", "is-info"
	case domain.PostActionStepNotPerformed:
		return "не выполнено", lightTagClass
	case domain.PostActionStepError:
		return "ошибка", tagClassDanger
	case domain.PostActionStepUnknown:
		return outcomeLabelUnknown, tagClassWarning
	default:
		return string(outcome), lightTagClass
	}
}

func translatePostActionWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		switch w {
		case "old_nfo_cleanup_failed":
			out = append(out, "Не удалось удалить прежний nfo-файл после создания нового.")
		case "empty_dir_cleanup_failed":
			out = append(out, "Не удалось убрать один из пустых прежних каталогов.")
		default:
			out = append(out, w)
		}
	}
	return out
}

func (h *appHandler) postActionEditURL(key domain.HistoryKey) string {
	return h.historyDetailURL(key) + "/edit"
}

func (h *appHandler) postActionEditApplyURL(key domain.HistoryKey) string {
	return h.historyDetailURL(key) + "/edit/apply"
}

func (h *appHandler) postActionPosterURL(key domain.HistoryKey) string {
	return h.historyDetailURL(key) + "/poster"
}

func (h *appHandler) postActionNFOSaveURL(key domain.HistoryKey) string {
	return h.historyDetailURL(key) + "/nfo"
}

func (h *appHandler) postActionNFODeleteURL(key domain.HistoryKey) string {
	return h.historyDetailURL(key) + "/nfo/delete"
}

type postActionErrorMapping struct {
	target  error
	status  int
	message string
}

var postActionErrorMappings = []postActionErrorMapping{
	{domain.ErrPostActionInvalidRequest, http.StatusBadRequest, postActionErrInvalidRequest},
	{domain.ErrHistoryNotFound, http.StatusNotFound, "Карточка истории не найдена."},
	{domain.ErrHistoryRevisionConflict, http.StatusConflict, "Данные карточки изменились после открытия страницы. Обновите страницу и повторите действие."},
	{domain.ErrPostActionQBUnavailable, http.StatusServiceUnavailable, "qBittorrent недоступен. Повторите попытку позже."},
	{domain.ErrPostActionTorrentAbsent, http.StatusConflict, "Загрузка отсутствует в qBittorrent."},
	{domain.ErrPostActionFilesDiverged, http.StatusConflict, "Текущие файлы загрузки в qBittorrent не соответствуют истории."},
	{domain.ErrPostActionRemuxMissing, http.StatusConflict, "Каталог или файлы переупаковки не найдены на диске."},
	{domain.ErrPostActionInvalidPattern, http.StatusUnprocessableEntity, "Паттерн некорректен или не распознал исходные имена файлов. Проверьте плейсхолдеры и повторите предпросмотр."},
	{domain.ErrPostActionInvalidInput, http.StatusUnprocessableEntity, "Проверьте введённые поля: название не должно быть пустым, а год должен состоять из 4 цифр."},
	{domain.ErrPostActionTargetConflict, http.StatusUnprocessableEntity, "Целевой путь файла конфликтует с другим существующим файлом. Измените параметры."},
	{domain.ErrPostActionInvalidPosterURL, http.StatusUnprocessableEntity, "Некорректная ссылка на постер. Допускаются только HTTP/HTTPS-ссылки без логина и пароля."},
	{domain.ErrPostActionPosterURLBlocked, http.StatusUnprocessableEntity, "Указанный адрес постера запрещён по соображениям безопасности."},
	{domain.ErrPostActionPosterTooLarge, http.StatusUnprocessableEntity, "Размер изображения превышает допустимый лимит (10 МБ). Прежний постер не изменён."},
	{domain.ErrPostActionPosterInvalidImage, http.StatusUnprocessableEntity, "По ссылке получено не изображение (ожидается JPEG, PNG или WebP). Прежний постер не изменён."},
	{domain.ErrPostActionPosterFetchFailed, http.StatusBadGateway, "Не удалось скачать изображение по указанной ссылке. Прежний постер не изменён."},
	{domain.ErrPostActionNFONotEligible, http.StatusUnprocessableEntity, "nfo-файл доступен только для сериала или аниме с ровно одной серией."},
	{domain.ErrPostActionHistorySaveFailed, http.StatusInternalServerError, "Внешние изменения выполнены, но не удалось сохранить обновлённые данные в истории."},
	{domain.ErrPostActionQBOutcomeUnknown, http.StatusBadGateway, "Исход операции в qBittorrent неизвестен. Проверьте состояние загрузки в клиенте перед повтором."},
	{domain.ErrPostActionQBRejected, http.StatusBadGateway, "qBittorrent отклонил переименование файла."},
	{domain.ErrPostActionPartialFailure, http.StatusInternalServerError, "Переименование остановилось на ошибке. Выполненные и оставшиеся шаги показаны ниже."},
	{domain.ErrPostActionFilesystemFailed, http.StatusInternalServerError, "Не удалось выполнить операцию с файлом на диске. Проверьте права доступа."},
}

func postActionErrorResponse(err error) (status int, message string) {
	for _, m := range postActionErrorMappings {
		if errors.Is(err, m.target) {
			return m.status, m.message
		}
	}
	return http.StatusInternalServerError, "Не удалось выполнить действие. Подробности записаны в журнал."
}
