//go:build windows

package remuxer

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func statVolumeSpace(path string) (diskSpaceStats, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return diskSpaceStats{}, fmt.Errorf("encode path %q: %w", path, err)
	}
	var freeBytesAvailable uint64
	if err := windows.GetDiskFreeSpaceEx(pathPtr, &freeBytesAvailable, nil, nil); err != nil {
		return diskSpaceStats{}, fmt.Errorf("get disk free space %q: %w", path, err)
	}
	return diskSpaceStats{
		availBytes: freeBytesAvailable,
	}, nil
}
