package mediaparse

import (
	"fmt"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
)

// ParsedMetadata — единая структура результата, которую возвращает парсер.
type ParsedMetadata struct {
	Title   string
	Season  string
	Episode string
	Year    string
	Version string
	Group   string
}

// UniversalParser инкапсулирует массив стратегий конкретного типа контента.
type UniversalParser struct {
	strategies []config.Strategy
}

// Parse последовательно перебирает массив стратегий конкретного типа контента сверху вниз.
// Возвращает метаданные первой стратегии, которая успешно сматчила и папку, и файл.
func (p *UniversalParser) Parse(torrentName string, files []string) (*ParsedMetadata, error) {
	for _, strategy := range p.strategies {
		if result, ok := matchStrategy(strategy, torrentName, files); ok {
			return result, nil
		}
	}
	return nil, fmt.Errorf("name_parser: no matching strategy found")
}

// Структура, которую ожидает Use Case и main.go
type Engine struct {
	cfg *config.Config
}

// Фабричный метод NewEngine
func NewEngine(cfg *config.Config) *Engine {
	return &Engine{cfg: cfg}
}

// GetParser возвращает UniversalParser, заряженный специфичным для домена пулом стратегий
// (сериалы, кино или аниме), на основе переданной доменной категории DownloadCategory.
func (e *Engine) GetParser(category domain.DownloadCategory) (*UniversalParser, error) {
	switch category {
	case domain.CategoryKino:
		return &UniversalParser{strategies: e.cfg.Kino.Strategies}, nil
	case domain.CategorySerial:
		return &UniversalParser{strategies: e.cfg.Serial.Strategies}, nil
	case domain.CategoryAnime:
		return &UniversalParser{strategies: e.cfg.Anime.Strategies}, nil
	default:
		return nil, fmt.Errorf("mediaparse: unsupported torrent category")
	}
}

// matchStrategy применяет folder_pattern и file_pattern стратегии к именам.
func matchStrategy(strategy config.Strategy, torrentName string, files []string) (*ParsedMetadata, bool) {
	var folderMeta map[string]string

	if folderPat := strings.TrimSpace(strategy.FolderPattern); folderPat != "" {
		if torrentName == "" {
			return nil, false
		}
		var ok bool
		folderMeta, _, ok = ExtractMetadata(torrentName, folderPat)
		if !ok {
			return nil, false
		}
	}

	for _, file := range files {
		fileMeta, _, ok := ExtractMetadata(file, strategy.FilePattern)
		if !ok {
			continue
		}

		// СборкаTitle с очисткой точек
		rawTitle := coalesce(fileMeta["title"], folderMeta["title"])
		cleanTitle := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(rawTitle)
		cleanTitle = strings.Join(strings.Fields(cleanTitle), " ")

		// Сборка Version с очисткой точек
		rawVersion := coalesce(fileMeta["version"], folderMeta["version"])
		cleanVersion := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(rawVersion)
		cleanVersion = strings.Join(strings.Fields(cleanVersion), " ")

		return &ParsedMetadata{
			Title:   cleanTitle,
			Season:  coalesce(fileMeta["season"], folderMeta["season"]),
			Episode: coalesce(fileMeta["episode"], folderMeta["episode"]),
			Year:    coalesce(fileMeta["year"], folderMeta["year"]),
			Version: cleanVersion, // ИСПРАВЛЕНО: Очищенная версия без точек
			Group:   coalesce(fileMeta["group"], folderMeta["group"]),
		}, true
	}

	return nil, false
}

func coalesce(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}

// Strategies возвращает срез стратегий, инкапсулированных в данном парсере.
func (p *UniversalParser) Strategies() []config.Strategy {
	return p.strategies
}
