package animeprocessing

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"zamazka/internal/domain"
)

const extrasDirName = "extras"

// sanitizePathComponent очищает имя каталога или файла от запрещённых и управляющих символов.
func sanitizePathComponent(raw string) string {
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

func parseSeasonDigits(seasonCode string) (int, bool) {
	trimmed := strings.TrimSpace(seasonCode)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "S"), "s")
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func parseSeasonNumber(seasonCode string) int {
	if n, ok := parseSeasonDigits(seasonCode); ok {
		return n
	}
	return 1
}

func seasonFolderName(seasonCode string) string {
	if n, ok := parseSeasonDigits(seasonCode); ok {
		return fmt.Sprintf("Season %02d", n)
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(seasonCode), "S"), "s")
	if clean := sanitizePathComponent(trimmed); clean != "" {
		return "Season " + clean
	}
	return "Season 01"
}

func buildRemuxTargetDir(categorySavePath, title, seasonCode string) (string, error) {
	cleanBase := strings.TrimSpace(categorySavePath)
	if cleanBase == "" {
		return "", domain.ErrAnimeProcTargetCategoryNotSet
	}
	cleanTitle := sanitizePathComponent(title)
	if cleanTitle == "" {
		return "", errors.New("anime title is invalid")
	}
	return filepath.Join(filepath.Clean(cleanBase), cleanTitle, seasonFolderName(seasonCode)), nil
}

func validateDistinctTargetDir(sourceDir, targetDir string) error {
	srcTrimmed := strings.TrimSpace(sourceDir)
	if srcTrimmed == "" {
		return domain.ErrAnimeProcSourcePathMissing
	}
	dstTrimmed := strings.TrimSpace(targetDir)
	if dstTrimmed == "" {
		return domain.ErrAnimeProcTargetCategoryNotSet
	}

	src := filepath.Clean(srcTrimmed)
	dst := filepath.Clean(dstTrimmed)
	rel, err := filepath.Rel(src, dst)
	if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
		return fmt.Errorf("%w: target directory %q overlaps source directory %q", domain.ErrAnimeProcTargetOverlapsSource, dst, src)
	}
	return nil
}

func computeCommonRoot(paths []string) string {
	var commonRoot string
	for _, raw := range paths {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			continue
		}
		parts := strings.Split(clean, "/")
		if len(parts) < 2 || parts[0] == "" {
			return ""
		}
		if commonRoot == "" {
			commonRoot = parts[0]
			continue
		}
		if parts[0] != commonRoot {
			return ""
		}
	}
	return commonRoot
}

func normalizeSlashPath(raw string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
}

func normalizedSourceExt(rawPath string) string {
	return strings.ToLower(path.Ext(normalizeSlashPath(rawPath)))
}

func joinRelPath(parts ...string) string {
	nonEmpty := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	return path.Join(nonEmpty...)
}

func pathsEqual(a, b string) bool {
	return filepath.Clean(strings.TrimSpace(a)) == filepath.Clean(strings.TrimSpace(b))
}

func resolvePlanSourcePath(sourceDir, rawPath string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	if filepath.IsAbs(trimmed) || strings.TrimSpace(sourceDir) == "" {
		return filepath.Clean(trimmed)
	}
	return filepath.Join(filepath.Clean(strings.TrimSpace(sourceDir)), filepath.FromSlash(normalizeSlashPath(trimmed)))
}
