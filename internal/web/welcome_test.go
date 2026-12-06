package web

import (
	"bytes"
	"strings"
	"testing"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/environment"
)

func renderTestWelcome(t *testing.T, basePrefix string, info *environment.Info) string {
	t.Helper()
	page, err := newWelcomePage()
	if err != nil {
		t.Fatalf("newWelcomePage: %v", err)
	}
	var buf bytes.Buffer
	if err := page.render(&buf, basePrefix, info); err != nil {
		t.Fatalf("render welcome page: %v", err)
	}
	return buf.String()
}

func sampleWelcomeInfo() environment.Info {
	return environment.Info{
		Version:              "v1.4.2",
		QBittorrentAddress:   "http://127.0.0.1:8080/qb",
		QBittorrentTLSIgnore: false,
		SeriesCategories: environment.CategoryPair{
			ForAnalysis:     "tv-pending",
			AfterEnrichment: "tv-enriched",
		},
		MovieCategories: environment.CategoryPair{
			ForAnalysis:     "movies-pending",
			AfterEnrichment: "movies-enriched",
		},
		AnimeCategories: environment.CategoryPair{
			ForAnalysis:     "anime-pending",
			AfterEnrichment: "anime-enriched",
		},
		AnimeStrategy:    domain.StrategyFlatRename,
		AnimeTargetDir:   "/media/anime-ready",
		ConnectionStatus: environment.ConnectionConnected,
	}
}

func TestWelcomeTemplateRendersAllSettingsAndReadOnlyMarkers(t *testing.T) {
	info := sampleWelcomeInfo()
	html := renderTestWelcome(t, "/zamazka", &info)

	for _, want := range []string{
		`href="/zamazka/static/bulma.min.css"`,
		"v1.4.2",
		"http://127.0.0.1:8080/qb",
		"Игнорировать ошибки проверки сертификата qBittorrent",
		"Нет",
		"подтверждён при запуске",
		"Для анализа",
		"После обогащения",
		"Сериалы",
		"tv-pending",
		"tv-enriched",
		"Фильмы",
		"movies-pending",
		"movies-enriched",
		"Аниме",
		"anime-pending",
		"anime-enriched",
		"flat-rename",
		"/media/anime-ready",
		"Целевой каталог предназначен для результатов работы стратегий с переупаковкой.",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in rendered HTML:\n%s", want, html)
		}
	}

	for _, forbidden := range []string{
		"<form",
		"<input",
		"<textarea",
		"<select",
		"<button",
		"<script",
		"https://",
		"идея на будущее",
		"запись доступна",
		"сохранение доступно",
		"запись возможна",
	} {
		if strings.Contains(strings.ToLower(html), strings.ToLower(forbidden)) {
			t.Fatalf("unexpected forbidden markup or claim %q in HTML:\n%s", forbidden, html)
		}
	}
}

func TestWelcomeTemplateTLSRemuxEmptyCategoryAndRootPrefix(t *testing.T) {
	info := sampleWelcomeInfo()
	info.QBittorrentTLSIgnore = true
	info.AnimeStrategy = domain.StrategyRemux
	info.AnimeTargetDir = "/srv/anime-remux"
	info.MovieCategories.AfterEnrichment = ""

	html := renderTestWelcome(t, "", &info)

	for _, want := range []string{
		`href="/static/bulma.min.css"`,
		"Да",
		"переупаковка (remux)",
		"/srv/anime-remux",
		"Целевой каталог предназначен для результатов работы стратегий с переупаковкой.",
		emptyValueLabel,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in rendered HTML:\n%s", want, html)
		}
	}
	if strings.Count(html, "movies-pending") != 1 {
		t.Fatalf("empty AfterEnrichment category must not copy ForAnalysis category:\n%s", html)
	}
}

func TestWelcomeTemplateConnectionStatesAndConfigWriteFailure(t *testing.T) {
	t.Run("failed connection shows reason and keeps settings", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionFailed
		info.ConnectionFailure = "qBittorrent network connection failed"

		html := renderTestWelcome(t, "/", &info)
		for _, want := range []string{
			"не выполнен",
			"qBittorrent network connection failed",
			"http://127.0.0.1:8080/qb",
			"tv-pending",
		} {
			if !strings.Contains(html, want) {
				t.Fatalf("expected %q on failed connection:\n%s", want, html)
			}
		}
		if strings.Contains(html, "подтверждён при запуске") {
			t.Fatal("failed connection must not show confirmed login")
		}
	})

	t.Run("unknown connection never claims success", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConnectionStatus = environment.ConnectionUnknown

		html := renderTestWelcome(t, "/", &info)
		if !strings.Contains(html, "исход неизвестен") {
			t.Fatalf("expected unknown connection status in HTML:\n%s", html)
		}
		if strings.Contains(html, "подтверждён") || strings.Contains(html, "is-success") {
			t.Fatalf("unknown connection must not show confirmed login:\n%s", html)
		}
	})

	t.Run("config write failure shows separate warning", func(t *testing.T) {
		info := sampleWelcomeInfo()
		info.ConfigWriteFailure = "config directory is read-only"

		html := renderTestWelcome(t, "/", &info)
		for _, want := range []string{
			"Предупреждение о записи конфигурации:",
			"config directory is read-only",
		} {
			if !strings.Contains(html, want) {
				t.Fatalf("expected %q on config write failure:\n%s", want, html)
			}
		}
	})
}

func TestWelcomeTemplateEscapesUntrustedStrings(t *testing.T) {
	xss := `<script>alert("xss")</script>`
	escaped := `&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt;`

	info := sampleWelcomeInfo()
	info.Version = xss
	info.QBittorrentAddress = xss
	info.SeriesCategories.ForAnalysis = xss
	info.AnimeTargetDir = xss
	info.ConnectionStatus = environment.ConnectionFailed
	info.ConnectionFailure = xss
	info.ConfigWriteFailure = xss

	html := renderTestWelcome(t, "/", &info)
	if strings.Contains(html, xss) {
		t.Fatalf("unescaped script payload found in HTML:\n%s", html)
	}
	if strings.Count(html, escaped) != 6 {
		t.Fatalf("expected 6 escaped occurrences, got %d in HTML:\n%s", strings.Count(html, escaped), html)
	}
}
