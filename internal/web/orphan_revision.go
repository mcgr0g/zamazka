package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zamazka/internal/domain"
)

//go:embed templates/orphans_list.html
var orphansListTemplateSource string

//go:embed templates/orphan_confirm.html
var orphanConfirmTemplateSource string

type orphanFileView struct {
	DisplayPath string
	KindLabel   string
}

type orphanListItemView struct {
	Title              string
	Subtitle           string
	ContentTypeLabel   string
	IsRemuxWithContent bool
	IsHistoryOnly      bool
	BaseDir            string
	BaseDirLabel       string
	PresentFiles       []orphanFileView
	InspectionWarning  string
	ConfirmURL         string
	ActionLabel        string
	ActionButtonClass  string
}

type orphansListViewData struct {
	StylesheetURL         string
	OverviewURL           string
	DownloadsURL          string
	HistoryURL            string
	OrphansURL            string
	ScanActionURL         string
	ShowDownloadsNav      bool
	ShowHistoryNav        bool
	NavCols               int
	ScanBadgeLabel        string
	ScanBadgeClass        string
	ScanStatusText        string
	ShowScheduleOffBanner bool
	HasScanResult         bool
	ScanCheckedCount      int
	ScanMarkedCount       int
	ScanRestoredCount     int
	ScanErrorMessage      string
	ListErrorMessage      string
	Items                 []orphanListItemView
}

type orphanConfirmViewData struct {
	StylesheetURL        string
	PageTitle            string
	PageHeading          string
	HeaderSubtitle       string
	BackURL              string
	CancelURL            string
	ListURL              string
	DeleteURL            string
	RetryConfirmURL      string
	ShowRetryConfirm     bool
	IsOutcome            bool
	OutcomeIsAlert       bool
	HistoryRemoved       bool
	OutcomeBannerClass   string
	OutcomeHeading       string
	OutcomeMessage       string
	Warnings             []string
	ProblemPaths         []string
	Steps                []historyStepView
	ErrorMessage         string
	ErrorBannerClass     string
	CanConfirm           bool
	ContentTypeLabel     string
	IsRemuxWithContent   bool
	ConsequenceBoxClass  string
	ConsequenceTitle     string
	BaseDir              string
	BaseDirLabel         string
	PresentFiles         []orphanFileView
	FileDestinationLabel string
	InspectionWarning    string
	ConsequenceLines     []string
	Revision             string
	Action               string
	ConfirmButtonLabel   string
	ConfirmButtonClass   string
}

func (h *appHandler) handleOrphansList(w http.ResponseWriter, r *http.Request) {
	status := h.orphansService.ScanStatus()
	data := h.baseOrphansListViewData(&status)

	items, err := h.orphansService.ListOrphans(r.Context())
	if err != nil {
		h.logger.Error("failed to list orphans", "err", err)
		data.ListErrorMessage = "Не удалось загрузить список потеряшек. Подробности записаны в журнал."
		h.renderTemplate(w, r, http.StatusInternalServerError, h.pages.orphansList, data, "orphans_list")
		return
	}

	data.Items = h.toOrphanListItemViews(items)
	h.renderTemplate(w, r, http.StatusOK, h.pages.orphansList, data, "orphans_list")
}

func (h *appHandler) handleOrphansScan(w http.ResponseWriter, r *http.Request) {
	summary, scanErr := h.orphansService.Scan(r.Context())
	status := h.orphansService.ScanStatus()
	data := h.baseOrphansListViewData(&status)

	if scanErr != nil {
		h.logger.Warn("manual orphan scan failed", "err", scanErr)
		data.ScanErrorMessage = orphanScanErrorMessage(scanErr)
	} else {
		data.HasScanResult = true
		data.ScanCheckedCount = summary.CheckedCount
		data.ScanMarkedCount = summary.MarkedOrphanCount
		data.ScanRestoredCount = summary.RestoredCount
	}

	items, listErr := h.orphansService.ListOrphans(r.Context())
	if listErr != nil {
		h.logger.Error("failed to list orphans after scan", "err", listErr)
		data.ListErrorMessage = "Не удалось загрузить список потеряшек. Подробности записаны в журнал."
		h.renderTemplate(w, r, http.StatusInternalServerError, h.pages.orphansList, data, "orphans_list")
		return
	}

	data.Items = h.toOrphanListItemViews(items)
	h.renderTemplate(w, r, http.StatusOK, h.pages.orphansList, data, "orphans_list")
}

func (h *appHandler) handleOrphanConfirm(w http.ResponseWriter, r *http.Request) {
	listURL := h.prefix + "/orphans"
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.baseOrphanConfirmViewData(domain.HistoryKey{}, "", listURL)
		data.ErrorMessage = "Некорректный идентификатор потеряшки."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.orphanConfirm, data, "orphan_confirm")
		return
	}

	item, err := h.orphansService.Confirmation(r.Context(), key)
	if err != nil {
		status, msg, _ := orphanConfirmErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("failed to prepare orphan confirmation", "content_type", key.ContentType, "id", key.ID, "err", err)
		}
		data := h.baseOrphanConfirmViewData(key, "", listURL)
		data.ErrorMessage = msg
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, status, h.pages.orphanConfirm, data, "orphan_confirm")
		return
	}

	data := h.buildOrphanConfirmViewData(&item)
	h.renderTemplate(w, r, http.StatusOK, h.pages.orphanConfirm, data, "orphan_confirm")
}

func (h *appHandler) handleOrphanDelete(w http.ResponseWriter, r *http.Request) {
	listURL := h.prefix + "/orphans"
	key, err := parseHistoryKey(r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		data := h.baseOrphanConfirmViewData(domain.HistoryKey{}, "", listURL)
		data.ErrorMessage = "Некорректный идентификатор потеряшки."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.orphanConfirm, data, "orphan_confirm")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxHistoryFormBytes)
	if err = r.ParseForm(); err != nil {
		data := h.baseOrphanConfirmViewData(key, "", listURL)
		data.ErrorMessage = "Некорректные данные формы подтверждения."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.orphanConfirm, data, "orphan_confirm")
		return
	}

	revision := strings.TrimSpace(r.PostFormValue("revision"))
	action := domain.OrphanAction(strings.TrimSpace(r.PostFormValue("action")))
	if revision == "" || !action.Valid() {
		data := h.baseOrphanConfirmViewData(key, action, listURL)
		data.ErrorMessage = "Не переданы обязательные параметры подтверждения действия."
		data.ErrorBannerClass = dangerBannerClass
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.orphanConfirm, data, "orphan_confirm")
		return
	}

	outcome, err := h.orphansService.Execute(r.Context(), domain.OrphanCleanupCommand{
		Key:      key,
		Revision: domain.HistoryRevision(revision),
		Action:   action,
	})
	status := http.StatusOK
	if err != nil {
		status, _, _ = orphanConfirmErrorResponse(err)
		if status == http.StatusInternalServerError {
			h.logger.Error("orphan cleanup failed", "content_type", key.ContentType, "id", key.ID, "action", action, "err", err)
		}
	}

	data := h.buildOrphanOutcomeViewData(key, action, &outcome, err)
	h.renderTemplate(w, r, status, h.pages.orphanConfirm, data, "orphan_confirm")
}

func (h *appHandler) baseOrphanConfirmViewData(key domain.HistoryKey, action domain.OrphanAction, listURL string) orphanConfirmViewData {
	heading := orphanConfirmHeading(action)
	deleteURL := ""
	retryURL := ""
	if key.Valid() {
		deleteURL = h.orphanDeleteURL(key)
		retryURL = h.orphanConfirmURL(key)
	}
	return orphanConfirmViewData{
		StylesheetURL:   h.prefix + staticBulmaSuffix,
		PageTitle:       heading,
		PageHeading:     heading,
		HeaderSubtitle:  "Подтверждение действия",
		BackURL:         listURL,
		CancelURL:       listURL,
		ListURL:         listURL,
		DeleteURL:       deleteURL,
		RetryConfirmURL: retryURL,
	}
}

func (h *appHandler) buildOrphanConfirmViewData(item *domain.OrphanItem) orphanConfirmViewData {
	listURL := h.prefix + "/orphans"
	data := h.baseOrphanConfirmViewData(item.Key, item.Action, listURL)
	title := nonEmptyOr(item.Title, item.Key.ID)
	if item.Subtitle != "" {
		title += " · " + item.Subtitle
	}

	files := make([]orphanFileView, 0, len(item.PresentFiles))
	for i := range item.PresentFiles {
		f := &item.PresentFiles[i]
		files = append(files, orphanFileView{
			DisplayPath: nonEmptyOr(f.Path, f.RelativePath),
			KindLabel:   orphanArtifactKindLabel(f.Kind),
		})
	}

	data.CanConfirm = true
	data.ContentTypeLabel = orphanContentTypeLabel(item.ContentType, item.Strategy)
	data.IsRemuxWithContent = item.IsRemuxWithContent
	data.BaseDir = item.BaseDir
	data.PresentFiles = files
	data.InspectionWarning = item.InspectionWarning
	data.Revision = string(item.Revision)
	data.Action = string(item.Action)

	switch item.Action {
	case domain.OrphanActionDeleteRemux:
		data.ConsequenceBoxClass = dangerBannerClass
		data.ConsequenceTitle = fmt.Sprintf("Удалить переупаковку «%s» и историю?", title)
		data.BaseDirLabel = "Базовый каталог переупаковки:"
		data.FileDestinationLabel = "из медиатеки"
		data.ConsequenceLines = []string{
			"Опустевший каталог релиза — из медиатеки (другие релизы и соседние каталоги не затрагиваются).",
			"Запись — из локальной истории.",
		}
		data.ConfirmButtonLabel = "Удалить переупаковку и историю"
		data.ConfirmButtonClass = tagClassDanger
	case domain.OrphanActionDeleteHistoryOnly:
		data.ConsequenceBoxClass = successBannerClass
		data.ConsequenceTitle = fmt.Sprintf("Удалить «%s» из истории?", title)
		data.ConsequenceLines = []string{
			"Файлов приложения на диске нет — файловая система не затрагивается.",
			"Убирается только зависшая запись из локальной истории.",
		}
		data.ConfirmButtonLabel = "Удалить из истории"
		data.ConfirmButtonClass = "is-primary"
	default:
		data.ConsequenceBoxClass = dangerBannerClass
		data.ConsequenceTitle = fmt.Sprintf("Удалить остатки «%s» и историю?", title)
		data.BaseDirLabel = "Каталог загрузки:"
		data.FileDestinationLabel = "с диска"
		data.ConsequenceLines = []string{
			"Опустевший каталог загрузки — с диска (оставшиеся медиафайлы и посторонние каталоги не затрагиваются).",
			"Запись — из локальной истории.",
		}
		data.ConfirmButtonLabel = "Удалить остатки и историю"
		data.ConfirmButtonClass = tagClassDanger
	}

	return data
}

func (h *appHandler) buildOrphanOutcomeViewData(
	key domain.HistoryKey,
	action domain.OrphanAction,
	outcome *domain.OrphanCleanupOutcome,
	err error,
) orphanConfirmViewData {
	listURL := h.prefix + "/orphans"
	data := h.baseOrphanConfirmViewData(key, action, listURL)
	data.PageTitle = "Результат очистки"
	data.PageHeading = "Результат очистки"
	data.HeaderSubtitle = "Потеряшка"
	data.IsOutcome = true
	data.HistoryRemoved = outcome.HistoryRemoved
	data.ProblemPaths = outcome.ProblemPaths
	data.Warnings = translateOrphanWarnings(outcome.Warnings)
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
		_, msg, canRetry := orphanConfirmErrorResponse(err)
		data.OutcomeIsAlert = true
		data.OutcomeBannerClass = dangerBannerClass
		data.OutcomeHeading = "Не удалось завершить очистку"
		data.OutcomeMessage = msg
		data.ShowRetryConfirm = !data.HistoryRemoved && canRetry && data.RetryConfirmURL != ""
		return data
	}

	if len(data.Warnings) > 0 {
		data.OutcomeBannerClass = successBannerClass
		data.OutcomeHeading = "Очистка завершена с предупреждением"
		data.OutcomeMessage = "Доступные файлы приложения удалены."
	} else {
		data.OutcomeBannerClass = successBannerClass
		data.OutcomeHeading = "Очистка завершена"
		if action == domain.OrphanActionDeleteHistoryOnly {
			data.OutcomeMessage = "Файловая система не затрагивалась."
		} else {
			data.OutcomeMessage = "Остаточные файлы приложения удалены."
		}
	}
	return data
}

func (h *appHandler) baseOrphansListViewData(status *domain.OrphanScanStatus) orphansListViewData {
	navCols := 2
	if h.downloads != nil {
		navCols++
	}
	if h.history != nil {
		navCols++
	}

	badgeLabel := "Расписание отключено · 0 мин"
	badgeClass := warningTagClass
	statusText := "Проверка по расписанию не запускается"
	showScheduleOff := true

	if status.BackgroundEnabled {
		badgeLabel = fmt.Sprintf("По расписанию: каждые %d мин", status.IntervalMinutes)
		badgeClass = successBannerClass
		showScheduleOff = false
		if status.HasLastScan && !status.LastScan.ScannedAt.IsZero() {
			statusText = "Последняя проверка: " + formatOrphanScanTime(status.LastScan.ScannedAt)
		} else {
			statusText = "Проверка ещё не выполнялась"
		}
	} else if status.HasLastScan && !status.LastScan.ScannedAt.IsZero() {
		statusText = "Проверка по расписанию не запускается · последняя: " + formatOrphanScanTime(status.LastScan.ScannedAt)
	}

	return orphansListViewData{
		StylesheetURL:         h.prefix + staticBulmaSuffix,
		OverviewURL:           h.prefix + "/",
		DownloadsURL:          h.prefix + "/downloads",
		HistoryURL:            h.prefix + "/history",
		OrphansURL:            h.prefix + "/orphans",
		ScanActionURL:         h.prefix + "/orphans/scan",
		ShowDownloadsNav:      h.downloads != nil,
		ShowHistoryNav:        h.history != nil,
		NavCols:               navCols,
		ScanBadgeLabel:        badgeLabel,
		ScanBadgeClass:        badgeClass,
		ScanStatusText:        statusText,
		ShowScheduleOffBanner: showScheduleOff,
	}
}

func (h *appHandler) toOrphanListItemViews(items []domain.OrphanItem) []orphanListItemView {
	views := make([]orphanListItemView, 0, len(items))
	for i := range items {
		item := &items[i]
		files := make([]orphanFileView, 0, len(item.PresentFiles))
		for j := range item.PresentFiles {
			f := &item.PresentFiles[j]
			files = append(files, orphanFileView{
				DisplayPath: nonEmptyOr(f.RelativePath, f.Path),
				KindLabel:   orphanArtifactKindLabel(f.Kind),
			})
		}

		baseDirLabel := "Каталог загрузки:"
		if item.IsRemuxWithContent {
			baseDirLabel = "Базовый каталог переупаковки:"
		}

		actionLabel, actionBtnClass := orphanActionCopy(item.Action)
		views = append(views, orphanListItemView{
			Title:              nonEmptyOr(item.Title, item.Key.ID),
			Subtitle:           item.Subtitle,
			ContentTypeLabel:   orphanContentTypeLabel(item.ContentType, item.Strategy),
			IsRemuxWithContent: item.IsRemuxWithContent,
			IsHistoryOnly:      item.Action == domain.OrphanActionDeleteHistoryOnly,
			BaseDir:            item.BaseDir,
			BaseDirLabel:       baseDirLabel,
			PresentFiles:       files,
			InspectionWarning:  item.InspectionWarning,
			ConfirmURL:         h.orphanConfirmURL(item.Key),
			ActionLabel:        actionLabel,
			ActionButtonClass:  actionBtnClass,
		})
	}
	return views
}

func (h *appHandler) orphanConfirmURL(key domain.HistoryKey) string {
	return h.prefix + "/orphans/" + url.PathEscape(string(key.ContentType)) + "/" + url.PathEscape(key.ID) + "/confirm"
}

func (h *appHandler) orphanDeleteURL(key domain.HistoryKey) string {
	return h.prefix + "/orphans/" + url.PathEscape(string(key.ContentType)) + "/" + url.PathEscape(key.ID) + "/delete"
}

func orphanConfirmHeading(action domain.OrphanAction) string {
	switch action {
	case domain.OrphanActionDeleteArtifacts:
		return "Удалить остатки и историю"
	case domain.OrphanActionDeleteRemux:
		return "Удалить переупаковку и историю"
	case domain.OrphanActionDeleteHistoryOnly:
		return "Удалить из истории"
	default:
		return "Подтверждение удаления"
	}
}

func orphanConfirmErrorResponse(err error) (status int, message string, canRetry bool) {
	switch {
	case errors.Is(err, domain.ErrOrphanInvalidRequest):
		return http.StatusBadRequest, "Некорректный запрос очистки потеряшки.", false
	case errors.Is(err, domain.ErrOrphanNotFound):
		return http.StatusNotFound, "Потеряшка не найдена — возможно, она уже удалена или снова присутствует в qBittorrent.", false
	case errors.Is(err, domain.ErrOrphanNotOrphaned):
		return http.StatusConflict, "Загрузка снова присутствует в qBittorrent или запись больше не является потеряшкой.", false
	case errors.Is(err, domain.ErrOrphanRevisionConflict):
		return http.StatusConflict, "Состояние записи изменилось после открытия подтверждения. Откройте подтверждение повторно.", true
	case errors.Is(err, domain.ErrOrphanActionMismatch):
		return http.StatusConflict, "Доступное действие для этой потеряшки изменилось. Откройте подтверждение повторно.", true
	case errors.Is(err, domain.ErrHistoryScopeConflict), errors.Is(err, domain.ErrHistoryScopeOutsideRoot):
		return http.StatusConflict, "Область очистки конфликтует с другими файлами или выходит за разрешённый каталог. Удаление остановлено.", true
	case errors.Is(err, domain.ErrOrphanCleanupFailed):
		return http.StatusInternalServerError, "Ошибка файловой системы при удалении части файлов или каталогов. Подробности записаны в журнал.", true
	default:
		return http.StatusInternalServerError, "Не удалось выполнить операцию очистки потеряшки. Подробности записаны в журнал.", true
	}
}

func translateOrphanWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	out := make([]string, 0, len(warnings))
	for _, w := range warnings {
		switch w {
		case "cleanup_path_absent":
			out = append(out, "Часть ожидаемых файлов уже отсутствовала на диске к моменту очистки.")
		default:
			out = append(out, w)
		}
	}
	return out
}

func orphanContentTypeLabel(contentType domain.DownloadCategory, strategy domain.AnimeStrategy) string {
	switch contentType {
	case domain.CategorySerial:
		return "Сериал"
	case domain.CategoryKino:
		return "Фильм"
	case domain.CategoryAnime:
		if strategy == domain.StrategyRemux {
			return "Аниме · переупаковка"
		}
		return "Аниме · flat-rename"
	default:
		return string(contentType)
	}
}

func orphanArtifactKindLabel(kind domain.ExternalArtifactKind) string {
	switch kind {
	case domain.ArtifactNFOFile:
		return "nfo-файл"
	case domain.ArtifactIgnoreFile:
		return ".ignore"
	case domain.ArtifactPosterFile:
		return "постер"
	case domain.ArtifactRemuxEpisode:
		return "файл переупаковки"
	case domain.ArtifactRemuxPoster:
		return "постер переупаковки"
	case domain.ArtifactRemuxExtra:
		return "материал extra"
	default:
		return string(kind)
	}
}

func orphanActionCopy(action domain.OrphanAction) (label, buttonClass string) {
	switch action {
	case domain.OrphanActionDeleteArtifacts:
		return "Удалить остатки и историю…", "is-danger is-outlined"
	case domain.OrphanActionDeleteRemux:
		return "Удалить переупаковку и историю…", "is-danger is-outlined"
	case domain.OrphanActionDeleteHistoryOnly:
		return "Удалить из истории…", lightTagClass
	default:
		return "Удалить…", lightTagClass
	}
}

func orphanScanErrorMessage(err error) string {
	switch {
	case errors.Is(err, domain.ErrOrphanScanQBAuthFailed):
		return "Причина: ошибка авторизации в qBittorrent. Проверьте учётные данные и перезапустите приложение. Состояние истории не изменено — ни одна запись не помечена как потеряшка."
	case errors.Is(err, domain.ErrOrphanScanQBUnavailable):
		return "Причина: нет связи с qBittorrent (таймаут запроса или сбой сети). Состояние истории не изменено — ни одна запись не помечена как потеряшка."
	default:
		return "Причина: не удалось выполнить проверку загрузок. Подробности записаны в журнал. Состояние истории не изменено — ни одна запись не помечена как потеряшка."
	}
}

func formatOrphanScanTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(historyTimeLayout)
}
