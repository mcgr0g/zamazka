package remuxer

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestDiskCheckerCheckTargetSpaceSuccessAndAncestorLookup(t *testing.T) {
	root := t.TempDir()
	nestedTarget := filepath.Join(root, "Anime Title", "Season 01")

	var checkedPaths []string
	checker := &DiskChecker{
		statFn: func(path string) (diskSpaceStats, error) {
			checkedPaths = append(checkedPaths, path)
			return diskSpaceStats{
				availBytes: 1024 * 1024,
				totalFiles: 1000,
				freeFiles:  20,
			}, nil
		},
	}

	require.NoError(t, checker.CheckTargetSpace(t.Context(), root, 512*1024, 5))
	require.NoError(t, checker.CheckTargetSpace(t.Context(), nestedTarget, 1024*1024, 20))
	require.NoError(t, checker.CheckTargetSpace(t.Context(), filepath.Join("nonexistent-rel", "Season 01"), 1024, 1))
	require.Equal(t, []string{root, root, "."}, checkedPaths)
}

func TestDiskCheckerCheckTargetSpaceInsufficientDiskSpace(t *testing.T) {
	root := t.TempDir()
	nestedTarget := filepath.Join(root, "Anime Title", "Season 01")

	checker := &DiskChecker{
		statFn: func(string) (diskSpaceStats, error) {
			return diskSpaceStats{
				availBytes: 4096,
				totalFiles: 1000,
				freeFiles:  100,
			}, nil
		},
	}

	err := checker.CheckTargetSpace(t.Context(), nestedTarget, 4097, 5)
	require.Error(t, err)
	require.ErrorIs(t, err, domain.ErrAnimeProcInsufficientDiskSpace)
	require.NotErrorIs(t, err, domain.ErrAnimeProcInsufficientInodes)
}

func TestDiskCheckerCheckTargetSpaceInsufficientInodes(t *testing.T) {
	root := t.TempDir()
	checker := &DiskChecker{
		statFn: func(string) (diskSpaceStats, error) {
			return diskSpaceStats{
				availBytes: 10 * 1024 * 1024,
				totalFiles: 500,
				freeFiles:  3,
			}, nil
		},
	}

	err := checker.CheckTargetSpace(t.Context(), root, 1024, 4)
	require.Error(t, err)
	require.ErrorIs(t, err, domain.ErrAnimeProcInsufficientInodes)
	require.NotErrorIs(t, err, domain.ErrAnimeProcInsufficientDiskSpace)
}

func TestDiskCheckerCheckTargetSpaceDynamicInodesExempt(t *testing.T) {
	root := t.TempDir()
	checker := &DiskChecker{
		statFn: func(string) (diskSpaceStats, error) {
			return diskSpaceStats{
				availBytes: 10 * 1024 * 1024,
				totalFiles: 0,
				freeFiles:  0,
			}, nil
		},
	}

	err := checker.CheckTargetSpace(t.Context(), root, 1024, 100)
	require.NoError(t, err)
}

func TestDiskCheckerCheckTargetSpaceRealFilesystem(t *testing.T) {
	root := t.TempDir()
	nestedTarget := filepath.Join(root, "NonExistent", "Season 01")
	checker := NewDiskChecker()

	require.NoError(t, checker.CheckTargetSpace(t.Context(), nestedTarget, 1, 1))

	err := checker.CheckTargetSpace(t.Context(), nestedTarget, math.MaxUint64, 1)
	require.Error(t, err)
	require.ErrorIs(t, err, domain.ErrAnimeProcInsufficientDiskSpace)
}

func TestDiskCheckerCheckTargetSpaceValidationErrors(t *testing.T) {
	checker := NewDiskChecker()

	err := checker.CheckTargetSpace(t.Context(), "   ", 1, 1)
	require.Error(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = checker.CheckTargetSpace(ctx, t.TempDir(), 1, 1)
	require.ErrorIs(t, err, context.Canceled)

	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(filePath, []byte("x"), 0600))
	err = checker.CheckTargetSpace(t.Context(), filePath, 1, 1)
	require.Error(t, err)

	statErr := errors.New("statfs failed")
	failing := &DiskChecker{
		statFn: func(string) (diskSpaceStats, error) {
			return diskSpaceStats{}, statErr
		},
	}
	err = failing.CheckTargetSpace(t.Context(), t.TempDir(), 1, 1)
	require.ErrorIs(t, err, statErr)
}
