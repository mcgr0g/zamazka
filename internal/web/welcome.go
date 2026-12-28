package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/environment"
)

//go:embed templates/welcome.html
var welcomeTemplateSource string

const (
	emptyValueLabel           = "Не задана"
	staticBulmaSuffix         = "/static/bulma.min.css"
	externalLookupCheckSuffix = "/external-lookup/check"
	infoTagClass              = "is-info is-light"
	ariaRoleStatus            = "status"
	categoryPathUnknown       = "не получено"
	categoryNotFoundLabel     = "категория не найдена"
	categoryPathEmpty         = "путь не задан"
)

type welcomeCategoryCell struct {
	Name    string
	Path    string
	Detail  string
	IsError bool
}

type welcomeCategoryRow struct {
	ContentType     string
	ForAnalysis     welcomeCategoryCell
	AfterEnrichment welcomeCategoryCell
}

type welcomeViewData struct {
	StylesheetURL                 string
	ShowNavigation                bool
	ShowDownloadsNav              bool
	ShowHistoryNav                bool
	ShowOrphansNav                bool
	NavCols                       int
	OverviewURL                   string
	DownloadsURL                  string
	HistoryURL                    string
	OrphansURL                    string
	Version                       string
	QBittorrentAddress            string
	TLSIgnoreLabel                string
	TLSIgnoreTagClass             string
	ConnectionLabel               string
	ConnectionBannerClass         string
	ConnectionNote                string
	HasConnectionFailure          bool
	ConnectionFailure             string
	ShowOverviewOnlyNotice        bool
	OverviewOnlyNotice            string
	OverviewOnlyDetail            string
	HasConfigWriteFailure         bool
	ConfigWriteFailure            string
	HasAnimeCategoryOverlap       bool
	Categories                    []welcomeCategoryRow
	AnimeStrategy                 string
	AnimeRemuxTag                 string
	RedownloadStrategy            string
	ShowRedownloadSchedule        bool
	RedownloadScheduleLabel       string
	ExternalLookupEnabled         bool
	ExternalLookupLabel           string
	ExternalLookupTagClass        string
	ExternalLookupIsDisabled      bool
	ExternalLookupIsMisconfigured bool
	ExternalLookupIsReady         bool
	ExternalLookupMisconfigText   string
	HasExternalLookupProvider     bool
	ExternalLookupProvider        string
	HasExternalLookupEndpoint     bool
	ExternalLookupEndpoint        string
	HasExternalLookupLanguage     bool
	ExternalLookupLanguage        string
	ShowExternalLookupCheckButton bool
	ExternalLookupCheckURL        string
	HasExternalLookupHealthResult bool
	ExternalLookupHealthBanner    string
	ExternalLookupHealthRole      string
	ExternalLookupHealthTitle     string
	ExternalLookupHealthMessage   string
	ExternalLookupHealthReady     string
	ExternalLookupHealthUnavail   string
}

func buildWelcomeViewData(basePrefix string, info *environment.Info, showNavigation bool) welcomeViewData {
	return buildWelcomeViewDataWithPaths(basePrefix, info, showNavigation, nil, false, false)
}

func buildWelcomeViewDataWithPaths(
	basePrefix string,
	info *environment.Info,
	showNavigation bool,
	paths map[string]string,
	pathsOK bool,
	hasPathsReader bool,
) welcomeViewData {
	prefix := strings.TrimRight(basePrefix, "/")
	animePending := strings.TrimSpace(info.AnimeCategories.ForAnalysis)
	animeEnriched := strings.TrimSpace(info.AnimeCategories.AfterEnrichment)
	data := welcomeViewData{
		StylesheetURL:           prefix + staticBulmaSuffix,
		ShowNavigation:          showNavigation,
		ShowDownloadsNav:        showNavigation,
		NavCols:                 2,
		OverviewURL:             prefix + "/",
		DownloadsURL:            prefix + "/downloads",
		HistoryURL:              prefix + "/history",
		OrphansURL:              prefix + "/orphans",
		ExternalLookupCheckURL:  prefix + externalLookupCheckSuffix,
		Version:                 nonEmptyOr(info.Version, emptyValueLabel),
		QBittorrentAddress:      nonEmptyOr(info.QBittorrentAddress, environment.UnavailableAddressText),
		TLSIgnoreLabel:          "Нет",
		TLSIgnoreTagClass:       infoTagClass,
		HasConfigWriteFailure:   info.ConfigWriteFailure != "",
		ConfigWriteFailure:      info.ConfigWriteFailure,
		HasAnimeCategoryOverlap: animePending != "" && animeEnriched != "" && animePending == animeEnriched,
		Categories: []welcomeCategoryRow{
			{
				ContentType:     "Сериалы",
				ForAnalysis:     resolveWelcomeCategoryCell(info.SeriesCategories.ForAnalysis, paths, pathsOK, false),
				AfterEnrichment: resolveWelcomeCategoryCell(info.SeriesCategories.AfterEnrichment, paths, pathsOK, true),
			},
			{
				ContentType:     "Фильмы",
				ForAnalysis:     resolveWelcomeCategoryCell(info.MovieCategories.ForAnalysis, paths, pathsOK, false),
				AfterEnrichment: resolveWelcomeCategoryCell(info.MovieCategories.AfterEnrichment, paths, pathsOK, true),
			},
			{
				ContentType:     "Аниме",
				ForAnalysis:     resolveWelcomeCategoryCell(info.AnimeCategories.ForAnalysis, paths, pathsOK, false),
				AfterEnrichment: resolveWelcomeCategoryCell(info.AnimeCategories.AfterEnrichment, paths, pathsOK, true),
			},
		},
		AnimeStrategy:      formatAnimeStrategy(info.AnimeStrategy),
		AnimeRemuxTag:      nonEmptyOr(info.AnimeRemuxTag, emptyValueLabel),
		RedownloadStrategy: formatRedownloadStrategy(info.RedownloadStrategy),
	}
	if info.RedownloadStrategy == domain.RedownloadAuto && info.RedownloadScanMin > 0 {
		data.ShowRedownloadSchedule = true
		data.RedownloadScheduleLabel = fmt.Sprintf("каждые %d мин", info.RedownloadScanMin)
	}

	applyExternalLookupConfig(&data, info, false)

	if info.QBittorrentTLSIgnore {
		data.TLSIgnoreLabel = "Да"
		data.TLSIgnoreTagClass = warningTagClass
	}

	switch info.ConnectionStatus {
	case environment.ConnectionConnected:
		data.ConnectionLabel = "подтверждён при запуске"
		data.ConnectionBannerClass = successBannerClass
		if hasPathsReader {
			data.ConnectionNote = "Показан исход единственной попытки входа при старте. Пути сохранения категорий запрашиваются у qBittorrent только для чтения при открытии обзора."
		} else {
			data.ConnectionNote = "Показан исход единственной попытки входа при старте; текущая доступность qBittorrent не проверяется при открытии обзора."
		}
	case environment.ConnectionFailed:
		data.ConnectionLabel = "не выполнен"
		data.ConnectionBannerClass = dangerBannerClass
		data.HasConnectionFailure = true
		data.ConnectionFailure = nonEmptyOr(info.ConnectionFailure, "Причина не указана")
		data.ConnectionNote = "Доступен только «Обзор»; остальные сценарии отключены до перезапуска приложения после восстановления подключения. Действующие настройки доступны для проверки."
	default:
		data.ConnectionLabel = "исход неизвестен"
		data.ConnectionBannerClass = lightTagClass
		data.ConnectionNote = "Результат начального входа отсутствует; наличие настроек не означает установленного подключения."
	}

	return data
}

func resolveWelcomeCategoryCell(rawName string, paths map[string]string, pathsOK, required bool) welcomeCategoryCell {
	name := strings.TrimSpace(rawName)
	if name == "" {
		detail := ""
		if required {
			detail = "укажите категорию в конфигурации"
		}
		return welcomeCategoryCell{
			Name:    emptyValueLabel,
			Detail:  detail,
			IsError: required,
		}
	}
	if !pathsOK {
		return welcomeCategoryCell{
			Name:   name,
			Detail: categoryPathUnknown,
		}
	}
	savePath, ok := paths[name]
	if !ok {
		return welcomeCategoryCell{
			Name:    name,
			Detail:  categoryNotFoundLabel,
			IsError: required,
		}
	}
	trimmedPath := strings.TrimSpace(savePath)
	if trimmedPath == "" {
		return welcomeCategoryCell{
			Name:    name,
			Detail:  categoryPathEmpty,
			IsError: required,
		}
	}
	return welcomeCategoryCell{
		Name: name,
		Path: trimmedPath,
	}
}

func formatAnimeStrategy(strategy domain.AnimeStrategy) string {
	switch strategy {
	case domain.StrategyFlatRename:
		return labelFlatRename
	case domain.StrategyRemux:
		return "переупаковка (remux)"
	default:
		return nonEmptyOr(string(strategy), emptyValueLabel)
	}
}

func formatRedownloadStrategy(strategy domain.RedownloadStrategy) string {
	switch strategy {
	case domain.RedownloadManual:
		return "ручной выбор (manual)"
	case domain.RedownloadAuto:
		return "автоматическое применение (auto)"
	default:
		return nonEmptyOr(string(strategy), emptyValueLabel)
	}
}

func (h *appHandler) renderOverview(w http.ResponseWriter, r *http.Request, health *domain.ExternalLookupHealthResult, healthUnavailable bool) {
	showNav := !h.overviewOnly && (h.downloads != nil || h.history != nil || h.orphansService != nil)
	paths, pathsOK := h.loadWelcomeCategoryPaths(r)
	data := buildWelcomeViewDataWithPaths(h.prefix, &h.overview, showNav, paths, pathsOK, h.categoryPaths != nil)
	if h.overviewOnly && h.overviewOnlyReason != OverviewOnlyReasonQBittorrentFailed {
		data.ShowOverviewOnlyNotice = true
		data.OverviewOnlyNotice = "Остальные сценарии отключены для текущего запуска; доступны только обзор состояния и действующих настроек."
		data.OverviewOnlyDetail = h.overviewOnlyDetail
	}
	applyExternalLookupConfig(&data, &h.overview, h.externalLookup != nil)
	if healthUnavailable {
		data.HasExternalLookupHealthResult = true
		data.ExternalLookupHealthBanner = warningTagClass
		data.ExternalLookupHealthRole = ariaRoleStatus
		data.ExternalLookupHealthTitle = "Проверка недоступна"
		data.ExternalLookupHealthMessage = "Сервис внешнего поиска не подключён. Локальная работа zamazka не затронута."
	} else if health != nil {
		applyExternalLookupHealth(&data, health)
	}
	data.ShowDownloadsNav = !h.overviewOnly && h.downloads != nil
	data.ShowHistoryNav = !h.overviewOnly && h.history != nil
	data.ShowOrphansNav = !h.overviewOnly && h.orphansService != nil
	data.NavCols = 1
	if data.ShowDownloadsNav {
		data.NavCols++
	}
	if data.ShowHistoryNav {
		data.NavCols++
	}
	if data.ShowOrphansNav {
		data.NavCols++
	}
	h.renderTemplate(w, r, http.StatusOK, h.pages.welcome, data, "welcome")
}

func (h *appHandler) handleExternalLookupCheck(w http.ResponseWriter, r *http.Request) {
	if h.externalLookup == nil {
		h.renderOverview(w, r, nil, true)
		return
	}
	res := h.externalLookup.CheckHealth(r.Context())
	h.renderOverview(w, r, &res, false)
}

func resolveExternalLookupStatus(info *environment.Info) domain.ExternalLookupStatusKind {
	switch info.ExternalLookupStatus {
	case domain.ExternalLookupDisabled, domain.ExternalLookupMisconfigured, domain.ExternalLookupReady:
		return info.ExternalLookupStatus
	default:
		if info.ExternalLookupEnabled {
			return domain.ExternalLookupReady
		}
		return domain.ExternalLookupDisabled
	}
}

func applyExternalLookupConfig(data *welcomeViewData, info *environment.Info, hasService bool) {
	status := resolveExternalLookupStatus(info)
	data.ExternalLookupIsDisabled = false
	data.ExternalLookupIsMisconfigured = false
	data.ExternalLookupIsReady = false
	data.ExternalLookupMisconfigText = ""
	data.HasExternalLookupProvider = false
	data.ExternalLookupProvider = ""
	data.HasExternalLookupEndpoint = false
	data.ExternalLookupEndpoint = ""
	data.HasExternalLookupLanguage = false
	data.ExternalLookupLanguage = ""
	data.ShowExternalLookupCheckButton = false

	switch status {
	case domain.ExternalLookupMisconfigured:
		data.ExternalLookupEnabled = true
		data.ExternalLookupLabel = "Недонастроен"
		data.ExternalLookupTagClass = warningTagClass
		data.ExternalLookupIsMisconfigured = true
		data.ExternalLookupMisconfigText = externalLookupMisconfigText(info.ExternalLookupMisconfigReason)
	case domain.ExternalLookupReady:
		externalProvider := strings.TrimSpace(info.ExternalLookupProvider)
		externalEndpoint := strings.TrimSpace(info.ExternalLookupEndpoint)
		externalLanguage := strings.TrimSpace(info.ExternalLookupLanguage)
		data.ExternalLookupEnabled = true
		data.ExternalLookupLabel = "Настроен"
		data.ExternalLookupTagClass = infoTagClass
		data.ExternalLookupIsReady = true
		data.HasExternalLookupProvider = externalProvider != ""
		data.ExternalLookupProvider = externalProvider
		data.HasExternalLookupEndpoint = externalEndpoint != ""
		data.ExternalLookupEndpoint = nonEmptyOr(externalEndpoint, environment.UnavailableAddressText)
		data.HasExternalLookupLanguage = externalLanguage != ""
		data.ExternalLookupLanguage = externalLanguage
		data.ShowExternalLookupCheckButton = hasService
	default:
		data.ExternalLookupEnabled = false
		data.ExternalLookupLabel = "Выключен"
		data.ExternalLookupTagClass = lightTagClass
		data.ExternalLookupIsDisabled = true
	}
}

func applyExternalLookupHealth(data *welcomeViewData, res *domain.ExternalLookupHealthResult) {
	data.HasExternalLookupHealthResult = true
	data.ExternalLookupHealthReady = joinCleanEngines(res.ReadyEngines)
	data.ExternalLookupHealthUnavail = joinCleanEngines(res.UnavailableEngines)

	if res.Available && !res.Degraded {
		data.ExternalLookupHealthBanner = successBannerClass
		data.ExternalLookupHealthRole = ariaRoleStatus
		data.ExternalLookupHealthTitle = "Доступен"
		data.ExternalLookupHealthMessage = "Сервис ответил без поисковых запросов."
		data.ExternalLookupHealthUnavail = ""
		return
	}
	if res.Available && res.Degraded {
		data.ExternalLookupHealthBanner = warningTagClass
		data.ExternalLookupHealthRole = ariaRoleStatus
		data.ExternalLookupHealthTitle = "Доступен частично"
		data.ExternalLookupHealthMessage = "Сервис ответил без поисковых запросов, но часть движков недоступна."
		return
	}

	data.ExternalLookupHealthTitle = "Недоступен"
	data.ExternalLookupHealthReady = ""
	if errors.Is(res.Err, domain.ErrExternalLookupDisabled) || errors.Is(res.Err, domain.ErrExternalLookupMisconfigured) {
		data.ExternalLookupHealthBanner = warningTagClass
		data.ExternalLookupHealthRole = ariaRoleStatus
	} else {
		data.ExternalLookupHealthBanner = dangerBannerClass
		data.ExternalLookupHealthRole = "alert"
	}
	data.ExternalLookupHealthMessage = externalLookupHealthErrText(res)
}

func externalLookupMisconfigText(reason domain.ExternalLookupMisconfigReason) string {
	switch reason {
	case domain.ExternalLookupMisconfigMissingProvider:
		return "Не указан провайдер внешнего поиска (external_lookup.provider / EXT_LOOKUP_PROVIDER)."
	case domain.ExternalLookupMisconfigUnknownProvider:
		return "Указан неподдерживаемый провайдер внешнего поиска (external_lookup.provider / EXT_LOOKUP_PROVIDER)."
	case domain.ExternalLookupMisconfigMissingEndpoint:
		return "Не указан адрес сервиса внешнего поиска (external_lookup.endpoint / EXT_LOOKUP_ENDPOINT)."
	case domain.ExternalLookupMisconfigInvalidEndpoint:
		return "Некорректный адрес сервиса внешнего поиска (external_lookup.endpoint / EXT_LOOKUP_ENDPOINT). Допустим только http/https-адрес без логина/пароля и фрагмента."
	case domain.ExternalLookupMisconfigMissingTimeout:
		return "Не указан таймаут внешнего поиска (external_lookup.timeout / EXT_LOOKUP_TIMEOUT)."
	case domain.ExternalLookupMisconfigInvalidTimeout:
		return "Некорректный таймаут внешнего поиска (external_lookup.timeout / EXT_LOOKUP_TIMEOUT). Укажите положительную длительность."
	default:
		return "Настройки внешнего поиска неполны или некорректны."
	}
}

func externalLookupHealthErrText(res *domain.ExternalLookupHealthResult) string {
	switch {
	case errors.Is(res.Err, domain.ErrExternalLookupDisabled):
		return "Внешний поиск выключен в конфигурации. Сетевой запрос не выполнялся."
	case errors.Is(res.Err, domain.ErrExternalLookupMisconfigured):
		return externalLookupMisconfigText(res.ConfigState.MisconfigReason) + " Сетевой запрос не выполнялся."
	case errors.Is(res.Err, domain.ErrExternalLookupTimeout):
		return "Истекло время ожидания ответа сервиса внешнего поиска. Локальная работа zamazka не затронута."
	case errors.Is(res.Err, domain.ErrExternalLookupBadResponse):
		return "Сервис внешнего поиска вернул некорректный ответ. Локальная работа zamazka не затронута."
	default:
		return "Не удалось подключиться к сервису внешнего поиска. Локальная работа zamazka не затронута."
	}
}

func joinCleanEngines(engines []string) string {
	cleaned := make([]string, 0, len(engines))
	for _, engine := range engines {
		if trimmed := strings.TrimSpace(engine); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return strings.Join(cleaned, ", ")
}

func nonEmptyOr(value, fallback string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}
