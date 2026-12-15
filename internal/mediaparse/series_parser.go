package mediaparse

import (
	"fmt"
	"strconv"
	"strings"
)

// SeriesVideoMatch хранит метаданные одного распознанного видеофайла сериала.
type SeriesVideoMatch struct {
	Path       string
	Title      string
	Season     string
	SeasonNum  int
	HasSeason  bool
	Episode    string
	EpisodeNum int
}

// SeriesParseOutcome представляет итог разбора видеофайлов сериала по стратегии или ручному паттерну.
type SeriesParseOutcome struct {
	MatchedStrategyName string
	MatchedPattern      string
	MissingEpisodeToken bool
	MatchedVideos       []SeriesVideoMatch
	UnrecognizedVideos  []string
}

// SeriesParser выполняет классификацию файлов сериала, разбор по стратегиям и форматирование имени Jellyfin.
type SeriesParser struct {
	strategies []ParseStrategy
	classifier mediaClassifier
}

// NewSeriesParser создаёт парсер сериалов на основе чистых стратегий и расширений без зависимости от config.
func NewSeriesParser(strategies []ParseStrategy, ext MediaExtensions) *SeriesParser {
	return &SeriesParser{
		strategies: copyStrategies(strategies),
		classifier: newMediaClassifier(ext),
	}
}

// Strategies возвращает копию настроенных стратегий разбора сериала.
func (p *SeriesParser) Strategies() []ParseStrategy {
	return copyStrategies(p.strategies)
}

// Extensions возвращает копию настроенных расширений медиафайлов.
func (p *SeriesParser) Extensions() MediaExtensions {
	return p.classifier.extensionsCopy()
}

// DefaultSeriesPattern возвращает паттерн первой настроенной стратегии или безопасный шаблон по умолчанию.
func (p *SeriesParser) DefaultSeriesPattern() string {
	return defaultPattern(p.strategies, "%t.S%sE%e.%*")
}

// SupportedSeriesPlaceholders возвращает список поддерживаемых плейсхолдеров для паттерна сериала.
func SupportedSeriesPlaceholders() []PlaceholderDoc {
	return []PlaceholderDoc{
		{Token: "%t", Description: "Название сериала"},
		{Token: "%s", Description: "Номер сезона"},
		{Token: "%e", Description: "Номер серии (обязателен для разбора)"},
		{Token: "%v", Description: "Версия или качество (опционально)"},
		{Token: "%*", Description: "Прочий текст"},
	}
}

// ClassifyFiles разделяет пути раздачи на видеофайлы, вспомогательные медиа и игнорируемые немедийные файлы.
func (p *SeriesParser) ClassifyFiles(paths []string) FileClassification {
	return p.classifier.classify(paths)
}

// ParseSeriesWithStrategies проверяет стратегии сериала по приоритету и применяет первую совпавшую ко всем видеофайлам.
func (p *SeriesParser) ParseSeriesWithStrategies(videoFiles []string) SeriesParseOutcome {
	if len(videoFiles) == 0 {
		return SeriesParseOutcome{}
	}

	commonRoot := detectCommonRootFolder(videoFiles)
	for _, st := range p.strategies {
		outcome, matchedAny := evaluateSeriesStrategy(videoFiles, commonRoot, st)
		if matchedAny {
			return outcome
		}
	}

	return SeriesParseOutcome{
		UnrecognizedVideos: append([]string(nil), videoFiles...),
	}
}

// ParseSeriesWithPattern разбирает все видеофайлы сериала по заданному вручную паттерну.
func (*SeriesParser) ParseSeriesWithPattern(videoFiles []string, pattern string) SeriesParseOutcome {
	trimmed := strings.TrimSpace(pattern)
	if len(videoFiles) == 0 || trimmed == "" {
		return SeriesParseOutcome{
			UnrecognizedVideos: append([]string(nil), videoFiles...),
		}
	}

	if !strings.Contains(trimmed, "%e") {
		return SeriesParseOutcome{
			MissingEpisodeToken: true,
			UnrecognizedVideos:  append([]string(nil), videoFiles...),
		}
	}

	var outcome SeriesParseOutcome
	for _, vf := range videoFiles {
		meta, _, ok := ExtractMetadata(baseNameWithExt(vf), trimmed)
		if !ok {
			outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
			continue
		}

		match, valid := buildSeriesVideoMatch(vf, meta, nil)
		if !valid {
			outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
			continue
		}
		outcome.MatchedVideos = append(outcome.MatchedVideos, match)
	}

	if len(outcome.MatchedVideos) > 0 {
		outcome.MatchedPattern = trimmed
	}
	return outcome
}

// FormatSeriesTargetName формирует имя итогового файла эпизода в фиксированной конвенции Jellyfin.
func FormatSeriesTargetName(title, season, episode, ext string) (string, bool) {
	cleanTitle := sanitizeNameComponent(title)
	if cleanTitle == "" {
		return "", false
	}

	seasonNum, ok := parseNonNegativeInt(season)
	if !ok {
		return "", false
	}

	episodeNum, ok := parseNonNegativeInt(episode)
	if !ok {
		return "", false
	}

	cleanExt := normalizeExt(ext)
	return fmt.Sprintf("%s - S%02dE%02d%s", cleanTitle, seasonNum, episodeNum, cleanExt), true
}

func evaluateSeriesStrategy(videoFiles []string, commonRoot string, st ParseStrategy) (SeriesParseOutcome, bool) {
	filePat := strings.TrimSpace(st.FilePattern)
	folderPat := strings.TrimSpace(st.FolderPattern)

	activePattern := filePat
	if activePattern == "" {
		activePattern = folderPat
	}
	if activePattern == "" {
		return SeriesParseOutcome{}, false
	}

	var folderMeta map[string]string
	if st.HasRootFolder {
		if commonRoot == "" {
			return SeriesParseOutcome{}, false
		}
		if folderPat != "" {
			meta, _, ok := ExtractMetadata(commonRoot, folderPat)
			if !ok {
				return SeriesParseOutcome{}, false
			}
			folderMeta = meta
		}
	}

	outcome := SeriesParseOutcome{
		MatchedStrategyName: st.Name,
		MatchedPattern:      activePattern,
	}

	for _, vf := range videoFiles {
		var fileMeta map[string]string
		if filePat != "" {
			meta, _, ok := ExtractMetadata(baseNameWithExt(vf), filePat)
			if !ok {
				outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
				continue
			}
			fileMeta = meta
		}

		match, valid := buildSeriesVideoMatch(vf, fileMeta, folderMeta)
		if !valid {
			outcome.UnrecognizedVideos = append(outcome.UnrecognizedVideos, vf)
			continue
		}
		outcome.MatchedVideos = append(outcome.MatchedVideos, match)
	}

	return outcome, len(outcome.MatchedVideos) > 0
}

func buildSeriesVideoMatch(filePath string, fileMeta, folderMeta map[string]string) (SeriesVideoMatch, bool) {
	rawEpisode := strings.TrimSpace(coalesce(fileMeta["episode"], folderMeta["episode"]))
	episodeNum, ok := parseNonNegativeInt(rawEpisode)
	if !ok {
		return SeriesVideoMatch{}, false
	}

	rawTitle := coalesce(fileMeta["title"], folderMeta["title"])
	rawSeason := strings.TrimSpace(coalesce(fileMeta["season"], folderMeta["season"]))

	match := SeriesVideoMatch{
		Path:       filePath,
		Title:      cleanExtractedField(rawTitle),
		Episode:    rawEpisode,
		EpisodeNum: episodeNum,
	}

	if seasonNum, hasSeason := parseNonNegativeInt(rawSeason); hasSeason {
		match.Season = rawSeason
		match.SeasonNum = seasonNum
		match.HasSeason = true
	}

	return match, true
}

func parseNonNegativeInt(raw string) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
