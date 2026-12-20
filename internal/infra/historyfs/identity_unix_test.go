//go:build unix

package historyfs_test

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func testIdentity(t *testing.T, info os.FileInfo) domain.FileIdentity {
	t.Helper()
	stat, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	return domain.FileIdentity{
		DeviceID:        uint64(stat.Dev), //nolint:gosec // device id is a non-negative kernel identifier
		Inode:           stat.Ino,
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}
}
