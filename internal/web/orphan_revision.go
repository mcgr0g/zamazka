package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"zamazka/internal/domain"
)

//go:embed templates/orphans_list.html
var orphansListTemplateSource string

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
