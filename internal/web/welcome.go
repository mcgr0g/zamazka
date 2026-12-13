package web

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strconv"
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

// NewWelcomeHandler builds a read-only HTTP handler serving the welcome overview
// and embedded Bulma stylesheet under basePath. It validates basePath and parses
// the HTML template before any listener is opened.
//
//nolint:gocritic // hugeParam: design contract passes environment.Info value snapshot once at startup
func NewWelcomeHandler(basePath string, info environment.Info) (http.Handler, error) {
	return NewWelcomeHandlerWithLogger(basePath, info, slog.Default())
}

// NewWelcomeHandlerWithLogger builds a read-only HTTP handler like NewWelcomeHandler
// while routing template render errors to log.
//
//nolint:gocritic // hugeParam: design contract passes environment.Info value snapshot once at startup
func NewWelcomeHandlerWithLogger(basePath string, info environment.Info, log *slog.Logger) (http.Handler, error) {
	page, err := newWelcomePage()
	if err != nil {
		return nil, err
	}
	return newWelcomeHandler(basePath, &info, page, log)
}

func newWelcomeHandler(basePath string, info *environment.Info, page *welcomePage, log *slog.Logger) (http.Handler, error) {
	prefix, err := normalizeBasePath(basePath)
	if err != nil {
		return nil, fmt.Errorf("invalid web base path: %w", err)
	}
	if page == nil {
		return nil, errors.New("welcome page renderer is required")
	}
	if log == nil {
		log = slog.Default()
	}

	overviewInfo := *info
	mux := http.NewServeMux()

	handleOverview := func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		if errRender := page.render(&buf, prefix, &overviewInfo); errRender != nil {
			log.Error("failed to render welcome overview", "err", errRender)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(buf.Bytes())
		}
	}

	handleCSS := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.Itoa(len(bulmaCSS)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(bulmaCSS)
		}
	}

	overviewPath := prefix + "/{$}"
	cssPath := prefix + staticBulmaSuffix
	mux.HandleFunc("GET "+overviewPath, handleOverview)
	mux.HandleFunc("HEAD "+overviewPath, handleOverview)
	mux.HandleFunc("GET "+cssPath, handleCSS)
	mux.HandleFunc("HEAD "+cssPath, handleCSS)

	if prefix != "" {
		handleRedirect := func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, prefix+"/", http.StatusFound)
		}
		mux.HandleFunc("GET "+prefix, handleRedirect)
		mux.HandleFunc("HEAD "+prefix, handleRedirect)
	}

	return mux, nil
}

func normalizeBasePath(raw string) (string, error) {
	if raw == "" || raw == "/" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "/") {
		return "", errors.New("non-empty base path must start with '/'")
	}
	for i := range len(raw) {
		ch := raw[i]
		if ch <= ' ' || ch == 0x7f {
			return "", errors.New("base path must not contain whitespace or control characters")
		}
		switch ch {
		case '\\', '%', '?', '#', ';':
			return "", fmt.Errorf("base path contains disallowed character %q", ch)
		}
	}

	trimmed := strings.TrimSuffix(raw, "/")
	if trimmed == "" {
		return "", errors.New("base path contains empty segment")
	}
	for seg := range strings.SplitSeq(trimmed[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("base path contains invalid segment %q", seg)
		}
	}
	return trimmed, nil
}

type welcomePage struct {
	tmpl *template.Template
}

type welcomeCategoryRow struct {
	ContentType     string
	ForAnalysis     string
	AfterEnrichment string
}

type welcomeViewData struct {
	StylesheetURL             string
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

func newWelcomePage() (*welcomePage, error) {
	tmpl, err := template.New("welcome.html").Parse(welcomeTemplateSource)
	if err != nil {
		return nil, fmt.Errorf("parse welcome template: %w", err)
	}
	return &welcomePage{tmpl: tmpl}, nil
}

func (p *welcomePage) render(w io.Writer, basePrefix string, info *environment.Info) error {
	data := buildWelcomeViewData(basePrefix, info)
	return p.tmpl.Execute(w, data)
}

func buildWelcomeViewData(basePrefix string, info *environment.Info) welcomeViewData {
	prefix := strings.TrimRight(basePrefix, "/")
	data := welcomeViewData{
		StylesheetURL:         prefix + staticBulmaSuffix,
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
		ExternalLookupTagClass:    "is-light",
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
		data.TLSIgnoreTagClass = "is-warning is-light"
	}

	switch info.ConnectionStatus {
	case environment.ConnectionConnected:
		data.ConnectionLabel = "подтверждён при запуске"
		data.ConnectionBannerClass = "is-success is-light"
		data.ConnectionNote = "Показан исход единственной попытки входа при старте; текущая доступность qBittorrent не проверяется при открытии обзора."
	case environment.ConnectionFailed:
		data.ConnectionLabel = "не выполнен"
		data.ConnectionBannerClass = "is-danger is-light"
		data.HasConnectionFailure = true
		data.ConnectionFailure = nonEmptyOr(info.ConnectionFailure, "Причина не указана")
		data.ConnectionNote = "Действующие настройки доступны для проверки несмотря на ошибку подключения."
	default:
		data.ConnectionLabel = "исход неизвестен"
		data.ConnectionBannerClass = "is-light"
		data.ConnectionNote = "Результат начального входа отсутствует; наличие настроек не означает установленного подключения."
	}

	return data
}

func formatAnimeStrategy(strategy domain.AnimeStrategy) string {
	switch strategy {
	case domain.StrategyFlatRename:
		return "flat-rename"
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
