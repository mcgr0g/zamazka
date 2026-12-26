package mediaparse

import (
	"regexp"
	"strings"
)

// TranslatePattern преобразует маску с пользовательскими плейсхолдерами (%t, %s, %e)
// в валидное и безопасное регулярное выражение Go, изолируя служебные символы Regex.
func TranslatePattern(mask string) string {
	if mask == "" {
		return ""
	}

	// Шаг 1: Маскируем %-плейсхолдеры уникальными токенами (например, CUSTOMTOKEN).
	// Это защищает их от экранирования функцией regexp.QuoteMeta на Шаге 2.
	r := strings.NewReplacer(
		"%s", "CUSTOMTOKENSEASON",
		"%e", "CUSTOMTOKENEPISODE",
		"%y", "CUSTOMTOKENYEAR",
		"%v", "CUSTOMTOKENVERSION",
		"%g", "CUSTOMTOKENGROUP",
		"%t", "CUSTOMTOKENTITLE",
		"%*", "CUSTOMTOKENWILDCARD",
	)
	tokenized := r.Replace(mask)

	// Шаг 2: Экранируем
	escaped := regexp.QuoteMeta(tokenized)
	escaped = strings.ReplaceAll(escaped, `\%`, "%")

	// Шаг 3: Превращаем защищенные токены в Regex-группы захвата.
	// Название (%t) оставляем нежадным (.+?), чтобы оно не поглощало идущие следом индексы.
	// Флаг (?i) в начале гарантирует полную регистронезависимость (S05 == s05).
	regexReplacer := strings.NewReplacer(
		"CUSTOMTOKENSEASON", `(?P<season>\d+)`,
		"CUSTOMTOKENEPISODE", `(?P<episode>\d+)(?:v\d+)?`, // Необязательный суффикс ревизии серии (например, 08v2) не попадает в номер эпизода
		"CUSTOMTOKENYEAR", `(?P<year>\d{4})`,
		"CUSTOMTOKENVERSION", `(?P<version>.+)`,
		"CUSTOMTOKENGROUP", `(?P<group>.+)`,
		"CUSTOMTOKENTITLE", `(?P<title>.+?)`, // Название оставляем нежадным, чтобы не сжирать цифры серий
		"CUSTOMTOKENWILDCARD", `.*`,
	)

	pattern := regexReplacer.Replace(escaped)

	if !strings.HasPrefix(pattern, "(?i)^") {
		pattern = "(?i)^" + pattern
	}
	if !strings.HasSuffix(pattern, "$") {
		pattern += ".*$"
	}

	return pattern
}

// ExtractMetadata сопоставляет входную строку (имя файла или папки) с маской
// и возвращает карту (map) успешно извлеченных именованных групп метаданных.
func ExtractMetadata(input, mask string) (metadata map[string]string, compiledPattern string, success bool) {
	metadata = make(map[string]string)
	compiledPattern = TranslatePattern(mask)

	re, err := regexp.Compile(compiledPattern)
	if err != nil {
		return nil, compiledPattern, false
	}

	match := re.FindStringSubmatch(input)
	if match == nil {
		return metadata, compiledPattern, false
	}

	groupNames := re.SubexpNames()
	for i, name := range groupNames {
		if i > 0 && name != "" && match[i] != "" {
			metadata[name] = strings.TrimSpace(match[i])
		}
	}

	return metadata, compiledPattern, true
}

func coalesce(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
