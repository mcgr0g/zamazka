//go:build unix

package remuxer

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestMKVCheckerCheckMKVNonRegularFile(t *testing.T) {
	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "pipe.mkv")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0600))

	checker := NewMKVChecker()
	status, err := checker.CheckMKV(t.Context(), fifoPath, 128)
	require.NoError(t, err)
	require.Equal(t, domain.RemuxFileMissing, status)
}

func TestMKVCheckerUnreadableDirReturnsErrorNotMissingOrCorrupted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}

	base := t.TempDir()
	lockedDir := filepath.Join(base, "locked")
	require.NoError(t, os.MkdirAll(lockedDir, 0750))
	epPath := filepath.Join(lockedDir, "ep01.mkv")
	validPayload := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("matroska")...)
	require.NoError(t, os.WriteFile(epPath, validPayload, 0600))

	require.NoError(t, os.Chmod(lockedDir, 0000))
	t.Cleanup(func() {
		_ = os.Chmod(lockedDir, 0o700) //nolint:gosec // G302: возвращаем права каталогу для удаления t.TempDir()
	})

	checker := NewMKVChecker()
	require.Error(t, checker.CheckDir(t.Context(), lockedDir))

	status, err := checker.CheckMKV(t.Context(), epPath, int64(len(validPayload)))
	require.Error(t, err)
	require.Empty(t, status)
}
