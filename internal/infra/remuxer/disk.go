package remuxer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

type diskSpaceStats struct {
	availBytes uint64
	totalFiles uint64
	freeFiles  uint64
}

// DiskChecker проверяет наличие свободного места и индексных дескрипторов на томе назначения.
// Пассивно удовлетворяет интерфейсу animeprocessing.DiskSpaceChecker.
type DiskChecker struct {
	statFn func(path string) (diskSpaceStats, error)
}

// NewDiskChecker создаёт платформенный проверщик свободного места и индексных дескрипторов.
func NewDiskChecker() *DiskChecker {
	return &DiskChecker{
		statFn: statVolumeSpace,
	}
}

// CheckTargetSpace проверяет достаточность свободных байт и индексных дескрипторов
// для targetDir или его ближайшего существующего каталога-предка.
func (d *DiskChecker) CheckTargetSpace(ctx context.Context, targetDir string, requiredBytes, requiredInodes uint64) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check disk space context: %w", err)
	}
	existingDir, err := findExistingAncestorDir(targetDir)
	if err != nil {
		return err
	}

	statFn := statVolumeSpace
	if d != nil && d.statFn != nil {
		statFn = d.statFn
	}
	stats, err := statFn(existingDir)
	if err != nil {
		return err
	}

	if stats.availBytes < requiredBytes {
		return fmt.Errorf(
			"%w: need %d bytes, available %d bytes on %q",
			domain.ErrAnimeProcInsufficientDiskSpace,
			requiredBytes,
			stats.availBytes,
			existingDir,
		)
	}
	if stats.totalFiles > 0 && stats.freeFiles < requiredInodes {
		return fmt.Errorf(
			"%w: need %d inodes, available %d inodes on %q",
			domain.ErrAnimeProcInsufficientInodes,
			requiredInodes,
			stats.freeFiles,
			existingDir,
		)
	}
	return nil
}

func findExistingAncestorDir(targetDir string) (string, error) {
	trimmed := strings.TrimSpace(targetDir)
	if trimmed == "" {
		return "", errors.New("target directory is empty")
	}
	cur := filepath.Clean(trimmed)
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if info.IsDir() {
				return cur, nil
			}
			return "", fmt.Errorf("target path ancestor %q is not a directory", cur)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat target ancestor %q: %w", cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing ancestor directory for %q: %w", targetDir, err)
		}
		cur = parent
	}
}
