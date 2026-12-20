//go:build unix

package historyfs

import (
	"os"
	"syscall"

	"zamazka/internal/domain"
)

func fillNodeIdentity(identity *domain.FileIdentity, info os.FileInfo) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	identity.DeviceID = uint64(stat.Dev) //nolint:gosec // device id is a non-negative kernel identifier
	identity.Inode = stat.Ino
}
