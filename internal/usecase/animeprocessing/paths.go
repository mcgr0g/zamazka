package animeprocessing

import (
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

const extrasDirName = "extras"

func parseSeasonNumber(seasonCode string) int {
	trimmed := strings.TrimSpace(seasonCode)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "S"), "s")
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 1
	}
	return n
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
	return normalizeTargetPathKey(a) == normalizeTargetPathKey(b)
}

func normalizeTargetPathKey(rawPath string) string {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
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
