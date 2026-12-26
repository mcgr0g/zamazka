package web

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
)

//go:embed templates/history_list.html
var historyListTemplateSource string

//go:embed templates/history_detail.html
var historyDetailTemplateSource string

//go:embed templates/history_confirm.html
var historyConfirmTemplateSource string

const (
	maxHistoryFormBytes = 64 * 1024
	historyTimeLayout   = "02.01.2006 15:04"
	successBannerClass  = "is-success is-light"
	lightTagClass       = "is-light"
	labelFlatRename     = "flat-rename"
)

type historyListItemView struct {
	Key              domain.HistoryKey
	Title            string
	Subtitle         string
	Category         string
	RemuxTag         string
	CompletedAtLabel string
	EpisodeCount     int
	DetailURL        string
}

type historyListViewData struct {
	StylesheetURL    string
	OverviewURL      string
	DownloadsURL     string
	HistoryURL       string
	OrphansURL       string
	ShowDownloadsNav bool
	ShowOrphansNav   bool
	NavCols          int
	ContentTypeLabel string
	IsAnime          bool
	ErrorMessage     string
	Items            []historyListItemView
	FlatRenameItems  []historyListItemView
	RemuxItems       []historyListItemView
	Tabs             []contentTypeTab
}

type historyDetailViewData struct {
	StylesheetURL       string
	PageTitle           string
	BackURL             string
	ErrorMessage        string
	ContentTypeLabel    string
	Title               string
	Subtitle            string
	CompletedAtLabel    string
	StrategyLabel       string
	CategoryLabel       string
	Category            string
	RemuxTag            string
	TagAssigned         bool
	BasePath            string
	EpisodeCount        int
	FirstTargetName     string
	LastTargetName      string
	HasPoster           bool
	HasExtra            bool
	HasNFO              bool
	ReportURL           string
	DeleteURL           string
	DeleteRemuxURL      string
	ForgetURL           string
	CanDeleteRemuxOnly  bool
	PostActionsEnabled  bool
	PostAvailable       bool
	PostBlockedReason   string
	Revision            string
	EditURL             string
	PosterActionURL     string
	PosterURLValue      string
	PosterFileName      string
	PosterHint          string
	PosterStatusMessage string
	PosterStatusClass   string
	PosterStatusBadge   string
	PosterIsError       bool
	IsSingleFileTorrent bool
	IsRemux             bool
	NFOEligible         bool
	NFOIneligibleReason string
	NFOFileName         string
	NFOSaveURL          string
	NFODeleteURL        string
	NFOStatusMessage    string
	NFOStatusClass      string
	NFOStatusBadge      string
	NFOIsError          bool
}

type historyStepView struct {
	KindLabel    string
	Target       string
	OutcomeLabel string
	OutcomeClass string
}

type historyConfirmViewData struct {
	StylesheetURL      string
	PageTitle          string
	PageHeading        string
	BackURL            string
	CancelURL          string
	ListURL            string
	ActionURL          string
	RetryConfirmURL    string
	IsOutcome          bool
	HistoryRemoved     bool
	OutcomeBannerClass string
	OutcomeHeading     string
	OutcomeMessage     string
	Warnings           []string
	ProblemPaths       []string
	Steps              []historyStepView
	ErrorMessage       string
	ErrorBannerClass   string
	HasSummary         bool
	ContentTypeLabel   string
	Title              string
	Subtitle           string
	Revision           string
	ConsequenceText    string
	ConfirmButtonLabel string
	ConfirmButtonClass string
	CanConfirm         bool
}

func (h *appHandler) handleHistoryList(w http.ResponseWriter, r *http.Request) {
	rawType := r.URL.Query().Get("type")
	contentType, err := parseContentType(rawType, true)
	if err != nil {
		data := h.baseHistoryListViewData("")
		data.ContentTypeLabel = "История"
		data.ErrorMessage = "Неизвестный тип контента. Выберите один из разделов ниже."
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyList, data, "history_list")
		return
	}

	data := h.baseHistoryListViewData(contentType)
	items, err := h.history.List(r.Context(), contentType)
	if err != nil {
		h.logger.Error("failed to list history", "content_type", contentType, "err", err)
		data.ErrorMessage = "Не удалось загрузить историю обогащений. Подробности записаны в журнал."
		h.renderTemplate(w, r, http.StatusInternalServerError, h.pages.historyList, data, "history_list")
		return
	}

	if contentType == domain.CategoryAnime {
		data.IsAnime = true
		for i := range items {
			view := h.toHistoryListItemView(&items[i])
			if items[i].Strategy == domain.StrategyRemux {
				data.RemuxItems = append(data.RemuxItems, view)
			} else {
				data.FlatRenameItems = append(data.FlatRenameItems, view)
			}
		}
	} else {
		data.Items = make([]historyListItemView, 0, len(items))
		for i := range items {
			data.Items = append(data.Items, h.toHistoryListItemView(&items[i]))
		}
	}

	h.renderTemplate(w, r, http.StatusOK, h.pages.historyList, data, "history_list")
}

func (h *appHandler) handleHistoryDetail(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := historyDetailViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			PageTitle:     "Ошибка запроса",
			BackURL:       h.prefix + "/history",
			ErrorMessage:  "Некорректный идентификатор записи истории.",
		}
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyDetail, data, "history_detail")
		return
	}

	summary, err := h.history.Detail(r.Context(), key)
	if err != nil {
		status, msg := historyReadErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to load history detail", "content_type", key.ContentType, "id", key.ID, "err", err)
		}
		data := historyDetailViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			PageTitle:     "Сводка обогащения",
			BackURL:       h.historyListURL(key.ContentType),
			ErrorMessage:  msg,
		}
		h.renderTemplate(w, r, status, h.pages.historyDetail, data, "history_detail")
		return
	}

	data := h.buildHistoryDetailViewData(&summary)
	h.applyPostActionCardState(r, key, &summary, &data)
	h.renderTemplate(w, r, http.StatusOK, h.pages.historyDetail, data, "history_detail")
}

func (h *appHandler) handleHistoryReport(w http.ResponseWriter, r *http.Request) {
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid history key", http.StatusBadRequest)
		return
	}

	report, err := h.history.Report(r.Context(), key)
	if err != nil {
		status, _ := historyReadErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to build history report", "content_type", key.ContentType, "id", key.ID, "err", err)
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	if err = report.Validate(); err != nil {
		h.logger.Error("invalid history report", "content_type", key.ContentType, "id", key.ID, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	payload, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		h.logger.Error("failed to marshal history report", "content_type", key.ContentType, "id", key.ID, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	filename := "history-" + safeReportFilename(key.ID) + ".json"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func (h *appHandler) handleHistoryConfirmGet(w http.ResponseWriter, r *http.Request) {
	key, action, err := parseHistoryKeyAndAction(r.PathValue("type"), r.PathValue("id"), r.PathValue("action"))
	if err != nil {
		data := h.baseHistoryConfirmViewData(key, action)
		data.ErrorMessage = "Некорректный запрос подтверждения действия."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyConfirm, data, "history_confirm")
		return
	}

	conf, err := h.history.Confirmation(r.Context(), key, action)
	if err != nil {
		status, msg := historyActionErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to prepare history confirmation", "content_type", key.ContentType, "id", key.ID, "action", action, "err", err)
		}
		data := h.baseHistoryConfirmViewData(key, action)
		data.ErrorMessage = msg
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, status, h.pages.historyConfirm, data, "history_confirm")
		return
	}

	data := h.baseHistoryConfirmViewData(key, action)
	data.HasSummary = true
	data.ContentTypeLabel = historyContentTypeLabel(conf.Summary.Key.ContentType)
	data.Title = conf.Summary.Title
	data.Subtitle = conf.Summary.Subtitle
	data.Revision = string(conf.Revision)
	data.CanConfirm = true
	h.renderTemplate(w, r, http.StatusOK, h.pages.historyConfirm, data, "history_confirm")
}

func (h *appHandler) handleHistoryConfirmPost(w http.ResponseWriter, r *http.Request) {
	key, action, err := parseHistoryKeyAndAction(r.PathValue("type"), r.PathValue("id"), r.PathValue("action"))
	if err != nil {
		data := h.baseHistoryConfirmViewData(key, action)
		data.ErrorMessage = "Некорректный запрос подтверждения действия."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyConfirm, data, "history_confirm")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err = r.ParseForm(); err != nil {
		data := h.baseHistoryConfirmViewData(key, action)
		data.ErrorMessage = "Некорректные данные формы подтверждения."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyConfirm, data, "history_confirm")
		return
	}

	confirmed := strings.TrimSpace(r.PostFormValue("confirm"))
	revision := strings.TrimSpace(r.PostFormValue("revision"))
	if confirmed != "1" || revision == "" {
		data := h.baseHistoryConfirmViewData(key, action)
		data.ErrorMessage = "Необходимо явно подтвердить действие."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.historyConfirm, data, "history_confirm")
		return
	}

	outcome, err := h.history.Execute(r.Context(), domain.HistoryCommand{
		Key:      key,
		Revision: domain.HistoryRevision(revision),
		Action:   action,
	})
	data := h.buildHistoryOutcomeViewData(key, action, &outcome, err)
	status := http.StatusOK
	if err != nil {
		status, _ = historyActionErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("history action failed", "content_type", key.ContentType, "id", key.ID, "action", action, "err", err)
		}
	}
	h.renderTemplate(w, r, status, h.pages.historyConfirm, data, "history_confirm")
}

func (h *appHandler) baseHistoryListViewData(active domain.DownloadCategory) historyListViewData {
	navCols := 2
	if h.downloads != nil {
		navCols++
	}
	if h.orphansService != nil {
		navCols++
	}
	return historyListViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		OverviewURL:      h.prefix + "/",
		DownloadsURL:     h.prefix + "/downloads",
		HistoryURL:       h.prefix + "/history",
		OrphansURL:       h.prefix + "/orphans",
		ShowDownloadsNav: h.downloads != nil,
		ShowOrphansNav:   h.orphansService != nil,
		NavCols:          navCols,
		ContentTypeLabel: historyContentTypeLabel(active),
		Tabs: []contentTypeTab{
			{Label: "Сериалы", URL: h.historyListURL(domain.CategorySerial), Active: active == domain.CategorySerial},
			{Label: "Фильмы", URL: h.historyListURL(domain.CategoryKino), Active: active == domain.CategoryKino},
			{Label: "Аниме", URL: h.historyListURL(domain.CategoryAnime), Active: active == domain.CategoryAnime},
		},
	}
}

func (h *appHandler) toHistoryListItemView(s *domain.HistorySummary) historyListItemView {
	return historyListItemView{
		Key:              s.Key,
		Title:            nonEmptyOr(s.Title, s.Key.ID),
		Subtitle:         s.Subtitle,
		Category:         s.Category,
		RemuxTag:         s.RemuxTag,
		CompletedAtLabel: formatHistoryTime(s.CompletedAt),
		EpisodeCount:     s.EpisodeCount,
		DetailURL:        h.historyDetailURL(s.Key),
	}
}

func (h *appHandler) buildHistoryDetailViewData(s *domain.HistorySummary) historyDetailViewData {
	isRemux := s.Key.ContentType == domain.CategoryAnime && s.Strategy == domain.StrategyRemux
	catLabel := "Применённая категория"
	if isRemux {
		catLabel = "Исходная категория"
	}
	return historyDetailViewData{
		StylesheetURL:      h.prefix + staticBulmaSuffix,
		PageTitle:          nonEmptyOr(s.Title, "Сводка обогащения"),
		BackURL:            h.historyListURL(s.Key.ContentType),
		ContentTypeLabel:   historyContentTypeLabel(s.Key.ContentType),
		Title:              nonEmptyOr(s.Title, s.Key.ID),
		Subtitle:           s.Subtitle,
		CompletedAtLabel:   formatHistoryTime(s.CompletedAt),
		StrategyLabel:      historyStrategyLabel(s.Key.ContentType, s.Strategy),
		CategoryLabel:      catLabel,
		Category:           s.Category,
		RemuxTag:           s.RemuxTag,
		TagAssigned:        s.TagAssigned,
		BasePath:           s.BasePath,
		EpisodeCount:       s.EpisodeCount,
		FirstTargetName:    s.FirstTargetName,
		LastTargetName:     s.LastTargetName,
		HasPoster:          s.HasPoster,
		HasExtra:           s.HasExtra,
		HasNFO:             s.HasNFO,
		ReportURL:          h.historyDetailURL(s.Key) + "/report",
		DeleteURL:          h.historyConfirmURL(s.Key, domain.HistoryActionDelete),
		DeleteRemuxURL:     h.historyConfirmURL(s.Key, domain.HistoryActionDeleteRemuxFiles),
		ForgetURL:          h.historyConfirmURL(s.Key, domain.HistoryActionForget),
		CanDeleteRemuxOnly: isRemux,
	}
}

func (h *appHandler) baseHistoryConfirmViewData(key domain.HistoryKey, action domain.HistoryAction) historyConfirmViewData {
	backURL := h.prefix + "/history"
	listURL := h.prefix + "/history"
	if key.ContentType != "" {
		listURL = h.historyListURL(key.ContentType)
		backURL = listURL
	}
	if key.Valid() {
		backURL = h.historyDetailURL(key)
	}
	heading, consequence, btnLabel, btnClass := historyActionCopy(action)
	actionURL := ""
	if key.Valid() && action.Valid() {
		actionURL = h.historyConfirmURL(key, action)
	}
	return historyConfirmViewData{
		StylesheetURL:      h.prefix + staticBulmaSuffix,
		PageTitle:          heading,
		PageHeading:        heading,
		BackURL:            backURL,
		CancelURL:          backURL,
		ListURL:            listURL,
		ActionURL:          actionURL,
		RetryConfirmURL:    actionURL,
		ConsequenceText:    consequence,
		ConfirmButtonLabel: btnLabel,
		ConfirmButtonClass: btnClass,
	}
}

func (h *appHandler) buildHistoryOutcomeViewData(
	key domain.HistoryKey,
	action domain.HistoryAction,
	outcome *domain.HistoryOutcome,
	err error,
) historyConfirmViewData {
	data := h.baseHistoryConfirmViewData(key, action)
	data.IsOutcome = true
	data.HistoryRemoved = outcome.HistoryRemoved
	data.ProblemPaths = outcome.ProblemPaths
	data.Warnings = translateHistoryWarnings(outcome.Warnings)
	data.Steps = make([]historyStepView, 0, len(outcome.Steps))
	for i := range outcome.Steps {
		s := &outcome.Steps[i]
		label, class := historyStepOutcomeLabel(s.Outcome)
		data.Steps = append(data.Steps, historyStepView{
			KindLabel:    historyStepKindLabel(s.Kind),
			Target:       s.Target,
			OutcomeLabel: label,
			OutcomeClass: class,
		})
	}

	if err != nil {
		_, msg := historyActionErrorResponse(err)
		data.OutcomeBannerClass = dangerBannerClass
		data.OutcomeHeading = "Операция не завершена"
		data.OutcomeMessage = msg
		return data
	}

	if len(data.Warnings) > 0 {
		data.OutcomeBannerClass = warningTagClass
		data.OutcomeHeading = "Операция выполнена с предупреждениями"
	} else {
		data.OutcomeBannerClass = successBannerClass
		data.OutcomeHeading = "Операция выполнена"
	}
	return data
}

func (h *appHandler) historyListURL(contentType domain.DownloadCategory) string {
	if contentType == "" {
		return h.prefix + "/history"
	}
	return h.prefix + "/history?" + url.Values{"type": {string(contentType)}}.Encode()
}

func (h *appHandler) historyDetailURL(key domain.HistoryKey) string {
	return h.prefix + "/history/" + url.PathEscape(string(key.ContentType)) + "/" + url.PathEscape(key.ID)
}

func (h *appHandler) historyConfirmURL(key domain.HistoryKey, action domain.HistoryAction) string {
	return h.historyDetailURL(key) + "/confirm/" + url.PathEscape(string(action))
}

func parseHistoryKey(rawType, rawID string) (domain.HistoryKey, error) {
	contentType, err := parseContentType(rawType, false)
	if err != nil {
		return domain.HistoryKey{}, domain.ErrHistoryInvalidRequest
	}
	id := strings.TrimSpace(rawID)
	if id == "" || strings.ContainsAny(id, "/\\") {
		return domain.HistoryKey{}, domain.ErrHistoryInvalidRequest
	}
	key := domain.HistoryKey{ContentType: contentType, ID: id}
	if !key.Valid() {
		return domain.HistoryKey{}, domain.ErrHistoryInvalidRequest
	}
	return key, nil
}

func parseHistoryKeyAndAction(rawType, rawID, rawAction string) (domain.HistoryKey, domain.HistoryAction, error) {
	key, err := parseHistoryKey(rawType, rawID)
	if err != nil {
		return domain.HistoryKey{}, "", err
	}
	action, err := domain.ParseHistoryAction(strings.TrimSpace(rawAction))
	if err != nil {
		return key, "", err
	}
	return key, action, nil
}

func historyReadErrorResponse(err error) (status int, message string) {
	switch {
	case errors.Is(err, domain.ErrHistoryInvalidRequest):
		return http.StatusBadRequest, "Некорректный запрос к истории обогащений."
	case errors.Is(err, domain.ErrHistoryNotFound):
		return http.StatusNotFound, "Завершённая запись истории не найдена."
	case errors.Is(err, domain.ErrHistoryReportCorrupted), errors.Is(err, domain.ErrHistoryReportVersionUnsupported):
		return http.StatusInternalServerError, "Отчёт записи повреждён или имеет неподдерживаемую версию."
	default:
		return http.StatusInternalServerError, "Не удалось прочитать запись истории. Подробности записаны в журнал."
	}
}

func historyActionErrorResponse(err error) (status int, message string) {
	switch {
	case errors.Is(err, domain.ErrHistoryInvalidRequest), errors.Is(err, domain.ErrHistoryActionNotAllowed):
		return http.StatusBadRequest, "Выбранное действие недоступно для этой записи истории."
	case errors.Is(err, domain.ErrHistoryNotFound):
		return http.StatusNotFound, "Завершённая запись истории не найдена."
	case errors.Is(err, domain.ErrHistoryRevisionConflict):
		return http.StatusConflict, "Запись истории изменилась после открытия подтверждения. Откройте подтверждение заново."
	case errors.Is(err, domain.ErrHistoryScopeConflict), errors.Is(err, domain.ErrHistoryScopeOutsideRoot):
		return http.StatusConflict, "Область очистки конфликтует с другими файлами или выходит за разрешённый каталог. Удаление остановлено."
	case errors.Is(err, domain.ErrHistoryTagRemoveFailed):
		switch {
		case errors.Is(err, domain.ErrHistoryTorrentUnavailable):
			return http.StatusServiceUnavailable, "Не удалось снять служебный тег: qBittorrent недоступен. Выполненные шаги показаны ниже, запись сохранена для ручного повтора."
		case errors.Is(err, domain.ErrHistoryTorrentOutcomeUnknown):
			return http.StatusBadGateway, "Исход снятия служебного тега в qBittorrent неизвестен. Выполненные шаги показаны ниже, запись сохранена для ручного повтора."
		default:
			return http.StatusBadGateway, "qBittorrent отклонил снятие служебного тега. Выполненные шаги показаны ниже, запись сохранена для ручного повтора."
		}
	case errors.Is(err, domain.ErrHistoryTorrentUnavailable):
		return http.StatusServiceUnavailable, "qBittorrent недоступен. Локальная зачистка не выполнялась, запись сохранена."
	case errors.Is(err, domain.ErrHistoryTorrentOutcomeUnknown):
		return http.StatusBadGateway, "Исход операции в qBittorrent неизвестен. Проверьте состояние загрузки в клиенте перед повтором."
	case errors.Is(err, domain.ErrHistoryTorrentRejected):
		return http.StatusBadGateway, "qBittorrent отклонил удаление загрузки. Локальная зачистка не выполнялась, запись сохранена."
	case errors.Is(err, domain.ErrHistoryCleanupFailed):
		return http.StatusInternalServerError, "Не удалось удалить часть файлов или каталогов. Запись сохранена для ручного повтора."
	case errors.Is(err, domain.ErrHistoryPublishFailed):
		return http.StatusInternalServerError, "Не удалось обновить базу данных истории. Проверьте состояние записи."
	default:
		return http.StatusInternalServerError, "Не удалось выполнить действие над записью истории. Подробности записаны в журнал."
	}
}

func historyContentTypeLabel(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategorySerial:
		return "Сериалы"
	case domain.CategoryKino:
		return "Фильмы"
	case domain.CategoryAnime:
		return "Аниме"
	default:
		return "История"
	}
}

func historyStrategyLabel(contentType domain.DownloadCategory, strategy domain.AnimeStrategy) string {
	if contentType != domain.CategoryAnime {
		return ""
	}
	switch strategy {
	case domain.StrategyFlatRename:
		return labelFlatRename
	case domain.StrategyRemux:
		return "переупаковка (remux)"
	default:
		return string(strategy)
	}
}

func historyActionCopy(action domain.HistoryAction) (heading, consequence, buttonLabel, buttonClass string) {
	switch action {
	case domain.HistoryActionDelete:
		return "Удаление записи и загрузки",
			"Загрузка будет удалена из qBittorrent вместе с файлами, затем приложение очистит созданные внешние файлы и пустые частные каталоги и удалит запись из истории. Действие необратимо.",
			"Удалить всё",
			"is-danger"
	case domain.HistoryActionDeleteRemuxFiles:
		return "Удаление только файлов переупаковки",
			"Будут удалены только собранные файлы переупаковки в медиатеке, с исходной загрузки в qBittorrent снимется служебный тег, а сама исходная загрузка сохранится. После успешной очистки запись удалится из истории.",
			"Удалить только файлы переупаковки",
			"is-warning"
	case domain.HistoryActionForget:
		return "Забыть запись истории",
			"Будет удалена только эта строка из локальной истории. Сама загрузка в qBittorrent и файлы на диске не будут удалены.",
			"Забыть запись",
			"is-dark"
	default:
		return "Подтверждение действия",
			"Проверьте параметры действия перед подтверждением.",
			"Подтвердить",
			"is-primary"
	}
}

func translateHistoryWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		switch w {
		case "torrent_absent":
			out = append(out, "Загрузка уже отсутствовала в qBittorrent.")
		case "source_torrent_absent":
			out = append(out, "Исходная загрузка уже отсутствовала в qBittorrent — тег не снимался.")
		case "cleanup_path_absent":
			out = append(out, "Часть внешних файлов или каталогов уже отсутствовала на диске.")
		default:
			out = append(out, w)
		}
	}
	return out
}

func historyStepKindLabel(kind domain.HistoryStepKind) string {
	switch kind {
	case domain.HistoryStepTorrentInspect:
		return "Проверка загрузки в qBittorrent"
	case domain.HistoryStepTorrentDelete:
		return "Удаление загрузки в qBittorrent"
	case domain.HistoryStepTagRemove:
		return "Снятие служебного тега"
	case domain.HistoryStepFileCleanup:
		return "Очистка файла приложения"
	case domain.HistoryStepDirCleanup:
		return "Очистка пустого каталога"
	case domain.HistoryStepHistoryDelete:
		return "Удаление записи истории"
	default:
		return string(kind)
	}
}

func historyStepOutcomeLabel(outcome domain.HistoryStepOutcome) (label, class string) {
	switch outcome {
	case domain.HistoryStepDone:
		return "выполнено", "is-success"
	case domain.HistoryStepAlreadyAbsent:
		return "уже отсутствовало", "is-info"
	case domain.HistoryStepNotPerformed:
		return "не выполнено", lightTagClass
	case domain.HistoryStepError:
		return "ошибка", "is-danger"
	case domain.HistoryStepUnknown:
		return "исход неизвестен", "is-warning"
	default:
		return string(outcome), lightTagClass
	}
}

func formatHistoryTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(historyTimeLayout)
}

func safeReportFilename(raw string) string {
	base := path.Base(strings.TrimSpace(raw))
	var b strings.Builder
	for i := range len(base) {
		ch := base[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		}
	}
	if b.Len() == 0 {
		return "report"
	}
	return b.String()
}
