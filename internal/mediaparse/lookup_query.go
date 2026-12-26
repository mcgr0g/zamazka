package mediaparse

import (
	"strings"

	"zamazka/internal/domain"
)

// FilterPrimaryVideoPaths возвращает только основные видеофайлы в исходном порядке,
// исключая аудио, субтитры, шрифты, постеры, немедийные файлы и, если extras != nil,
// бонусные видео extra по тем же правилам каталогов и маркеров, что и AnimeParser.
func FilterPrimaryVideoPaths(paths []string, ext MediaExtensions, extras *AnimeExtrasRules) []string {
	if len(paths) == 0 {
		return nil
	}

	classifier := newMediaClassifier(ext)
	videoFiles := classifier.classify(paths).VideoFiles
	if len(videoFiles) == 0 {
		return nil
	}
	if extras == nil {
		return videoFiles
	}

	matcher, _ := newAnimeExtrasMatcher(*extras)
	commonRoot := detectCommonRootFolder(paths)

	var primary []string
	for _, rawPath := range videoFiles {
		if matcher.isExplicitBonus(rawPath, commonRoot) {
			continue
		}
		primary = append(primary, rawPath)
	}
	return primary
}

// BuildExternalLookupQuery формирует поисковый запрос для внешнего подбора названия
// по выбранному источнику: полю названия, имени папки или пересечению имён основных видеофайлов.
func BuildExternalLookupQuery(source domain.ExternalLookupSource, titleField, folderName string, primaryVideoPaths []string) string {
	switch source {
	case domain.ExternalLookupSourceTitleField:
		return strings.Join(strings.Fields(strings.TrimSpace(titleField)), " ")
	case domain.ExternalLookupSourceFolder:
		name := strings.TrimSpace(folderName)
		if name == "" {
			name = detectCommonRootFolder(primaryVideoPaths)
		}
		if name == "" {
			return ""
		}
		return cleanExtractedField(name)
	case domain.ExternalLookupSourceFiles:
		return buildFilesLookupQuery(primaryVideoPaths)
	default:
		return ""
	}
}

func buildFilesLookupQuery(primaryVideoPaths []string) string {
	if len(primaryVideoPaths) == 0 {
		return ""
	}

	fileTokens := make([][]string, 0, len(primaryVideoPaths))
	tokenCounts := make(map[string]int)

	for _, rawPath := range primaryVideoPaths {
		cleaned := cleanExtractedField(baseNameWithoutExt(rawPath))
		fields := strings.Fields(cleaned)
		if len(fields) == 0 {
			continue
		}

		unique := dedupeTokensCaseInsensitive(fields)
		fileTokens = append(fileTokens, unique)
		for _, tok := range unique {
			tokenCounts[strings.ToLower(tok)]++
		}
	}

	n := len(fileTokens)
	if n == 0 {
		return ""
	}
	if n == 1 {
		return strings.Join(fileTokens[0], " ")
	}

	first := fileTokens[0]
	if strict := collectTokensMeetingThreshold(first, tokenCounts, n); len(strict) > 0 {
		return strings.Join(strict, " ")
	}

	if n >= 3 {
		threshold := (n + 1) / 2
		if majority := collectTokensMeetingThreshold(first, tokenCounts, threshold); len(majority) > 0 {
			return strings.Join(majority, " ")
		}
	}

	return ""
}

func dedupeTokensCaseInsensitive(tokens []string) []string {
	seen := make(map[string]struct{}, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		lower := strings.ToLower(tok)
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		out = append(out, tok)
	}
	return out
}

func collectTokensMeetingThreshold(tokens []string, counts map[string]int, threshold int) []string {
	var out []string
	for _, tok := range tokens {
		if counts[strings.ToLower(tok)] >= threshold {
			out = append(out, tok)
		}
	}
	return out
}
