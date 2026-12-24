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
	emptyValueLabel   = "Не задана"
	staticBulmaSuffix = "/static/bulma.min.css"
)

type welcomeCategoryRow struct {
	ContentType     string
	ForAnalysis     string
	AfterEnrichment string
}

type welcomeViewData struct {
	StylesheetURL             string
	ShowNavigation            bool
	ShowDownloadsNav          bool
	ShowHistoryNav            bool
	NavCols                   int
	OverviewURL               string
	DownloadsURL              string
	HistoryURL                string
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
	prefix := strings.TrimRight(basePrefix, "/")
	data := welcomeViewData{
		StylesheetURL:         prefix + staticBulmaSuffix,
		ShowNavigation:        showNavigation,
		ShowDownloadsNav:      showNavigation,
		NavCols:               2,
		OverviewURL:           prefix + "/",
		DownloadsURL:          prefix + "/downloads",
		HistoryURL:            prefix + "/history",
		Version:               nonEmptyOr(info.Version, emptyValueLabel),
		QBittorrentAddress:    nonEmptyOr(info.QBittorrentAddress, environment.UnavailableAddressText),
		TLSIgnoreLabel:        "Нет",
		TLSIgnoreTagClass:     "is-info is-light",
		HasConfigWriteFailure: info.ConfigWriteFailure != "",
		ConfigWriteFailure:    info.ConfigWriteFailure,
		Categories: []welcomeCategoryRow{
			{
				ContentType:     "Сериалы",
				ForAnalysis:     nonEmptyOr(info.SeriesCategories.ForAnalysis, emptyValueLabel),
				AfterEnrichment: nonEmptyOr(info.SeriesCategories.AfterEnrichment, emptyValueLabel),
			},
			{
				ContentType:     "Фильмы",
				ForAnalysis:     nonEmptyOr(info.MovieCategories.ForAnalysis, emptyValueLabel),
				AfterEnrichment: nonEmptyOr(info.MovieCategories.AfterEnrichment, emptyValueLabel),
			},
			{
				ContentType:     "Аниме",
				ForAnalysis:     nonEmptyOr(info.AnimeCategories.ForAnalysis, emptyValueLabel),
				AfterEnrichment: nonEmptyOr(info.AnimeCategories.AfterEnrichment, emptyValueLabel),
			},
		},
		AnimeStrategy:             formatAnimeStrategy(info.AnimeStrategy),
		AnimeRemuxTag:             nonEmptyOr(info.AnimeRemuxTag, emptyValueLabel),
		RedownloadStrategy:        formatRedownloadStrategy(info.RedownloadStrategy),
		ExternalLookupEnabled:     info.ExternalLookupEnabled,
		ExternalLookupLabel:       "Выключен",
		ExternalLookupTagClass:    lightTagClass,
		HasExternalLookupProvider: info.ExternalLookupEnabled && info.ExternalLookupProvider != "",
		ExternalLookupProvider:    info.ExternalLookupProvider,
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
		data.ConnectionNote = "Показан исход единственной попытки входа при старте; текущая доступность qBittorrent не проверяется при открытии обзора."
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
	if value == "" {
		return fallback
	}
	return value
}
