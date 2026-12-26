package web

import (
	_ "embed"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/environment"
)

//go:embed templates/welcome.html
var welcomeTemplateSource string

const (
	emptyValueLabel       = "Не задана"
	staticBulmaSuffix     = "/static/bulma.min.css"
	categoryPathUnknown   = "не получено"
	categoryNotFoundLabel = "категория не найдена"
	categoryPathEmpty     = "путь не задан"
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
	StylesheetURL             string
	ShowNavigation            bool
	ShowDownloadsNav          bool
	ShowHistoryNav            bool
	ShowOrphansNav            bool
	NavCols                   int
	OverviewURL               string
	DownloadsURL              string
	HistoryURL                string
	OrphansURL                string
	Version                   string
	QBittorrentAddress        string
	TLSIgnoreLabel            string
	TLSIgnoreTagClass         string
	ConnectionLabel           string
	ConnectionBannerClass     string
	ConnectionNote            string
	HasConnectionFailure      bool
	ConnectionFailure         string
	HasConfigWriteFailure     bool
	ConfigWriteFailure        string
	HasAnimeCategoryOverlap   bool
	Categories                []welcomeCategoryRow
	AnimeStrategy             string
	AnimeRemuxTag             string
	RedownloadStrategy        string
	ExternalLookupEnabled     bool
	ExternalLookupLabel       string
	ExternalLookupTagClass    string
	HasExternalLookupProvider bool
	ExternalLookupProvider    string
	ExternalLookupEndpoint    string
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
	externalProvider := strings.TrimSpace(info.ExternalLookupProvider)
	data := welcomeViewData{
		StylesheetURL:           prefix + staticBulmaSuffix,
		ShowNavigation:          showNavigation,
		ShowDownloadsNav:        showNavigation,
		NavCols:                 2,
		OverviewURL:             prefix + "/",
		DownloadsURL:            prefix + "/downloads",
		HistoryURL:              prefix + "/history",
		OrphansURL:              prefix + "/orphans",
		Version:                 nonEmptyOr(info.Version, emptyValueLabel),
		QBittorrentAddress:      nonEmptyOr(info.QBittorrentAddress, environment.UnavailableAddressText),
		TLSIgnoreLabel:          "Нет",
		TLSIgnoreTagClass:       "is-info is-light",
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
		AnimeStrategy:             formatAnimeStrategy(info.AnimeStrategy),
		AnimeRemuxTag:             nonEmptyOr(info.AnimeRemuxTag, emptyValueLabel),
		RedownloadStrategy:        formatRedownloadStrategy(info.RedownloadStrategy),
		ExternalLookupEnabled:     info.ExternalLookupEnabled,
		ExternalLookupLabel:       "Выключен",
		ExternalLookupTagClass:    lightTagClass,
		HasExternalLookupProvider: info.ExternalLookupEnabled && externalProvider != "",
		ExternalLookupProvider:    externalProvider,
		ExternalLookupEndpoint:    nonEmptyOr(info.ExternalLookupEndpoint, environment.UnavailableAddressText),
	}

	if info.ExternalLookupEnabled {
		data.ExternalLookupLabel = "Включён"
		data.ExternalLookupTagClass = "is-info is-light"
	}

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

func nonEmptyOr(value, fallback string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}
