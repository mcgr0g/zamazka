package web

import (
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
)

//go:embed templates/downloads.html
var downloadsTemplateSource string

//go:embed templates/download_delete.html
var downloadDeleteTemplateSource string

//go:embed templates/handoff_unavailable.html
var handoffUnavailableTemplateSource string

type contentTypeTab struct {
	Label  string
	URL    string
	Active bool
}

type downloadItemView struct {
	Hash            string
	Name            string
	SizeLabel       string
	NumFiles        int
	ProgressLabel   string
	State           string
	IsProcessing    bool
	IsFailed        bool
	ProcessingError string
	CanAnalyze      bool
	CanRetry        bool
	CanDelete       bool
	AnalyzeURL      string
	DeleteURL       string
	RetryActionURL  string
}

type downloadsViewData struct {
	StylesheetURL    string
	OverviewURL      string
	DownloadsURL     string
	HistoryURL       string
	OrphansURL       string
	ShowHistoryNav   bool
	ShowOrphansNav   bool
	NavCols          int
	ContentTypeLabel string
	RetryURL         string
	ErrorMessage     string
	Items            []downloadItemView
	Tabs             []contentTypeTab
}

type downloadDeleteViewData struct {
	StylesheetURL               string
	BackURL                     string
	ActionURL                   string
	ContentType                 string
	ContentTypeLabel            string
	Hash                        string
	HasItem                     bool
	ItemName                    string
	SizeLabel                   string
	NumFiles                    int
	ExternalArtifactNames       []string
	ExternalArtifactsCount      int
	SkippedSharedArtifactsCount int
	ErrorMessage                string
	ErrorBannerClass            string
	CanConfirm                  bool
}

type handoffUnavailableViewData struct {
	StylesheetURL string
	BackURL       string
	BackLabel     string
	HeaderTitle   string
	Heading       string
	Message       string
	DetailLabel   string
	DetailValue   string
}

func (h *appHandler) handleDownloadsList(w http.ResponseWriter, r *http.Request) {
	rawType := r.URL.Query().Get("type")
	contentType, err := parseContentType(rawType, true)
	if err != nil {
		data := h.baseDownloadsViewData("")
		data.ContentTypeLabel = "Загрузки"
		data.RetryURL = h.prefix + "/downloads"
		data.ErrorMessage = "Неизвестный тип контента. Выберите один из разделов ниже."
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.downloads, data, "downloads")
		return
	}

	data := h.baseDownloadsViewData(contentType)
	items, err := h.downloads.List(r.Context(), contentType)
	if err != nil {
		h.logger.Error("failed to list downloads", "content_type", contentType, "err", err)
		data.ErrorMessage = listErrorMessage(err)
		status := http.StatusInternalServerError
		if isDownloadsListRecoverableError(err) {
			status = http.StatusOK
		}
		h.renderTemplate(w, r, status, h.pages.downloads, data, "downloads")
		return
	}

	data.Items = make([]downloadItemView, 0, len(items))
	for i := range items {
		data.Items = append(data.Items, h.toDownloadItemView(&items[i]))
	}

	h.renderTemplate(w, r, http.StatusOK, h.pages.downloads, data, "downloads")
}

const dangerBannerClass = "is-danger is-light"

func (h *appHandler) handleDownloadDeleteForm(w http.ResponseWriter, r *http.Request) {
	contentType, err := parseContentType(r.URL.Query().Get("type"), false)
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if err != nil || hash == "" {
		data := h.baseDeleteViewData(contentType, hash)
		data.ErrorMessage = "Не указана загрузка для удаления."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.downloadDelete, data, "download_delete")
		return
	}

	data := h.baseDeleteViewData(contentType, hash)
	item, err := h.downloads.GetDeleteCandidate(r.Context(), contentType, hash)
	if err != nil {
		h.logger.Error("failed to load delete candidate", "content_type", contentType, "hash", hash, "err", err)
		if item.Name != "" {
			data.HasItem = true
			data.ItemName = item.Name
			data.SizeLabel = formatSize(item.Size)
			data.NumFiles = item.NumFiles
		}
		status, msg, bannerClass := deleteErrorResponse(err)
		data.ErrorMessage = msg
		data.ErrorBannerClass = bannerClass
		h.renderTemplate(w, r, status, h.pages.downloadDelete, data, "download_delete")
		return
	}

	data.HasItem = true
	data.ItemName = item.Name
	data.SizeLabel = formatSize(item.Size)
	data.NumFiles = item.NumFiles
	data.ExternalArtifactNames = item.ExternalArtifactNames
	data.ExternalArtifactsCount = len(item.ExternalArtifactNames)
	data.SkippedSharedArtifactsCount = item.SkippedSharedArtifactsCount
	data.CanConfirm = true
	h.renderTemplate(w, r, http.StatusOK, h.pages.downloadDelete, data, "download_delete")
}

func (h *appHandler) handleDownloadDeleteSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		data := h.baseDeleteViewData("", "")
		data.ErrorMessage = "Некорректные данные формы удаления."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.downloadDelete, data, "download_delete")
		return
	}

	contentType, err := parseContentType(r.PostFormValue("type"), false)
	hash := strings.TrimSpace(r.PostFormValue("hash"))
	if err != nil || hash == "" {
		data := h.baseDeleteViewData(contentType, hash)
		data.ErrorMessage = "Не указана загрузка для удаления."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.downloadDelete, data, "download_delete")
		return
	}

	if err := h.downloads.Delete(r.Context(), contentType, hash); err != nil {
		h.logger.Error("failed to delete download", "content_type", contentType, "hash", hash, "err", err)
		data := h.baseDeleteViewData(contentType, hash)
		status, msg, bannerClass := deleteErrorResponse(err)
		data.ErrorMessage = msg
		data.ErrorBannerClass = bannerClass
		h.renderTemplate(w, r, status, h.pages.downloadDelete, data, "download_delete")
		return
	}

	http.Redirect(w, r, h.downloadsListURL(contentType), http.StatusSeeOther)
}

func (h *appHandler) handleAnalysisHandoff(w http.ResponseWriter, r *http.Request) {
	contentType, err := parseContentType(r.URL.Query().Get("type"), false)
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if err != nil || hash == "" {
		data := handoffUnavailableViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			BackURL:       h.prefix + "/downloads",
			HeaderTitle:   "Анализ загрузки",
			Heading:       "Некорректный запрос анализа",
			Message:       "Не удалось определить тип контента или идентификатор загрузки.",
		}
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.handoffUnavailable, data, "handoff_unavailable")
		return
	}

	if contentType == domain.CategoryKino && h.movieAnalysis != nil {
		h.handleMovieAnalysisGet(w, r, hash)
		return
	}
	if contentType == domain.CategorySerial && h.seriesAnalysis != nil {
		h.handleSeriesAnalysisGet(w, r, hash)
		return
	}
	if contentType == domain.CategoryAnime && h.animeAnalysis != nil {
		h.handleAnimeAnalysisGet(w, r, hash)
		return
	}
	h.dispatchNonMovieAnalysisHandoff(w, r, contentType, hash)
}

func (h *appHandler) dispatchNonMovieAnalysisHandoff(w http.ResponseWriter, r *http.Request, contentType domain.DownloadCategory, hash string) {
	selection := domain.DownloadSelection{
		ContentType: contentType,
		Hash:        hash,
	}
	if h.analysisHandler != nil {
		h.analysisHandler(w, r, selection)
		return
	}

	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(contentType),
		HeaderTitle:   "Анализ загрузки",
		Heading:       "Экран анализа ещё не подключён",
		Message:       "Выбор загрузки передан корректно, но обработка анализа для этого типа контента будет подключена на следующем этапе.",
		DetailLabel:   "Тип контента",
		DetailValue:   contentTypeLabel(contentType),
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) hasAnimeRetryService() bool {
	return h.applyProcessing != nil || h.animeProcessing != nil
}

func (h *appHandler) handleAnimeRetryHandoff(w http.ResponseWriter, r *http.Request) {
	hash, ok := h.extractAnimeRetryHash(w, r)
	if !ok {
		return
	}

	backURL := h.downloadsListURL(domain.CategoryAnime)
	if hash == "" {
		if r.Method == http.MethodPost && h.animeRetryHandler == nil && h.hasAnimeRetryService() {
			h.renderAnimeRetryBadRequest(w, r, "Не указан идентификатор аниме-загрузки для повторного запуска.")
			return
		}
		h.renderAnimeRetryUnavailable(w, r, backURL, http.StatusBadRequest, "Некорректный запрос повтора", "Не указан идентификатор аниме-загрузки для повторного запуска.")
		return
	}

	if r.Method != http.MethodPost {
		if h.animeRetryHandler != nil || h.hasAnimeRetryService() {
			http.Redirect(w, r, backURL, http.StatusSeeOther)
			return
		}
		h.renderAnimeRetryUnavailable(w, r, backURL, http.StatusNotImplemented, "Прямой повтор ещё не подключён", "Запрос на повторный запуск сбойной переупаковки принят, но сам исполнитель переупаковки будет подключён на следующем этапе.")
		return
	}

	if h.animeRetryHandler != nil {
		h.animeRetryHandler(w, r, hash)
		return
	}
	if h.hasAnimeRetryService() {
		h.executeAnimeRetry(w, r, hash)
		return
	}
	h.renderAnimeRetryUnavailable(w, r, backURL, http.StatusNotImplemented, "Прямой повтор ещё не подключён", "Запрос на повторный запуск сбойной переупаковки принят, но сам исполнитель переупаковки будет подключён на следующем этапе.")
}

func (h *appHandler) extractAnimeRetryHash(w http.ResponseWriter, r *http.Request) (string, bool) {
	var hash string
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil {
			h.renderAnimeRetryBadRequest(w, r, "Некорректные данные запроса повтора переупаковки.")
			return "", false
		}
		hash = strings.TrimSpace(r.PostFormValue("hash"))
	}
	if hash == "" {
		hash = strings.TrimSpace(r.URL.Query().Get("hash"))
	}
	return hash, true
}

func (h *appHandler) renderAnimeRetryUnavailable(w http.ResponseWriter, r *http.Request, backURL string, status int, heading, message string) {
	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       backURL,
		HeaderTitle:   "Повтор переупаковки",
		Heading:       heading,
		Message:       message,
	}
	h.renderTemplate(w, r, status, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) baseDownloadsViewData(active domain.DownloadCategory) downloadsViewData {
	navCols := 2
	if h.history != nil {
		navCols++
	}
	if h.orphansService != nil {
		navCols++
	}
	return downloadsViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		OverviewURL:      h.prefix + "/",
		DownloadsURL:     h.prefix + "/downloads",
		HistoryURL:       h.prefix + "/history",
		OrphansURL:       h.prefix + "/orphans",
		ShowHistoryNav:   h.history != nil,
		ShowOrphansNav:   h.orphansService != nil,
		NavCols:          navCols,
		ContentTypeLabel: contentTypeLabel(active),
		RetryURL:         h.downloadsListURL(active),
		Tabs: []contentTypeTab{
			{Label: "Сериалы", URL: h.downloadsListURL(domain.CategorySerial), Active: active == domain.CategorySerial},
			{Label: "Фильмы", URL: h.downloadsListURL(domain.CategoryKino), Active: active == domain.CategoryKino},
			{Label: "Аниме", URL: h.downloadsListURL(domain.CategoryAnime), Active: active == domain.CategoryAnime},
		},
	}
}

func (h *appHandler) baseDeleteViewData(contentType domain.DownloadCategory, hash string) downloadDeleteViewData {
	backURL := h.prefix + "/downloads"
	if contentType != "" {
		backURL = h.downloadsListURL(contentType)
	}
	return downloadDeleteViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		BackURL:          backURL,
		ActionURL:        h.prefix + "/downloads/delete",
		ContentType:      string(contentType),
		ContentTypeLabel: contentTypeLabel(contentType),
		Hash:             hash,
		ErrorBannerClass: "is-danger is-light",
	}
}

func (h *appHandler) toDownloadItemView(item *downloads.Item) downloadItemView {
	q := url.Values{
		"type": {string(item.ContentType)},
		"hash": {item.Hash},
	}.Encode()

	v := downloadItemView{
		Hash:            item.Hash,
		Name:            item.Name,
		SizeLabel:       formatSize(item.Size),
		NumFiles:        item.NumFiles,
		ProgressLabel:   formatProgress(item.Progress),
		State:           item.State,
		IsProcessing:    item.AnimeStatus == domain.StatusProcessing,
		IsFailed:        item.AnimeStatus == domain.StatusFailed,
		ProcessingError: nonEmptyOr(item.ProcessingError, "Причина сбоя не указана"),
		CanAnalyze:      item.CanAnalyze,
		CanRetry:        item.CanRetry,
		CanDelete:       item.CanDelete,
		AnalyzeURL:      h.prefix + "/analysis?" + q,
		DeleteURL:       h.prefix + "/downloads/delete?" + q,
		RetryActionURL:  h.prefix + "/anime/retry",
	}
	if !v.IsFailed {
		v.ProcessingError = ""
	}
	return v
}

func (h *appHandler) downloadsListURL(contentType domain.DownloadCategory) string {
	if contentType == "" {
		return h.prefix + "/downloads"
	}
	return h.prefix + "/downloads?" + url.Values{"type": {string(contentType)}}.Encode()
}

func parseContentType(raw string, defaultSerial bool) (domain.DownloadCategory, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" && defaultSerial {
		return domain.CategorySerial, nil
	}
	switch domain.DownloadCategory(trimmed) {
	case domain.CategorySerial:
		return domain.CategorySerial, nil
	case domain.CategoryKino:
		return domain.CategoryKino, nil
	case domain.CategoryAnime:
		return domain.CategoryAnime, nil
	default:
		return "", downloads.ErrInvalidContentType
	}
}

func contentTypeLabel(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategorySerial:
		return "Сериалы"
	case domain.CategoryKino:
		return "Фильмы"
	case domain.CategoryAnime:
		return "Аниме"
	default:
		return "Загрузки"
	}
}

func isDownloadsListRecoverableError(err error) bool {
	return errors.Is(err, downloads.ErrQBittorrentAuth) ||
		errors.Is(err, downloads.ErrQBittorrentUnavailable) ||
		errors.Is(err, downloads.ErrQBittorrentRejected) ||
		errors.Is(err, downloads.ErrCategoryNotConfigured)
}

func listErrorMessage(err error) string {
	switch {
	case errors.Is(err, downloads.ErrQBittorrentAuth):
		return "Не удалось подключиться к qBittorrent: требуется повторная авторизация. Проверьте учётные данные и перезапустите приложение."
	case errors.Is(err, downloads.ErrQBittorrentUnavailable):
		return "Не удалось подключиться к qBittorrent. Проверьте, что клиент запущен и доступен."
	case errors.Is(err, downloads.ErrQBittorrentRejected):
		return "qBittorrent отклонил запрос списка загрузок. Проверьте настройки клиента и журнал приложения."
	case errors.Is(err, downloads.ErrCategoryNotConfigured):
		return "Категория qBittorrent для выбранного типа контента не настроена."
	default:
		return "Не удалось получить список загрузок. Подробности записаны в журнал."
	}
}

func deleteErrorResponse(err error) (status int, message, bannerClass string) {
	switch {
	case errors.Is(err, downloads.ErrAnimeProcessingActive):
		return http.StatusConflict,
			"Загрузка сейчас переупаковывается в фоне. Удаление запрещено до завершения или остановки переупаковки.",
			warningTagClass
	case errors.Is(err, downloads.ErrDownloadNotFound):
		return http.StatusNotFound,
			"Загрузка не найдена в списке необработанных.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrQBittorrentAuth):
		return http.StatusServiceUnavailable,
			"Не удалось подключиться к qBittorrent: требуется повторная авторизация. Загрузка не удалена, история не изменялась.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrQBittorrentUnavailable):
		return http.StatusServiceUnavailable,
			"Не удалось подключиться к qBittorrent. Загрузка не удалена, история не изменялась.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrDeleteOutcomeUnknown):
		return http.StatusGatewayTimeout,
			"Превышено время ожидания ответа qBittorrent при удалении загрузки. Загрузка могла быть уже удалена — обновите список загрузок перед повторной попыткой.",
			warningTagClass
	case errors.Is(err, downloads.ErrDeleteFailed):
		return http.StatusBadGateway,
			"qBittorrent отклонил удаление загрузки. История не изменялась.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrHistoryCleanupFailed):
		return http.StatusInternalServerError,
			"Загрузка удалена из qBittorrent, но не удалось очистить локальную запись попытки в базе данных.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrExternalCleanupBlocked):
		return http.StatusConflict,
			"Удаление остановлено: нет прав доступа к внешним файлам переупаковки или путь небезопасен (ссылка / вне корня). Загрузка, файлы и история не изменялись. Проверьте права на каталог и повторите.",
			warningTagClass
	case errors.Is(err, downloads.ErrExternalCleanupFailed):
		return http.StatusInternalServerError,
			"Не удалось удалить часть внешних файлов переупаковки на диске. Торрент в qBittorrent и записи учёта сохранены — проверьте права и повторите удаление.",
			dangerBannerClass
	case errors.Is(err, downloads.ErrCategoryNotConfigured):
		return http.StatusServiceUnavailable,
			"Категория qBittorrent для выбранного типа контента не настроена.",
			dangerBannerClass
	default:
		return http.StatusInternalServerError,
			"Не удалось выполнить удаление загрузки. Подробности записаны в журнал.",
			dangerBannerClass
	}
}

func formatSize(bytes int64) string {
	if bytes < 0 {
		return "0 Б"
	}
	const bytesPerKiB = 1024
	const unit = float64(bytesPerKiB)
	if bytes < bytesPerKiB {
		return fmt.Sprintf("%d Б", bytes)
	}
	units := []string{"КБ", "МБ", "ГБ", "ТБ"}
	val := float64(bytes) / unit
	idx := 0
	for val >= unit && idx < len(units)-1 {
		val /= unit
		idx++
	}
	return fmt.Sprintf("%.1f %s", val, units[idx])
}

func formatProgress(progress float64) string {
	if math.IsNaN(progress) || progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	const percentMultiplier = 100
	return fmt.Sprintf("%.0f%%", progress*percentMultiplier)
}
