package web

import (
	_ "embed"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/redownload"
)

const (
	downloadsFilterAll        = "all"
	downloadsFilterRedownload = "redownload"
	downloadsFilterRegular    = "regular"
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

type downloadsFilterChip struct {
	Label  string
	URL    string
	Active bool
}

type downloadItemView struct {
	Hash                 string
	Name                 string
	Category             string
	AddedOn              int64
	SizeLabel            string
	NumFiles             int
	ProgressLabel        string
	State                string
	IsProcessing         bool
	ProcessingBadgeLabel string
	IsFailed             bool
	ProcessingError      string
	IsRedownload         bool
	IsRedownloadBlocked  bool
	RedownloadBadgeLabel string
	RedownloadSummary    string
	RedownloadURL        string
	CanAnalyze           bool
	CanRetry             bool
	CanDelete            bool
	AnalyzeURL           string
	DeleteURL            string
	RetryActionURL       string
}

type downloadsViewData struct {
	StylesheetURL         string
	OverviewURL           string
	DownloadsURL          string
	HistoryURL            string
	OrphansURL            string
	ShowHistoryNav        bool
	ShowOrphansNav        bool
	NavCols               int
	ContentTypeLabel      string
	RetryURL              string
	ErrorMessage          string
	RedownloadEvalWarning string
	ShowRedownloadFilter  bool
	RedownloadCount       int
	ActiveFilter          string
	FilterChips           []downloadsFilterChip
	ShowAllURL            string
	Items                 []downloadItemView
	Tabs                  []contentTypeTab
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
	filter := parseDownloadsFilter(r.URL.Query().Get("filter"))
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

	views := make([]downloadItemView, 0, len(items))
	for i := range items {
		views = append(views, h.toDownloadItemView(&items[i]))
	}
	views = h.mergeRedownloadSection(r, contentType, items, views, &data)
	sortDownloadItemViews(views)
	data.Items = h.applyDownloadsFilter(contentType, filter, views, &data)

	h.renderTemplate(w, r, http.StatusOK, h.pages.downloads, data, "downloads")
}

func (h *appHandler) mergeRedownloadSection(
	r *http.Request,
	contentType domain.DownloadCategory,
	items []downloads.Item,
	views []downloadItemView,
	data *downloadsViewData,
) []downloadItemView {
	if h.redownload == nil {
		return views
	}
	pendingTorrents := make([]redownload.TorrentDownload, 0, len(items))
	for i := range items {
		it := &items[i]
		pendingTorrents = append(pendingTorrents, redownload.TorrentDownload{
			Hash:     it.Hash,
			Name:     it.Name,
			Category: it.Category,
			Size:     it.Size,
			NumFiles: it.NumFiles,
			AddedOn:  it.AddedOn,
			State:    it.State,
			Progress: it.Progress,
		})
	}
	section, rdErr := h.redownload.EvaluateSection(r.Context(), contentType, pendingTorrents)
	if rdErr != nil {
		h.logger.Warn("failed to evaluate redownloads", "content_type", contentType, "err", rdErr)
		data.RedownloadEvalWarning = "Не удалось проверить перезагрузки — доступен обычный анализ загрузок."
		return views
	}

	seen := make(map[string]struct{}, len(views))
	for i := range views {
		seen[strings.ToLower(strings.TrimSpace(views[i].Hash))] = struct{}{}
		if badge, ok := section.Badges[views[i].Hash]; ok {
			h.applyRedownloadBadge(&views[i], contentType, &badge)
		}
	}
	for i := range section.TargetItems {
		ti := &section.TargetItems[i]
		norm := strings.ToLower(strings.TrimSpace(ti.Hash))
		if _, exists := seen[norm]; exists {
			continue
		}
		seen[norm] = struct{}{}
		views = append(views, h.toTargetRedownloadItemView(contentType, ti))
	}
	return views
}

func (h *appHandler) applyDownloadsFilter(
	contentType domain.DownloadCategory,
	filter string,
	views []downloadItemView,
	data *downloadsViewData,
) []downloadItemView {
	redownloadCount := 0
	for i := range views {
		if views[i].IsRedownload {
			redownloadCount++
		}
	}
	if redownloadCount == 0 {
		return views
	}

	data.ShowRedownloadFilter = true
	data.RedownloadCount = redownloadCount
	data.ActiveFilter = filter
	data.ShowAllURL = h.downloadsFilterURL(contentType, downloadsFilterAll)
	data.FilterChips = []downloadsFilterChip{
		{Label: "Все", URL: h.downloadsFilterURL(contentType, downloadsFilterAll), Active: filter == downloadsFilterAll},
		{Label: "Перезагрузки", URL: h.downloadsFilterURL(contentType, downloadsFilterRedownload), Active: filter == downloadsFilterRedownload},
		{Label: "Обычные", URL: h.downloadsFilterURL(contentType, downloadsFilterRegular), Active: filter == downloadsFilterRegular},
	}

	if filter == downloadsFilterAll {
		return views
	}
	filtered := make([]downloadItemView, 0, len(views))
	for i := range views {
		if filter == downloadsFilterRedownload && views[i].IsRedownload {
			filtered = append(filtered, views[i])
		} else if filter == downloadsFilterRegular && !views[i].IsRedownload {
			filtered = append(filtered, views[i])
		}
	}
	return filtered
}

func (h *appHandler) toTargetRedownloadItemView(contentType domain.DownloadCategory, item *domain.TargetRedownloadItem) downloadItemView {
	q := url.Values{
		"type": {string(contentType)},
		"hash": {item.Hash},
	}.Encode()
	v := downloadItemView{
		Hash:          item.Hash,
		Name:          item.Name,
		Category:      strings.TrimSpace(item.Category),
		AddedOn:       item.AddedOn,
		SizeLabel:     formatSize(item.Size),
		NumFiles:      item.NumFiles,
		ProgressLabel: formatProgress(item.Progress),
		State:         item.State,
		CanDelete:     true,
		AnalyzeURL:    h.prefix + "/analysis?" + q,
		DeleteURL:     h.prefix + "/downloads/delete?" + q,
	}
	h.applyRedownloadBadge(&v, contentType, &item.Badge)
	return v
}

func (h *appHandler) applyRedownloadBadge(v *downloadItemView, contentType domain.DownloadCategory, badge *domain.RedownloadBadge) {
	v.IsRedownload = true
	v.IsRedownloadBlocked = badge.Status == domain.RedownloadStatusBlocked
	if v.IsRedownloadBlocked {
		v.RedownloadBadgeLabel = "Перезагрузка остановлена"
	} else {
		v.RedownloadBadgeLabel = "Похоже на перезагрузку"
	}
	v.RedownloadSummary = strings.TrimSpace(badge.SummaryText)
	if v.Category == "" && strings.TrimSpace(badge.SourceCategory) != "" {
		v.Category = strings.TrimSpace(badge.SourceCategory)
	}
	q := url.Values{
		"type": {string(contentType)},
		"hash": {v.Hash},
	}.Encode()
	v.RedownloadURL = h.prefix + "/redownload?" + q
}

func (h *appHandler) downloadsFilterURL(contentType domain.DownloadCategory, filter string) string {
	vals := url.Values{"type": {string(contentType)}}
	if filter != "" {
		vals.Set("filter", filter)
	}
	return h.prefix + "/downloads?" + vals.Encode()
}

func parseDownloadsFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case downloadsFilterRedownload:
		return downloadsFilterRedownload
	case downloadsFilterRegular:
		return downloadsFilterRegular
	default:
		return downloadsFilterAll
	}
}

func sortDownloadItemViews(views []downloadItemView) {
	sort.Slice(views, func(i, j int) bool {
		if views[i].AddedOn != views[j].AddedOn {
			return views[i].AddedOn > views[j].AddedOn
		}
		if views[i].Name != views[j].Name {
			return views[i].Name < views[j].Name
		}
		return views[i].Hash < views[j].Hash
	})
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
		Category:        strings.TrimSpace(item.Category),
		AddedOn:         item.AddedOn,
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
	if v.IsProcessing {
		if item.RemuxTotalEpisodes > 0 {
			completed := min(max(item.RemuxCompletedEpisodes, 0), item.RemuxTotalEpisodes)
			v.ProcessingBadgeLabel = fmt.Sprintf("Переупаковывается: %d из %d", completed, item.RemuxTotalEpisodes)
		} else {
			v.ProcessingBadgeLabel = "Переупаковывается…"
		}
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
	case errors.Is(err, downloads.ErrDeleteCompletedForbidden):
		return http.StatusConflict,
			"Эта загрузка уже находится в завершённой истории. Для удаления перейдите в раздел «История».",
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
