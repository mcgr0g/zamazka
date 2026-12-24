//go:build unix

package animeprocessing

import (
	"os"
	"syscall"

	"zamazka/internal/domain"
)

func fileIdentityFromInfo(info os.FileInfo) domain.FileIdentity {
	identity := domain.FileIdentity{
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		identity.DeviceID = uint64(stat.Dev) //nolint:gosec // device id is a non-negative kernel identifier
		identity.Inode = stat.Ino
	}
	return identity
}
