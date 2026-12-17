//go:build unix

package remuxer

import (
	"fmt"
	"math"

	"golang.org/x/sys/unix"
)

func statVolumeSpace(path string) (diskSpaceStats, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return diskSpaceStats{}, fmt.Errorf("statfs %q: %w", path, err)
	}
	if int64(stat.Bsize) <= 0 {
		return diskSpaceStats{}, fmt.Errorf("invalid filesystem block size %d for %q", stat.Bsize, path)
	}
	bsize := uint64(stat.Bsize)
	availBytes := uint64(math.MaxUint64)
	if stat.Bavail <= math.MaxUint64/bsize {
		availBytes = stat.Bavail * bsize
	}
	return diskSpaceStats{
		availBytes: availBytes,
		totalFiles: stat.Files,
		freeFiles:  stat.Ffree,
	}, nil
}
