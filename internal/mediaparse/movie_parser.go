package mediaparse

import (
	"strings"

	"zamazka/internal/domain"
)

// MovieFileClassification содержит результат разделения файлов раздачи по типам.
type MovieFileClassification struct {
	VideoFiles     []string
	AuxiliaryMedia []string
	NonMediaFiles  []string
}

// MovieVideoMatch хранит метаданные одного распознанного видеофайла фильма.
type MovieVideoMatch struct {
	Path    string
	Title   string
	Year    string
	Version string
}

// MovieParseOutcome представляет итог разбора видеофайлов фильма по стратегии или ручному паттерну.
type MovieParseOutcome struct {
	MatchedStrategyName string
	MatchedPattern      string
	MatchedVideos       []MovieVideoMatch
	UnrecognizedVideos  []string
}

// MoviePlaceholderDoc описывает поддерживаемый плейсхолдер паттерна для справки в интерфейсе.
type MoviePlaceholderDoc struct {
	Token       string
	Description string
}

// MovieParser выполняет классификацию файлов фильма, разбор по стратегиям и форматирование имени Jellyfin.
type MovieParser struct {
	strategies []ParseStrategy
	classifier mediaClassifier
}

// NewMovieParser создаёт парсер фильмов на основе чистых стратегий и расширений без зависимости от config.
func NewMovieParser(strategies []ParseStrategy, ext MediaExtensions) *MovieParser {
	return &MovieParser{
		strategies: copyStrategies(strategies),
		classifier: newMediaClassifier(ext),
	}
}

// Strategies возвращает копию настроенных стратегий разбора фильма.
func (p *MovieParser) Strategies() []ParseStrategy {
	return copyStrategies(p.strategies)
}

// Extensions возвращает копию настроенных расширений медиафайлов.
func (p *MovieParser) Extensions() MediaExtensions {
	return p.classifier.extensionsCopy()
}

// DefaultMoviePattern возвращает паттерн первой настроенной стратегии или безопасный шаблон по умолчанию.
func (p *MovieParser) DefaultMoviePattern() string {
	return defaultPattern(p.strategies, "%t (%y)")
}

// SupportedMoviePlaceholders возвращает список поддерживаемых плейсхолдеров для паттерна фильма.
func SupportedMoviePlaceholders() []MoviePlaceholderDoc {
	return []MoviePlaceholderDoc{
		{Token: "%t", Description: "Название фильма"},
		{Token: "%y", Description: "Год выхода (4 цифры)"},
		{Token: "%v", Description: "Версия или издание (например, Director's Cut, 1080p)"},
		{Token: "%*", Description: "Произвольный текст (качество, релиз-группа и прочее)"},
	}
}

// ClassifyMovieFiles разделяет пути раздачи на видеофайлы, вспомогательные медиа и игнорируемые немедийные файлы.
func (p *MovieParser) ClassifyMovieFiles(paths []string) MovieFileClassification {
	classified := p.classifier.classify(paths)
	return MovieFileClassification(classified)
}

// ParseMovieWithStrategies проверяет стратегии в порядке приоритета и применяет первую совпавшую ко всем видеофайлам.
func (p *MovieParser) ParseMovieWithStrategies(videoFiles []string) MovieParseOutcome {
	if len(videoFiles) == 0 {
		return MovieParseOutcome{}
	}

	for _, st := range p.strategies {
		outcome, matchedAny := evaluateStrategy(videoFiles, st)
		if matchedAny {
			return outcome
		}
	}

	return MovieParseOutcome{
		UnrecognizedVideos: append([]string(nil), videoFiles...),
	}
}

// ParseMovieWithPattern разбирает все видеофайлы по заданному вручную паттерну.
func (*MovieParser) ParseMovieWithPattern(videoFiles []string, pattern string) MovieParseOutcome {
	trimmed := strings.TrimSpace(pattern)
	if len(videoFiles) == 0 || trimmed == "" {
		return MovieParseOutcome{
			UnrecognizedVideos: append([]string(nil), videoFiles...),
		}
	}

	var outcome MovieParseOutcome
	for _, vf := range videoFiles {
		baseNoExt := baseNameWithoutExt(vf)
		meta, _, ok := ExtractMetadata(baseNoExt, trimmed)
		if !ok {
			outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
			continue
		}
		outcome.MatchedVideos = append(outcome.MatchedVideos, MovieVideoMatch{
			Path:    vf,
			Title:   cleanExtractedField(meta["title"]),
			Year:    strings.TrimSpace(meta["year"]),
			Version: cleanExtractedField(meta["version"]),
		})
	}
	if len(outcome.MatchedVideos) > 0 {
		outcome.MatchedPattern = trimmed
	}
	return outcome
}

// FormatMovieTargetName формирует имя итогового файла фильма в фиксированной конвенции Jellyfin.
func FormatMovieTargetName(title, year, version, ext string) (string, bool) {
	cleanTitle := domain.SanitizePathComponent(title)
	if cleanTitle == "" {
		return "", false
	}

	cleanYear := domain.SanitizePathComponent(year)
	cleanVersion := domain.SanitizePathComponent(version)
	cleanExt := normalizeExt(ext)

	var b strings.Builder
	b.WriteString(cleanTitle)
	if cleanYear != "" {
		b.WriteString(" (")
		b.WriteString(cleanYear)
		b.WriteString(")")
	}
	if cleanVersion != "" {
		b.WriteString(" - ")
		b.WriteString(cleanVersion)
	}
	b.WriteString(cleanExt)
	return b.String(), true
}

func evaluateStrategy(videoFiles []string, st ParseStrategy) (MovieParseOutcome, bool) {
	activePattern := strings.TrimSpace(st.FilePattern)
	if activePattern == "" {
		activePattern = strings.TrimSpace(st.FolderPattern)
	}
	if activePattern == "" {
		return MovieParseOutcome{}, false
	}

	outcome := MovieParseOutcome{
		MatchedStrategyName: st.Name,
		MatchedPattern:      activePattern,
	}

	for _, vf := range videoFiles {
		match, ok := matchVideoWithStrategy(vf, st)
		if !ok {
			outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
			continue
		}
		outcome.MatchedVideos = append(outcome.MatchedVideos, match)
	}

	return outcome, len(outcome.MatchedVideos) > 0
}

func matchVideoWithStrategy(filePath string, st ParseStrategy) (MovieVideoMatch, bool) {
	filePat := strings.TrimSpace(st.FilePattern)
	folderPat := strings.TrimSpace(st.FolderPattern)

	var folderMeta map[string]string
	var folderOK bool
	if st.HasRootFolder {
		rootFolder, directChild := splitRootFolder(filePath)
		if rootFolder == "" {
			return MovieVideoMatch{}, false
		}
		if folderPat != "" {
			if filePat == "" && !directChild {
				return MovieVideoMatch{}, false
			}
			folderMeta, _, folderOK = ExtractMetadata(rootFolder, folderPat)
			if !folderOK {
				return MovieVideoMatch{}, false
			}
		}
	}

	var fileMeta map[string]string
	var fileOK bool
	if filePat != "" {
		baseNoExt := baseNameWithoutExt(filePath)
		fileMeta, _, fileOK = ExtractMetadata(baseNoExt, filePat)
		if !fileOK {
			return MovieVideoMatch{}, false
		}
	}

	if !fileOK && !folderOK {
		return MovieVideoMatch{}, false
	}

	title := coalesce(fileMeta["title"], folderMeta["title"])
	year := coalesce(fileMeta["year"], folderMeta["year"])
	version := coalesce(fileMeta["version"], folderMeta["version"])

	return MovieVideoMatch{
		Path:    filePath,
		Title:   cleanExtractedField(title),
		Year:    strings.TrimSpace(year),
		Version: cleanExtractedField(version),
	}, true
}
