package web

import (
	_ "embed"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/external_lookup.html
var externalLookupTemplateSource string

const (
	analysisLookupSuffix       = "/analysis/lookup"
	lookupSourceFormField      = "lookup_source"
	lookupActionFormField      = "lookup_action"
	lookupReturnFormField      = "lookup_return"
	lookupTitleFormField       = "title"
	lookupFilesLabelAnalysis   = "Из имён основных видеофайлов"
	lookupFilesLabelPostAction = "Из исходных имён видеофайлов истории"
	lookupErrNotAttached       = "Внешний поиск не подключён."
)

type externalLookupBlockView struct {
	Show          bool
	Ready         bool
	Disabled      bool
	Misconfigured bool
	Reason        string
	ActionURL     string
	DefaultSource string
	FilesLabel    string
}

type preservedFormField struct {
	Name  string
	Value string
}

type externalLookupCandidateView struct {
	Title   string
	Context string
}

type externalLookupPageViewData struct {
	StylesheetURL          string
	ContentTypeLabel       string
	ReturnURL              string
	RetryURL               string
	IsPostAction           bool
	Source                 string
	SourceLabel            string
	FilesLabel             string
	Query                  string
	HasCandidates          bool
	Candidates             []externalLookupCandidateView
	PreservedFields        []preservedFormField
	PreservedFieldsNoTitle []preservedFormField
	HasError               bool
	IsDisabled             bool
	IsMisconfigured        bool
	CanRetry               bool
	ErrorBannerClass       string
	ErrorRole              string
	ErrorTitle             string
	ErrorMessage           string
}

func (h *appHandler) buildExternalLookupBlock(currentTitle, actionURL, filesLabel string) externalLookupBlockView {
	if h.externalLookup == nil {
		return externalLookupBlockView{}
	}

	state := h.externalLookup.ConfigState()
	block := externalLookupBlockView{
		Show:          true,
		ActionURL:     actionURL,
		DefaultSource: string(defaultLookupSource(currentTitle)),
		FilesLabel:    filesLabel,
	}

	switch state.Status {
	case domain.ExternalLookupReady:
		block.Ready = true
	case domain.ExternalLookupMisconfigured:
		block.Misconfigured = true
		block.Reason = externalLookupMisconfigText(state.MisconfigReason)
	default:
		block.Disabled = true
	}

	return block
}

func defaultLookupSource(currentTitle string) domain.ExternalLookupSource {
	if strings.TrimSpace(currentTitle) != "" {
		return domain.ExternalLookupSourceTitleField
	}
	return domain.ExternalLookupSourceFiles
}

func parseLookupSource(raw, currentTitle string) domain.ExternalLookupSource {
	candidate := domain.ExternalLookupSource(strings.TrimSpace(raw))
	if candidate.Valid() {
		return candidate
	}
	return defaultLookupSource(currentTitle)
}

func isLookupReturnPost(r *http.Request) bool {
	return strings.TrimSpace(r.PostForm.Get(lookupReturnFormField)) == "1"
}

func resolveAnalysisPostManualSubmitted(r *http.Request) bool {
	submittedPattern := strings.TrimSpace(r.PostForm.Get("pattern"))
	if isLookupReturnPost(r) {
		if submittedPattern == "" {
			return false
		}
		if strings.TrimSpace(r.PostForm.Get("manual")) == "0" &&
			strings.TrimSpace(r.PostForm.Get("matched_pattern")) == "" &&
			r.PostForm.Has("initial_pattern") &&
			submittedPattern == strings.TrimSpace(r.PostForm.Get("initial_pattern")) {
			return false
		}
	}
	if !r.PostForm.Has("manual") {
		return true
	}
	if strings.TrimSpace(r.PostForm.Get("manual")) == "1" {
		return true
	}
	matchedPattern := strings.TrimSpace(r.PostForm.Get("matched_pattern"))
	if matchedPattern == "" {
		return true
	}
	return submittedPattern != matchedPattern
}

func collectPreservedFormFields(form url.Values, exclude ...string) []preservedFormField {
	if len(form) == 0 {
		return nil
	}
	excluded := make(map[string]struct{}, len(exclude)+3)
	excluded[lookupSourceFormField] = struct{}{}
	excluded[lookupActionFormField] = struct{}{}
	excluded[lookupReturnFormField] = struct{}{}
	for _, key := range exclude {
		excluded[key] = struct{}{}
	}

	keys := make([]string, 0, len(form))
	for k := range form {
		if _, skip := excluded[k]; skip {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var fields []preservedFormField
	for _, k := range keys {
		for _, v := range form[k] {
			fields = append(fields, preservedFormField{Name: k, Value: v})
		}
	}
	return fields
}

func (h *appHandler) handleAnalysisLookupPost(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := parseAnalysisForm(w, r); err != nil {
		h.renderAnalysisFormError(w, r, err, "Некорректные данные формы анализа.")
		return
	}

	contentType, ctErr := parseContentType(r.PostFormValue("type"), false)
	hash := strings.TrimSpace(r.PostFormValue("hash"))
	if ctErr != nil || hash == "" {
		h.renderAnalysisErrorPage(w, r, detectAnalysisFormContentType(r), http.StatusBadRequest, "Не указаны корректные параметры загрузки.", "analysis_lookup_bad_request")
		return
	}
	if h.externalLookup == nil {
		h.renderAnalysisErrorPage(w, r, contentType, http.StatusServiceUnavailable, lookupErrNotAttached, "external_lookup_unavailable")
		return
	}

	title := r.PostFormValue(lookupTitleFormField)
	source := parseLookupSource(r.PostFormValue(lookupSourceFormField), title)

	res, err := h.externalLookup.LookupForAnalysis(r.Context(), &domain.ExternalLookupAnalysisRequest{
		TorrentHash: hash,
		ContentType: contentType,
		Source:      source,
		TitleField:  title,
	})
	if err != nil {
		h.renderAnalysisErrorByType(w, r, contentType, hash, err)
		return
	}
	if res == nil {
		res = &domain.ExternalLookupResult{
			Source: source,
			Err:    domain.ErrExternalLookupUnavailable,
		}
	}

	data := h.buildExternalLookupPageViewData(
		res,
		source,
		contentType,
		h.prefix+"/analysis",
		h.prefix+analysisLookupSuffix,
		lookupFilesLabelAnalysis,
		false,
		r.PostForm,
	)
	h.renderTemplate(w, r, http.StatusOK, h.pages.externalLookup, data, "external_lookup")
}

func (h *appHandler) renderAnalysisErrorByType(w http.ResponseWriter, r *http.Request, contentType domain.DownloadCategory, hash string, err error) {
	switch contentType {
	case domain.CategorySerial:
		h.renderSeriesAnalysisError(w, r, hash, err)
	case domain.CategoryAnime:
		h.renderAnimeAnalysisError(w, r, hash, err)
	default:
		h.renderMovieAnalysisError(w, r, hash, err)
	}
}

func (h *appHandler) handlePostActionLookupPost(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = postActionErrInvalidRequest
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionEdit, data, "post_action_edit")
		return
	}
	if h.postActions == nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = "Сервис пост-действий не подключён."
		h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.postActionEdit, data, "post_action_edit")
		return
	}
	if h.externalLookup == nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = lookupErrNotAttached
		h.renderTemplate(w, r, http.StatusServiceUnavailable, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if parseErr := r.ParseForm(); parseErr != nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = postActionErrInvalidForm
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	view, loadErr := h.postActions.LoadEditForm(r.Context(), key)
	if loadErr != nil {
		status, msg := postActionErrorResponse(loadErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to load post-action edit form before lookup", "content_type", key.ContentType, "id", key.ID, "err", loadErr)
		}
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = msg
		h.renderTemplate(w, r, status, h.pages.postActionEdit, data, "post_action_edit")
		return
	}
	if view == nil {
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = "Не удалось загрузить форму правки названия."
		h.renderTemplate(w, r, http.StatusInternalServerError, h.pages.postActionEdit, data, "post_action_edit")
		return
	}
	if !view.Available {
		data := h.buildPostActionEditViewData(view, false)
		h.renderTemplate(w, r, http.StatusOK, h.pages.postActionEdit, data, "post_action_edit")
		return
	}

	title := r.PostFormValue(lookupTitleFormField)
	source := parseLookupSource(r.PostFormValue(lookupSourceFormField), title)

	res, lookupErr := h.externalLookup.LookupForPostAction(r.Context(), &domain.ExternalLookupPostActionRequest{
		Key:        key,
		Source:     source,
		TitleField: title,
	})
	if lookupErr != nil {
		status, msg := postActionErrorResponse(lookupErr)
		if status == http.StatusInternalServerError {
			h.logger.Error("post-action external lookup failed", "content_type", key.ContentType, "id", key.ID, "err", lookupErr)
		}
		data := h.basePostActionEditViewData(key)
		data.ErrorMessage = msg
		h.renderTemplate(w, r, status, h.pages.postActionEdit, data, "post_action_edit")
		return
	}
	if res == nil {
		res = &domain.ExternalLookupResult{
			Source: source,
			Err:    domain.ErrExternalLookupUnavailable,
		}
	}

	data := h.buildExternalLookupPageViewData(
		res,
		source,
		key.ContentType,
		h.postActionEditURL(key),
		h.postActionEditLookupURL(key),
		lookupFilesLabelPostAction,
		true,
		r.PostForm,
	)
	h.renderTemplate(w, r, http.StatusOK, h.pages.externalLookup, data, "external_lookup")
}

func (h *appHandler) buildExternalLookupPageViewData(
	res *domain.ExternalLookupResult,
	fallbackSource domain.ExternalLookupSource,
	contentType domain.DownloadCategory,
	returnURL string,
	retryURL string,
	filesLabel string,
	isPostAction bool,
	form url.Values,
) externalLookupPageViewData {
	appliedSource := res.Source
	if !appliedSource.Valid() {
		appliedSource = fallbackSource
	}

	data := externalLookupPageViewData{
		StylesheetURL:          h.prefix + staticBulmaSuffix,
		ContentTypeLabel:       lookupContentTypeLabel(contentType),
		ReturnURL:              returnURL,
		RetryURL:               retryURL,
		IsPostAction:           isPostAction,
		Source:                 string(appliedSource),
		SourceLabel:            lookupSourceLabel(appliedSource, isPostAction),
		FilesLabel:             filesLabel,
		Query:                  strings.TrimSpace(res.Query),
		PreservedFields:        collectPreservedFormFields(form),
		PreservedFieldsNoTitle: collectPreservedFormFields(form, lookupTitleFormField),
	}

	if res.Err != nil {
		applyExternalLookupResultError(&data, res)
		return data
	}

	candidates := make([]externalLookupCandidateView, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		t := strings.TrimSpace(c.Title)
		if t == "" {
			continue
		}
		candidates = append(candidates, externalLookupCandidateView{
			Title:   t,
			Context: strings.TrimSpace(c.Context),
		})
	}
	data.Candidates = candidates
	data.HasCandidates = len(candidates) > 0
	return data
}

func applyExternalLookupResultError(data *externalLookupPageViewData, res *domain.ExternalLookupResult) {
	data.HasError = true
	switch {
	case errors.Is(res.Err, domain.ErrExternalLookupDisabled):
		data.IsDisabled = true
		data.ErrorBannerClass = warningTagClass
		data.ErrorRole = ariaRoleStatus
		data.ErrorTitle = "Внешний поиск отключён"
		data.ErrorMessage = "Внешний поиск отключён в конфигурации."
	case errors.Is(res.Err, domain.ErrExternalLookupMisconfigured):
		data.IsMisconfigured = true
		data.ErrorBannerClass = warningTagClass
		data.ErrorRole = ariaRoleStatus
		data.ErrorTitle = "Внешний поиск недонастроен"
		data.ErrorMessage = externalLookupMisconfigText(res.ConfigState.MisconfigReason)
	case errors.Is(res.Err, domain.ErrExternalLookupEmptyQuery):
		data.CanRetry = true
		data.ErrorBannerClass = infoTagClass
		data.ErrorRole = ariaRoleStatus
		data.ErrorTitle = "Пустой поисковый запрос"
		data.ErrorMessage = "Не удалось сформировать непустой поисковый запрос из выбранного источника."
	default:
		data.CanRetry = true
		data.ErrorBannerClass = dangerBannerClass
		data.ErrorRole = "alert"
		data.ErrorTitle = "Не удалось получить подсказку"
		data.ErrorMessage = externalLookupSearchErrorText(res.Err)
	}
}

func externalLookupSearchErrorText(err error) string {
	switch {
	case errors.Is(err, domain.ErrExternalLookupBotChallenge):
		return "Внешний сервис вернул проверку защиты от автоматических запросов (ограничение доступа). Попробуйте повторить позже или сменить движок в настройках."
	case errors.Is(err, domain.ErrExternalLookupTimeout):
		return "Превышено время ожидания ответа от внешнего сервиса."
	case errors.Is(err, domain.ErrExternalLookupBadResponse):
		return "Внешний сервис вернул некорректный ответ."
	case errors.Is(err, domain.ErrExternalLookupEmptyQuery):
		return "Не удалось сформировать непустой поисковый запрос из выбранного источника."
	default:
		return "Внешний сервис сейчас недоступен."
	}
}

func lookupSourceLabel(source domain.ExternalLookupSource, isPostAction bool) string {
	switch source {
	case domain.ExternalLookupSourceTitleField:
		return "из поля «Название»"
	case domain.ExternalLookupSourceFolder:
		return "из имени корневой папки"
	default:
		if isPostAction {
			return "из исходных имён видеофайлов истории"
		}
		return "из имён основных видеофайлов"
	}
}

func lookupContentTypeLabel(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategoryKino:
		return "фильм"
	case domain.CategorySerial:
		return "сериал"
	case domain.CategoryAnime:
		return "аниме"
	default:
		return ""
	}
}

func (h *appHandler) postActionEditLookupURL(key domain.HistoryKey) string {
	return h.postActionEditURL(key) + "/lookup"
}
