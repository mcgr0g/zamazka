package animeprocessing

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

const (
	extrasDirName  = "extras"
	maxSymlinkHops = 40
	windowsOS      = "windows"
)

func parseSeasonNumber(seasonCode string) int {
	trimmed := strings.TrimSpace(seasonCode)
	trimmed = strings.TrimPrefix(strings.TrimPrefix(trimmed, "S"), "s")
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 1
	}
	return n
}

func validateDistinctTargetDir(sourceDir, categorySavePath, targetDir string) error {
	srcTrimmed := strings.TrimSpace(sourceDir)
	if srcTrimmed == "" {
		return domain.ErrAnimeProcSourcePathMissing
	}
	catTrimmed := strings.TrimSpace(categorySavePath)
	if catTrimmed == "" {
		return domain.ErrAnimeProcTargetCategoryNotSet
	}
	dstTrimmed := strings.TrimSpace(targetDir)
	if dstTrimmed == "" {
		return domain.ErrAnimeProcTargetCategoryNotSet
	}

	srcResolved, err := resolvePathForOverlapCheck(srcTrimmed)
	if err != nil {
		return err
	}
	catResolved, err := resolvePathForOverlapCheck(catTrimmed)
	if err != nil {
		return err
	}
	dstResolved, err := resolvePathForOverlapCheck(dstTrimmed)
	if err != nil {
		return err
	}

	caseInsensitive := isCaseInsensitiveOS()
	if pathsOverlap(srcResolved, catResolved, caseInsensitive) {
		return fmt.Errorf(
			"%w: target category directory %q overlaps source directory %q",
			domain.ErrAnimeProcTargetOverlapsSource,
			filepath.Clean(catTrimmed),
			filepath.Clean(srcTrimmed),
		)
	}
	if pathsOverlap(srcResolved, dstResolved, caseInsensitive) {
		return fmt.Errorf(
			"%w: target directory %q overlaps source directory %q",
			domain.ErrAnimeProcTargetOverlapsSource,
			filepath.Clean(dstTrimmed),
			filepath.Clean(srcTrimmed),
		)
	}
	return nil
}

func resolvePathForOverlapCheck(rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", trimmed, err)
	}
	resolved, err := evalSymlinksWithMissingSuffix(absPath)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks for %q: %w", absPath, err)
	}
	return filepath.Clean(resolved), nil
}

func evalSymlinksWithMissingSuffix(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var missing []string
	hops := 0

	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}

		next, isSymlink, linkErr := followDanglingSymlink(cur)
		if linkErr != nil {
			return "", linkErr
		}
		if isSymlink {
			hops++
			if hops > maxSymlinkHops {
				return "", fmt.Errorf("too many symbolic links resolving %q", absPath)
			}
			cur = next
			continue
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

func followDanglingSymlink(cur string) (next string, isSymlink bool, err error) {
	info, lerr := os.Lstat(cur)
	if lerr != nil || info.Mode()&os.ModeSymlink == 0 {
		return "", false, nil
	}
	linkTarget, rerr := os.Readlink(cur)
	if rerr != nil {
		return "", true, rerr
	}
	if filepath.IsAbs(linkTarget) {
		return filepath.Clean(linkTarget), true, nil
	}
	parentDir := filepath.Dir(cur)
	if parentReal, perr := filepath.EvalSymlinks(parentDir); perr == nil {
		parentDir = parentReal
	}
	return filepath.Clean(filepath.Join(parentDir, linkTarget)), true, nil
}

func isCaseInsensitiveOS() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == windowsOS
}

func foldPathCase(p string, caseInsensitive bool) string {
	if caseInsensitive {
		return strings.ToLower(p)
	}
	return p
}

func pathsOverlap(a, b string, caseInsensitive bool) bool {
	left := foldPathCase(filepath.Clean(a), caseInsensitive)
	right := foldPathCase(filepath.Clean(b), caseInsensitive)
	return isSameOrSubdir(left, right) || isSameOrSubdir(right, left)
}

func isSameOrSubdir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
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
	if isCaseInsensitiveOS() {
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
