package domain

import "strings"

// MatchingRemuxTags возвращает уникальные фактические имена тегов из tags (после TrimSpace),
// которые совпадают с target без учёта регистра. Сохраняет исходный регистр из qBittorrent
// и стабильный порядок появления, чтобы removeTags снимал фактические теги, включая дубликаты.
func MatchingRemuxTags(tags []string, target string) []string {
	trimmedTarget := strings.TrimSpace(target)
	if trimmedTarget == "" || len(tags) == 0 {
		return nil
	}

	var matched []string
	var seen map[string]struct{}
	for _, raw := range tags {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !strings.EqualFold(trimmed, trimmedTarget) {
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{})
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		matched = append(matched, trimmed)
	}
	return matched
}

// HasRemuxTag сообщает, присутствует ли в tags служебный тег target без учёта регистра.
func HasRemuxTag(tags []string, target string) bool {
	return len(MatchingRemuxTags(tags, target)) > 0
}
