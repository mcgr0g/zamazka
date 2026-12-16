//go:build unix

package remuxer

import (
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
