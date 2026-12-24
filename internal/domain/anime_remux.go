package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	// EpisodeFingerprintVersion задаёт версию контракта отпечатка сборки одного эпизода аниме.
	EpisodeFingerprintVersion = "anime-episode-fp/v2"

	iso6392CodeLength   = 3
	isoLangRussian      = "rus"
	isoLangEnglish      = "eng"
	isoLangJapanese     = "jpn"
	isoLangUndetermined = "und"
	mkvFileExtension    = ".mkv"
)

// NormalizeRemuxTrackLanguage преобразует языковую метку дорожки к фактическому ISO 639-2 коду для mkvmerge.
func NormalizeRemuxTrackLanguage(lang string) string {
	clean := strings.ToLower(strings.TrimSpace(lang))
	switch clean {
	case "ru", isoLangRussian, "russian":
		return isoLangRussian
	case "en", isoLangEnglish, "english":
		return isoLangEnglish
	case "ja", "jp", isoLangJapanese, "jap", "japanese":
		return isoLangJapanese
	}
	if len(clean) == iso6392CodeLength && isLowerASCIIAlpha(clean) {
		return clean
	}
	return isoLangUndetermined
}

func isLowerASCIIAlpha(s string) bool {
	for i := range len(s) {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

// BuildEpisodeFingerprint вычисляет детерминированный SHA-256 отпечаток сборки одного эпизода аниме
// по итоговому имени, каноническому пути видеофайла, упорядоченным дорожкам (в порядке передачи в mkvmerge)
// с учётом типа, пути, фактической языковой метки и группы, а также отсортированным путям шрифтов.
func BuildEpisodeFingerprint(
	targetName, videoPath string,
	tracks []AnimeEpisodeTrackPlan,
	fontPaths []string,
) string {
	normalizedFonts := make([]string, 0, len(fontPaths))
	for _, rawFont := range fontPaths {
		norm := NormalizeSnapshotPath(rawFont)
		if norm != "" {
			normalizedFonts = append(normalizedFonts, norm)
		}
	}
	sort.Strings(normalizedFonts)

	h := sha256.New()
	writeSnapshotLengthPrefixed(h, EpisodeFingerprintVersion)
	writeSnapshotLengthPrefixed(h, strings.TrimSpace(targetName))
	writeSnapshotLengthPrefixed(h, NormalizeSnapshotPath(videoPath))

	writeSnapshotLengthCount(h, len(tracks))
	for i := range tracks {
		tr := &tracks[i]
		writeSnapshotLengthPrefixed(h, strings.TrimSpace(string(tr.Kind)))
		writeSnapshotLengthPrefixed(h, NormalizeSnapshotPath(tr.SourcePath))
		writeSnapshotLengthPrefixed(h, NormalizeRemuxTrackLanguage(tr.Language))
		writeSnapshotLengthPrefixed(h, strings.TrimSpace(tr.Group))
	}

	writeSnapshotLengthCount(h, len(normalizedFonts))
	for _, fontPath := range normalizedFonts {
		writeSnapshotLengthPrefixed(h, fontPath)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// SanitizeAnimePathComponent очищает имя каталога или файла аниме от запрещённых и управляющих символов.
func SanitizeAnimePathComponent(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case unicode.IsControl(r), strings.ContainsRune(`/\:*?"<>|`, r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}

	collapsed := strings.Join(strings.Fields(b.String()), " ")
	trimmed := strings.TrimRight(collapsed, ". ")
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return ""
	}
	return trimmed
}

func parseAnimeSeasonDigits(seasonCode string) (int, bool) {
	trimmed := strings.TrimSpace(seasonCode)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "S"), "s")
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// AnimeSeasonFolderName формирует имя каталога сезона Jellyfin (например, "Season 01").
func AnimeSeasonFolderName(seasonCode string) string {
	if n, ok := parseAnimeSeasonDigits(seasonCode); ok {
		return fmt.Sprintf("Season %02d", n)
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(seasonCode), "S"), "s")
	if clean := SanitizeAnimePathComponent(trimmed); clean != "" {
		return "Season " + clean
	}
	return "Season 01"
}

// BuildAnimeRemuxTargetDir строит расчётный каталог сезона переупаковки по пути категории, названию и коду сезона.
func BuildAnimeRemuxTargetDir(categorySavePath, title, seasonCode string) (string, error) {
	cleanBase := strings.TrimSpace(categorySavePath)
	if cleanBase == "" {
		return "", ErrAnimeProcTargetCategoryNotSet
	}
	cleanTitle := SanitizeAnimePathComponent(title)
	if cleanTitle == "" {
		return "", errors.New("anime title is invalid")
	}
	return filepath.Join(filepath.Clean(cleanBase), cleanTitle, AnimeSeasonFolderName(seasonCode)), nil
}

// ResolveAnimeRemuxEpisodeTargetName возвращает нормализованное имя итогового MKV-файла эпизода.
func ResolveAnimeRemuxEpisodeTargetName(ep *AnimeEpisodePlan) (string, error) {
	if ep == nil {
		return "", errors.New("episode plan is required")
	}
	name := strings.TrimSpace(ep.RemuxTargetName)
	if name == "" && strings.TrimSpace(ep.BaseTargetName) != "" {
		name = strings.TrimSpace(ep.BaseTargetName) + mkvFileExtension
	}
	if name == "" {
		return "", fmt.Errorf("episode %d remux target filename is required", ep.EpisodeNumber)
	}
	clean := SanitizeAnimePathComponent(filepath.Base(name))
	if clean == "" {
		return "", fmt.Errorf("episode %d remux target filename %q is invalid", ep.EpisodeNumber, name)
	}
	if !strings.EqualFold(filepath.Ext(clean), mkvFileExtension) {
		clean += mkvFileExtension
	}
	return clean, nil
}

// BuildAnimeRemuxEpisodeTargetPath строит полный расчётный путь готового MKV-файла эпизода в целевой категории.
func BuildAnimeRemuxEpisodeTargetPath(categorySavePath, title, seasonCode string, ep *AnimeEpisodePlan) (string, error) {
	targetDir, err := BuildAnimeRemuxTargetDir(categorySavePath, title, seasonCode)
	if err != nil {
		return "", err
	}
	targetName, err := ResolveAnimeRemuxEpisodeTargetName(ep)
	if err != nil {
		return "", err
	}
	return filepath.Join(targetDir, targetName), nil
}
