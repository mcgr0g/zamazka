package mediaparse

import (
	"path"
	"strings"
)

// ParseStrategy описывает одно правило разбора имени фильма из конфигурации.
type ParseStrategy struct {
	Name          string
	HasRootFolder bool
	FolderPattern string
	FilePattern   string
}

// MediaExtensions задаёт списки расширений для классификации файлов раздачи.
type MediaExtensions struct {
	Video     []string
	Audio     []string
	Subtitles []string
}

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
	extensions MediaExtensions
	videoExt   map[string]struct{}
	audioExt   map[string]struct{}
	subExt     map[string]struct{}
}

// NewMovieParser создаёт парсер фильмов на основе чистых стратегий и расширений без зависимости от config.
func NewMovieParser(strategies []ParseStrategy, ext MediaExtensions) *MovieParser {
	copiedStrategies := make([]ParseStrategy, len(strategies))
	copy(copiedStrategies, strategies)

	normExt := MediaExtensions{
		Video:     normalizeExtensionSlice(ext.Video),
		Audio:     normalizeExtensionSlice(ext.Audio),
		Subtitles: normalizeExtensionSlice(ext.Subtitles),
	}

	return &MovieParser{
		strategies: copiedStrategies,
		extensions: normExt,
		videoExt:   toExtensionSet(normExt.Video),
		audioExt:   toExtensionSet(normExt.Audio),
		subExt:     toExtensionSet(normExt.Subtitles),
	}
}

// Strategies возвращает копию настроенных стратегий разбора фильма.
func (p *MovieParser) Strategies() []ParseStrategy {
	out := make([]ParseStrategy, len(p.strategies))
	copy(out, p.strategies)
	return out
}

// Extensions возвращает копию настроенных расширений медиафайлов.
func (p *MovieParser) Extensions() MediaExtensions {
	return MediaExtensions{
		Video:     append([]string(nil), p.extensions.Video...),
		Audio:     append([]string(nil), p.extensions.Audio...),
		Subtitles: append([]string(nil), p.extensions.Subtitles...),
	}
}

// DefaultMoviePattern возвращает паттерн первой настроенной стратегии или безопасный шаблон по умолчанию.
func (p *MovieParser) DefaultMoviePattern() string {
	for _, st := range p.strategies {
		if pat := strings.TrimSpace(st.FilePattern); pat != "" {
			return pat
		}
		if pat := strings.TrimSpace(st.FolderPattern); pat != "" {
			return pat
		}
	}
	return "%t (%y)"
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
	var res MovieFileClassification
	for _, rawPath := range paths {
		ext := normalizedPathExt(rawPath)
		if _, ok := p.videoExt[ext]; ok {
			res.VideoFiles = append(res.VideoFiles, rawPath)
			continue
		}
		if _, ok := p.audioExt[ext]; ok {
			res.AuxiliaryMedia = append(res.AuxiliaryMedia, rawPath)
			continue
		}
		if _, ok := p.subExt[ext]; ok {
			res.AuxiliaryMedia = append(res.AuxiliaryMedia, rawPath)
			continue
		}
		res.NonMediaFiles = append(res.NonMediaFiles, rawPath)
	}
	return res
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
	cleanTitle := sanitizeNameComponent(title)
	if cleanTitle == "" {
		return "", false
	}

	cleanYear := sanitizeNameComponent(year)
	cleanVersion := sanitizeNameComponent(version)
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

	baseNoExt := baseNameWithoutExt(filePath)
	var fileMeta map[string]string
	var fileOK bool
	if filePat != "" {
		fileMeta, _, fileOK = ExtractMetadata(baseNoExt, filePat)
	}

	var folderMeta map[string]string
	var folderOK bool
	if st.HasRootFolder && folderPat != "" {
		if rootFolder, directChild := splitRootFolder(filePath); rootFolder != "" && (fileOK || (filePat == "" && directChild)) {
			folderMeta, _, folderOK = ExtractMetadata(rootFolder, folderPat)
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

func cleanExtractedField(raw string) string {
	replaced := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(raw)
	return strings.Join(strings.Fields(replaced), " ")
}

func splitRootFolder(rawPath string) (root string, directChild bool) {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	slashPath = strings.TrimPrefix(slashPath, "./")
	slashPath = strings.Trim(slashPath, "/")
	parts := strings.Split(slashPath, "/")
	if len(parts) < 2 {
		return "", false
	}
	return parts[0], len(parts) == 2
}

func baseNameWithoutExt(rawPath string) string {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	base := path.Base(slashPath)
	ext := path.Ext(base)
	if ext == "" {
		return base
	}
	return strings.TrimSuffix(base, ext)
}

func normalizedPathExt(rawPath string) string {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	base := path.Base(slashPath)
	return strings.ToLower(path.Ext(base))
}

func normalizeExtensionSlice(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		if norm := normalizeExt(ext); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

func normalizeExt(ext string) string {
	clean := strings.ToLower(strings.TrimSpace(ext))
	if clean == "" {
		return ""
	}
	if !strings.HasPrefix(clean, ".") {
		return "." + clean
	}
	return clean
}

func toExtensionSet(exts []string) map[string]struct{} {
	set := make(map[string]struct{}, len(exts))
	for _, ext := range exts {
		set[ext] = struct{}{}
	}
	return set
}

func sanitizeNameComponent(val string) string {
	replaced := strings.NewReplacer("/", " ", "\\", " ").Replace(val)
	return strings.Join(strings.Fields(replaced), " ")
}
