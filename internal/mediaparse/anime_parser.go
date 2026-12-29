package mediaparse

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"zamazka/internal/domain"
)

const (
	defaultAnimePattern      = "%* S%s ep.%e%*"
	defaultTrackLanguage     = "ru"
	defaultAnimeTrackGroup   = "Без группы"
	animePosterBaseName      = "poster"
	langCodeEnglish          = "en"
	langCodeJapanese         = "ja"
	langCodeRussian          = "ru"
	seasonEpisodeTokenDigits = 2
)

var (
	posterExtensions = map[string]struct{}{
		".jpg":  {},
		".jpeg": {},
		".png":  {},
		".webp": {},
	}
	fontExtensions = map[string]struct{}{
		".ttf": {},
		".otf": {},
	}
	containerFolderNames = map[string]struct{}{
		"rus sound": {},
		"rus subs":  {},
		"rus sub":   {},
		"rus audio": {},
		"rus voice": {},
		"rus dub":   {},
		"eng sound": {},
		"eng subs":  {},
		"eng sub":   {},
		"eng audio": {},
		"jpn sound": {},
		"jpn subs":  {},
		"audio":     {},
		"sound":     {},
		"sounds":    {},
		"subs":      {},
		"sub":       {},
		"subtitles": {},
		"subtitle":  {},
		"voice":     {},
		"voices":    {},
		"dub":       {},
		"dubs":      {},
		"tracks":    {},
		"озвучка":   {},
		"субтитры":  {},
		"звук":      {},
	}
	serviceSuffixTokens = map[string]struct{}{
		"ru":       {},
		"rus":      {},
		"russian":  {},
		"en":       {},
		"eng":      {},
		"english":  {},
		"ja":       {},
		"jp":       {},
		"jpn":      {},
		"jap":      {},
		"japanese": {},
		"sub":      {},
		"subs":     {},
		"dub":      {},
		"sound":    {},
		"audio":    {},
		"voice":    {},
		"raw":      {},
		"480p":     {},
		"720p":     {},
		"1080p":    {},
		"2160p":    {},
		"4k":       {},
		"bdremux":  {},
		"bdrip":    {},
		"webrip":   {},
		"web-dl":   {},
		"webdl":    {},
		"hdtv":     {},
		"dvdrip":   {},
		"x264":     {},
		"x265":     {},
		"h264":     {},
		"h265":     {},
		"hevc":     {},
		"avc":      {},
		"10bit":    {},
		"8bit":     {},
		"aac":      {},
		"ac3":      {},
		"dts":      {},
		"flac":     {},
		"opus":     {},
		"mp3":      {},
		"mka":      {},
		"ass":      {},
		"srt":      {},
		"vtt":      {},
		"mkv":      {},
		"mp4":      {},
	}
	seasonEpisodeSuffixRe = regexp.MustCompile(`(?i)^s\d+(?:e\d+)?$|^e\d+$|^ep\.?\d+$`)
)

// AnimeExtrasRules задаёт настраиваемые перечни каталогов и маркеров бонусных материалов extra.
type AnimeExtrasRules struct {
	Directories []string
	Markers     []string
}

// AnimeClassification содержит итог первичной классификации файлов сложной аниме-раздачи.
type AnimeClassification struct {
	VideoFiles    []string
	AudioFiles    []string
	SubtitleFiles []string
	ExtraVideos   []string
	ExtraTracks   []string
	PosterFile    string
	FontFiles     []string
	NonMediaFiles []string
}

// AnimeMediaMatch хранит метаданные одного распознанного видеофайла или внешней дорожки аниме.
type AnimeMediaMatch struct {
	Path       string
	Title      string
	Season     string
	SeasonNum  int
	HasSeason  bool
	Episode    string
	EpisodeNum int
	GroupName  string
	Language   string
}

// AnimeParseOutcome представляет итог разбора файлов аниме активной стратегией или ручным паттерном.
type AnimeParseOutcome struct {
	MatchedStrategyName string
	MatchedPattern      string
	MissingEpisodeToken bool
	MatchedVideos       []AnimeMediaMatch
	MatchedAudio        []AnimeMediaMatch
	MatchedSubtitles    []AnimeMediaMatch
	UnrecognizedMedia   []string
}

// AnimeParser выполняет классификацию аниме-раздачи, разбор по стратегиям и форматирование имён Jellyfin.
type AnimeParser struct {
	strategies    []ParseStrategy
	classifier    mediaClassifier
	extras        AnimeExtrasRules
	extrasMatcher animeExtrasMatcher
}

type animeExtrasMatcher struct {
	extraDirSet map[string]struct{}
	markerRegex []*regexp.Regexp
}

func newAnimeExtrasMatcher(rules AnimeExtrasRules) (animeExtrasMatcher, AnimeExtrasRules) {
	normExtras := normalizeExtrasRules(rules)
	extraDirSet := make(map[string]struct{}, len(normExtras.Directories))
	for _, dir := range normExtras.Directories {
		extraDirSet[dir] = struct{}{}
	}
	return animeExtrasMatcher{
		extraDirSet: extraDirSet,
		markerRegex: compileMarkerRegexes(normExtras.Markers),
	}, normExtras
}

func (m *animeExtrasMatcher) isExtraDirSegment(seg string) bool {
	if len(m.extraDirSet) == 0 {
		return false
	}
	cleaned := strings.ToLower(strings.TrimSpace(stripOuterBrackets(seg)))
	_, ok := m.extraDirSet[cleaned]
	return ok
}

func (m *animeExtrasMatcher) isExplicitBonus(rawPath, commonRoot string) bool {
	if len(m.extraDirSet) > 0 {
		for _, dir := range splitRelativeDirs(rawPath, commonRoot) {
			if _, ok := m.extraDirSet[strings.ToLower(strings.TrimSpace(dir))]; ok {
				return true
			}
		}
	}

	if len(m.markerRegex) > 0 {
		baseNoExt := baseNameWithoutExt(rawPath)
		for _, re := range m.markerRegex {
			if re.MatchString(baseNoExt) {
				return true
			}
		}
	}
	return false
}

// DefaultAnimeExtrasRules возвращает встроенный набор каталогов и маркеров бонусов аниме.
func DefaultAnimeExtrasRules() AnimeExtrasRules {
	return AnimeExtrasRules{
		Directories: []string{
			"extra", "extras", "bonus", "bonuses", "special", "specials", "sp",
			"ncop", "nced", "creditless",
		},
		Markers: []string{
			"ncop", "nced", "nc avant", "nc b-part", "creditless", "textless",
			"clean op", "clean ed", "clean opening", "clean ending",
		},
	}
}

// NewAnimeParser создаёт парсер сложного аниме на основе чистых стратегий, расширений и правил бонусов.
func NewAnimeParser(strategies []ParseStrategy, ext MediaExtensions, extras AnimeExtrasRules) *AnimeParser {
	extrasMatcher, normExtras := newAnimeExtrasMatcher(extras)

	return &AnimeParser{
		strategies:    copyStrategies(strategies),
		classifier:    newMediaClassifier(ext),
		extras:        normExtras,
		extrasMatcher: extrasMatcher,
	}
}

// ExtrasRules возвращает копию активных правил определения бонусов extra.
func (p *AnimeParser) ExtrasRules() AnimeExtrasRules {
	return AnimeExtrasRules{
		Directories: append([]string(nil), p.extras.Directories...),
		Markers:     append([]string(nil), p.extras.Markers...),
	}
}

// DefaultAnimePattern возвращает паттерн первой настроенной стратегии или безопасный шаблон по умолчанию.
func (p *AnimeParser) DefaultAnimePattern() string {
	return defaultPattern(p.strategies, defaultAnimePattern)
}

// Strategies возвращает копию настроенных стратегий разбора аниме.
func (p *AnimeParser) Strategies() []ParseStrategy {
	return copyStrategies(p.strategies)
}

// Extensions возвращает копию настроенных расширений медиафайлов.
func (p *AnimeParser) Extensions() MediaExtensions {
	return p.classifier.extensionsCopy()
}

// SupportedAnimePlaceholders возвращает список поддерживаемых плейсхолдеров для паттерна аниме.
func SupportedAnimePlaceholders() []PlaceholderDoc {
	return []PlaceholderDoc{
		{Token: "%t", Description: "Название аниме"},
		{Token: "%s", Description: "Номер сезона"},
		{Token: "%e", Description: "Номер серии (обязателен для разбора)"},
		{Token: "%g", Description: "Аниме-группа"},
		{Token: "%v", Description: "Версия или качество (опционально)"},
		{Token: "%*", Description: "Прочий текст"},
	}
}

// ClassifyAnimeFiles классифицирует файлы аниме-раздачи на видео, внешние дорожки, бонусы extra, постер, шрифты и немедийные файлы.
func (p *AnimeParser) ClassifyAnimeFiles(paths []string) AnimeClassification {
	var res AnimeClassification
	commonRoot := detectCommonRootFolder(paths)

	var posterCandidates []string
	var pendingNonMedia []string
	for _, rawPath := range paths {
		ext := normalizedPathExt(rawPath)
		switch {
		case p.hasExtension(p.classifier.videoExt, ext):
			if p.isExplicitBonus(rawPath, commonRoot) {
				res.ExtraVideos = append(res.ExtraVideos, rawPath)
			} else {
				res.VideoFiles = append(res.VideoFiles, rawPath)
			}
		case p.hasExtension(p.classifier.audioExt, ext):
			if p.isExplicitBonus(rawPath, commonRoot) {
				res.ExtraTracks = append(res.ExtraTracks, rawPath)
			} else {
				res.AudioFiles = append(res.AudioFiles, rawPath)
			}
		case p.hasExtension(p.classifier.subExt, ext):
			if p.isExplicitBonus(rawPath, commonRoot) {
				res.ExtraTracks = append(res.ExtraTracks, rawPath)
			} else {
				res.SubtitleFiles = append(res.SubtitleFiles, rawPath)
			}
		case p.hasExtension(fontExtensions, ext):
			res.FontFiles = append(res.FontFiles, rawPath)
		default:
			if isPosterCandidate(rawPath, ext) {
				posterCandidates = append(posterCandidates, rawPath)
			}
			pendingNonMedia = append(pendingNonMedia, rawPath)
		}
	}

	if len(posterCandidates) > 0 {
		sorted := append([]string(nil), posterCandidates...)
		sort.Strings(sorted)
		res.PosterFile = sorted[0]
	}
	for _, rawPath := range pendingNonMedia {
		if rawPath == res.PosterFile && res.PosterFile != "" {
			continue
		}
		res.NonMediaFiles = append(res.NonMediaFiles, rawPath)
	}
	sort.Strings(res.FontFiles)

	return res
}

// ParseAnimeWithStrategies перебирает стратегии аниме по приоритету и разбирает видео и дорожки строго первой совпавшей стратегией.
//
//nolint:gocritic // hugeParam: контракт публичного метода парсера принимает классификацию по значению
func (p *AnimeParser) ParseAnimeWithStrategies(classified AnimeClassification, torrentName string) AnimeParseOutcome {
	allRegular := collectRegularMediaPaths(&classified)
	if len(allRegular) == 0 {
		return AnimeParseOutcome{}
	}

	commonRoot := detectCommonRootFolder(collectAnimeClassifiedPaths(&classified))
	rootFolder := commonRoot
	if rootFolder == "" {
		rootFolder = strings.TrimSpace(torrentName)
	}

	for _, st := range p.strategies {
		outcome, matchedAnyVideo := evaluateAnimeStrategy(&classified, commonRoot, rootFolder, st)
		if matchedAnyVideo {
			return outcome
		}
	}

	return AnimeParseOutcome{
		UnrecognizedMedia: allRegular,
	}
}

// ParseAnimeWithPattern разбирает видео и внешние дорожки строго по заданному вручную паттерну.
//
//nolint:gocritic // hugeParam: контракт публичного метода парсера принимает классификацию по значению
func (*AnimeParser) ParseAnimeWithPattern(classified AnimeClassification, torrentName, pattern string) AnimeParseOutcome {
	_ = torrentName
	allRegular := collectRegularMediaPaths(&classified)
	trimmed := strings.TrimSpace(pattern)
	if len(allRegular) == 0 || trimmed == "" {
		return AnimeParseOutcome{
			UnrecognizedMedia: allRegular,
		}
	}

	if !strings.Contains(trimmed, "%e") {
		return AnimeParseOutcome{
			MissingEpisodeToken: true,
			UnrecognizedMedia:   allRegular,
		}
	}

	commonRoot := detectCommonRootFolder(collectAnimeClassifiedPaths(&classified))
	var outcome AnimeParseOutcome
	parseAnimeMediaLists(&outcome, &classified, commonRoot, trimmed, nil)
	if len(outcome.MatchedVideos) > 0 {
		outcome.MatchedPattern = trimmed
	}
	return outcome
}

// FormatAnimeEpisodeBaseName формирует общую основу целевого имени Jellyfin `{Title} - SXXEXX`.
func FormatAnimeEpisodeBaseName(title, season, episode string) (string, bool) {
	cleanTitle := domain.SanitizePathComponent(title)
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

	return fmt.Sprintf("%s - S%02dE%02d", cleanTitle, seasonNum, episodeNum), true
}

// FormatAnimeRemuxTargetName формирует целевое имя монолитного MKV-контейнера Jellyfin `{Title} - SXXEXX.mkv`.
func FormatAnimeRemuxTargetName(title, season, episode string) (string, bool) {
	base, ok := FormatAnimeEpisodeBaseName(title, season, episode)
	if !ok {
		return "", false
	}
	return base + ".mkv", true
}

// FormatAnimeTrackTargetName формирует целевое имя внешней дорожки для стратегии flat_rename `{Title} - SXXEXX.{lang}.{Group}{ext}`.
func FormatAnimeTrackTargetName(title, season, episode, lang, group, ext string) (string, bool) {
	base, ok := FormatAnimeEpisodeBaseName(title, season, episode)
	if !ok {
		return "", false
	}

	cleanLang := strings.ToLower(domain.SanitizePathComponent(lang))
	if cleanLang == "" {
		cleanLang = defaultTrackLanguage
	}

	cleanGroup := domain.SanitizePathComponent(group)
	if cleanGroup == "" {
		cleanGroup = defaultAnimeTrackGroup
	}

	cleanExt := normalizeExt(ext)
	return fmt.Sprintf("%s.%s.%s%s", base, cleanLang, cleanGroup, cleanExt), true
}

func (p *AnimeParser) isExtraDirSegment(seg string) bool {
	return p.extrasMatcher.isExtraDirSegment(seg)
}

// DetectAnimeCommonRoot возвращает общий корневой каталог раздачи по классифицированным путям.
func DetectAnimeCommonRoot(classified *AnimeClassification) string {
	if classified == nil {
		return ""
	}
	return detectCommonRootFolder(collectAnimeClassifiedPaths(classified))
}

// ClassifyExtraTrack определяет тип дорожки (аудио или субтитры) и имя аниме-группы
// для бонусного файла из ExtraTracks (или пустую группу, если привязка к группе не найдена).
func (p *AnimeParser) ClassifyExtraTrack(rawPath, commonRoot string) (kind domain.AnimeTrackKind, group string) {
	ext := normalizedPathExt(rawPath)
	switch {
	case p.hasExtension(p.classifier.audioExt, ext):
		kind = domain.AnimeTrackKindAudio
	case p.hasExtension(p.classifier.subExt, ext):
		kind = domain.AnimeTrackKindSubtitles
	default:
		return "", ""
	}

	relDirs := splitRelativeDirs(rawPath, commonRoot)
	if dirGroup := extractGroupFromDirs(relDirs, p.isExtraDirSegment); dirGroup != "" {
		return kind, dirGroup
	}
	if suffix := extractGroupFromSuffix(baseNameWithoutExt(rawPath)); suffix != "" {
		return kind, suffix
	}
	return kind, ""
}

func (*AnimeParser) hasExtension(set map[string]struct{}, ext string) bool {
	_, ok := set[ext]
	return ok
}

func (p *AnimeParser) isExplicitBonus(rawPath, commonRoot string) bool {
	return p.extrasMatcher.isExplicitBonus(rawPath, commonRoot)
}

func isPosterCandidate(rawPath, ext string) bool {
	if _, ok := posterExtensions[ext]; !ok {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(baseNameWithoutExt(rawPath)), animePosterBaseName)
}

func evaluateAnimeStrategy(classified *AnimeClassification, commonRoot, rootFolder string, st ParseStrategy) (AnimeParseOutcome, bool) {
	filePat := strings.TrimSpace(st.FilePattern)
	folderPat := strings.TrimSpace(st.FolderPattern)

	activePattern := filePat
	if activePattern == "" {
		activePattern = folderPat
	}
	if activePattern == "" {
		return AnimeParseOutcome{}, false
	}

	var folderMeta map[string]string
	if folderPat != "" {
		if rootFolder == "" {
			return AnimeParseOutcome{}, false
		}
		meta, _, ok := ExtractMetadata(rootFolder, folderPat)
		if !ok {
			return AnimeParseOutcome{}, false
		}
		folderMeta = meta
	}

	outcome := AnimeParseOutcome{
		MatchedStrategyName: st.Name,
		MatchedPattern:      activePattern,
	}

	parseAnimeVideoList(&outcome, classified.VideoFiles, filePat, folderMeta)
	if len(outcome.MatchedVideos) == 0 {
		return AnimeParseOutcome{}, false
	}

	parseAnimeTrackList(&outcome.MatchedAudio, &outcome.UnrecognizedMedia, classified.AudioFiles, commonRoot, filePat, folderMeta)
	parseAnimeTrackList(&outcome.MatchedSubtitles, &outcome.UnrecognizedMedia, classified.SubtitleFiles, commonRoot, filePat, folderMeta)

	return outcome, true
}

func parseAnimeMediaLists(outcome *AnimeParseOutcome, classified *AnimeClassification, commonRoot, filePat string, folderMeta map[string]string) {
	parseAnimeVideoList(outcome, classified.VideoFiles, filePat, folderMeta)
	parseAnimeTrackList(&outcome.MatchedAudio, &outcome.UnrecognizedMedia, classified.AudioFiles, commonRoot, filePat, folderMeta)
	parseAnimeTrackList(&outcome.MatchedSubtitles, &outcome.UnrecognizedMedia, classified.SubtitleFiles, commonRoot, filePat, folderMeta)
}

func parseAnimeVideoList(outcome *AnimeParseOutcome, videoFiles []string, filePat string, folderMeta map[string]string) {
	for _, vf := range videoFiles {
		match, valid := matchAnimeFile(vf, filePat, folderMeta)
		if !valid {
			outcome.UnrecognizedMedia = append(outcome.UnrecognizedMedia, vf)
			continue
		}
		outcome.MatchedVideos = append(outcome.MatchedVideos, match)
	}
}

func parseAnimeTrackList(matched *[]AnimeMediaMatch, unrecognized *[]string, files []string, commonRoot, filePat string, folderMeta map[string]string) {
	for _, tf := range files {
		match, valid := matchAnimeFile(tf, filePat, folderMeta)
		if !valid {
			*unrecognized = append(*unrecognized, tf)
			continue
		}
		match.GroupName, match.Language = extractAnimeTrackGroupAndLanguage(tf, commonRoot, match.GroupName)
		*matched = append(*matched, match)
	}
}

func matchAnimeFile(filePath, filePat string, folderMeta map[string]string) (AnimeMediaMatch, bool) {
	var fileMeta map[string]string
	if filePat != "" {
		meta, _, ok := ExtractMetadata(baseNameWithExt(filePath), filePat)
		if !ok {
			return AnimeMediaMatch{}, false
		}
		fileMeta = meta
	}

	rawEpisode := strings.TrimSpace(coalesce(fileMeta["episode"], folderMeta["episode"]))
	episodeNum, ok := parseNonNegativeInt(rawEpisode)
	if !ok {
		return AnimeMediaMatch{}, false
	}

	rawTitle := coalesce(fileMeta["title"], folderMeta["title"])
	rawSeason := strings.TrimSpace(coalesce(fileMeta["season"], folderMeta["season"]))
	rawGroup := strings.TrimSpace(coalesce(fileMeta["group"], folderMeta["group"]))

	match := AnimeMediaMatch{
		Path:       filePath,
		Title:      cleanExtractedField(rawTitle),
		Episode:    rawEpisode,
		EpisodeNum: episodeNum,
		GroupName:  stripOuterBrackets(rawGroup),
	}

	if seasonNum, hasSeason := parseNonNegativeInt(rawSeason); hasSeason {
		match.Season = rawSeason
		match.SeasonNum = seasonNum
		match.HasSeason = true
	}

	return match, true
}

func extractAnimeTrackGroupAndLanguage(filePath, commonRoot, capturedGroup string) (group, lang string) {
	relDirs := splitRelativeDirs(filePath, commonRoot)
	lang = detectTrackLanguage(relDirs, baseNameWithoutExt(filePath))

	if cleanGroup := stripOuterBrackets(capturedGroup); cleanGroup != "" {
		return cleanGroup, lang
	}

	if dirGroup := extractGroupFromDirs(relDirs, nil); dirGroup != "" {
		return dirGroup, lang
	}

	if suffix := extractGroupFromSuffix(baseNameWithoutExt(filePath)); suffix != "" {
		return suffix, lang
	}

	return defaultAnimeTrackGroup, lang
}

func extractGroupFromDirs(relDirs []string, skipSegment func(string) bool) string {
	for i := len(relDirs) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(relDirs[i])
		if seg == "" || isContainerFolder(seg) {
			continue
		}
		if skipSegment != nil && skipSegment(seg) {
			continue
		}
		if clean := stripOuterBrackets(seg); clean != "" {
			return clean
		}
	}
	return ""
}

func detectTrackLanguage(relDirs []string, baseNoExt string) string {
	// Сначала проверяем явный языковой маркер в контейнерных папках (RUS Subs, ENG Subs, JPN Sound),
	// чтобы теги источника видео (например, JPN BDRip) в имени файла не перебивали язык дорожки.
	for i := len(relDirs) - 1; i >= 0; i-- {
		if !isContainerFolder(relDirs[i]) {
			continue
		}
		for _, tok := range splitLanguageTokens(relDirs[i]) {
			if lang, ok := matchLanguageToken(tok); ok {
				return lang
			}
		}
	}

	// Затем проверяем токены суффиксов имени файла справа налево, затем остальные подкаталоги.
	fileTokens := splitLanguageTokens(baseNoExt)
	for i := len(fileTokens) - 1; i >= 0; i-- {
		if lang, ok := matchLanguageToken(fileTokens[i]); ok {
			return lang
		}
	}

	for i := len(relDirs) - 1; i >= 0; i-- {
		for _, tok := range splitLanguageTokens(relDirs[i]) {
			if lang, ok := matchLanguageToken(tok); ok {
				return lang
			}
		}
	}

	return defaultTrackLanguage
}

func matchLanguageToken(tok string) (string, bool) {
	switch tok {
	case "ru", "rus", "russian":
		return langCodeRussian, true
	case "en", "eng", "english":
		return langCodeEnglish, true
	case "ja", "jp", "jpn", "jap", "japanese":
		return langCodeJapanese, true
	default:
		return "", false
	}
}

func splitLanguageTokens(raw string) []string {
	return strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func isContainerFolder(segment string) bool {
	cleaned := strings.ToLower(strings.TrimSpace(stripOuterBrackets(segment)))
	_, ok := containerFolderNames[cleaned]
	return ok
}

func extractGroupFromSuffix(baseNoExt string) string {
	parts := strings.Split(baseNoExt, ".")
	if len(parts) < seasonEpisodeTokenDigits {
		return ""
	}
	for i := len(parts) - 1; i >= 1; i-- {
		candidate := strings.TrimSpace(stripOuterBrackets(parts[i]))
		if candidate == "" || isServiceSuffix(candidate) {
			continue
		}
		return candidate
	}
	return ""
}

func isServiceSuffix(token string) bool {
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower == "" {
		return true
	}
	if _, ok := serviceSuffixTokens[lower]; ok {
		return true
	}
	if _, isNum := parseNonNegativeInt(lower); isNum {
		return true
	}
	return seasonEpisodeSuffixRe.MatchString(lower)
}

func stripOuterBrackets(raw string) string {
	s := strings.TrimSpace(raw)
	for len(s) >= seasonEpisodeTokenDigits {
		switch {
		case strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && !strings.Contains(s[1:len(s)-1], "]"):
			s = strings.TrimSpace(s[1 : len(s)-1])
		case strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") && !strings.Contains(s[1:len(s)-1], ")"):
			s = strings.TrimSpace(s[1 : len(s)-1])
		default:
			return s
		}
	}
	return s
}

func splitRelativeDirs(rawPath, commonRoot string) []string {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	slashPath = strings.TrimPrefix(slashPath, "./")
	slashPath = strings.Trim(slashPath, "/")
	parts := strings.Split(slashPath, "/")
	if len(parts) <= 1 {
		return nil
	}
	dirs := parts[:len(parts)-1]
	if commonRoot != "" && len(dirs) > 0 && dirs[0] == commonRoot {
		dirs = dirs[1:]
	}
	return dirs
}

func collectAnimeClassifiedPaths(classified *AnimeClassification) []string {
	total := len(classified.VideoFiles) +
		len(classified.AudioFiles) +
		len(classified.SubtitleFiles) +
		len(classified.ExtraVideos) +
		len(classified.ExtraTracks) +
		len(classified.FontFiles) +
		len(classified.NonMediaFiles)
	if classified.PosterFile != "" {
		total++
	}
	paths := make([]string, 0, total)
	paths = append(paths, classified.VideoFiles...)
	paths = append(paths, classified.AudioFiles...)
	paths = append(paths, classified.SubtitleFiles...)
	paths = append(paths, classified.ExtraVideos...)
	paths = append(paths, classified.ExtraTracks...)
	if classified.PosterFile != "" {
		paths = append(paths, classified.PosterFile)
	}
	paths = append(paths, classified.FontFiles...)
	paths = append(paths, classified.NonMediaFiles...)
	return paths
}

func collectRegularMediaPaths(classified *AnimeClassification) []string {
	paths := make([]string, 0, len(classified.VideoFiles)+len(classified.AudioFiles)+len(classified.SubtitleFiles))
	paths = append(paths, classified.VideoFiles...)
	paths = append(paths, classified.AudioFiles...)
	paths = append(paths, classified.SubtitleFiles...)
	return paths
}

func normalizeExtrasRules(rules AnimeExtrasRules) AnimeExtrasRules {
	return AnimeExtrasRules{
		Directories: normalizeUniqueLowerSlice(rules.Directories),
		Markers:     normalizeUniqueLowerSlice(rules.Markers),
	}
}

func normalizeUniqueLowerSlice(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		norm := strings.ToLower(strings.TrimSpace(item))
		if norm == "" {
			continue
		}
		if _, exists := seen[norm]; exists {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func compileMarkerRegexes(markers []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(markers))
	for _, marker := range markers {
		tokens := strings.FieldsFunc(marker, func(r rune) bool {
			return unicode.IsSpace(r) || r == '.' || r == '_' || r == '-'
		})
		if len(tokens) == 0 {
			continue
		}
		quoted := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			quoted = append(quoted, regexp.QuoteMeta(tok))
		}
		body := strings.Join(quoted, `[ ._-]+`)
		lastToken := tokens[len(tokens)-1]
		lastRunes := []rune(lastToken)
		rightBoundary := `(?:$|[^\p{L}\p{N}])`
		if len(lastRunes) > 0 && unicode.IsLetter(lastRunes[len(lastRunes)-1]) {
			rightBoundary = `(?:$|[^\p{L}\p{N}]|[0-9])`
		}
		expr := `(?i)(?:^|[^\p{L}\p{N}])` + body + rightBoundary
		if re, err := regexp.Compile(expr); err == nil {
			out = append(out, re)
		}
	}
	return out
}
