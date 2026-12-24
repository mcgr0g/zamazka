package remuxer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestMKVCheckerCheckMKV(t *testing.T) {
	t.Setenv("PATH", "")

	validPayload := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("matroska-payload")...)

	t.Run("intact with matching expected size and read-only guarantees", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "episode-01.mkv")
		require.NoError(t, os.WriteFile(path, validPayload, 0600))

		beforeInfo, err := os.Stat(path)
		require.NoError(t, err)

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, int64(len(validPayload)))
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileIntact, status)

		afterInfo, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, beforeInfo.ModTime(), afterInfo.ModTime())
		require.Equal(t, beforeInfo.Size(), afterInfo.Size())

		//nolint:gosec // G304: тестовый файл в t.TempDir()
		gotBytes, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, validPayload, gotBytes)
	})

	t.Run("intact when expected size is zero", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "episode-02.mkv")
		require.NoError(t, os.WriteFile(path, validPayload, 0600))

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, 0)
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileIntact, status)
	})

	t.Run("missing file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "missing.mkv")

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, 128)
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileMissing, status)
	})

	t.Run("empty path is missing", func(t *testing.T) {
		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), "", 128)
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileMissing, status)
	})

	t.Run("directory path is missing", func(t *testing.T) {
		dir := t.TempDir()

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), dir, 128)
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileMissing, status)
	})

	t.Run("empty file is corrupted", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "empty.mkv")
		require.NoError(t, os.WriteFile(path, nil, 0600))

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, 0)
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileCorrupted, status)
	})

	t.Run("size mismatch is corrupted", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "size-mismatch.mkv")
		require.NoError(t, os.WriteFile(path, validPayload, 0600))

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, int64(len(validPayload)+10))
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileCorrupted, status)
	})

	t.Run("short file under four bytes is corrupted", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "short.mkv")
		short := []byte{0x1A, 0x45, 0xDF}
		require.NoError(t, os.WriteFile(path, short, 0600))

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, int64(len(short)))
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileCorrupted, status)
	})

	t.Run("invalid ebml header is corrupted", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "bad-header.mkv")
		bad := []byte("RIFF-not-matroska")
		require.NoError(t, os.WriteFile(path, bad, 0600))

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(t.Context(), path, int64(len(bad)))
		require.NoError(t, err)
		require.Equal(t, domain.RemuxFileCorrupted, status)
	})

	t.Run("canceled context returns error", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "episode-01.mkv")
		require.NoError(t, os.WriteFile(path, validPayload, 0600))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		checker := NewMKVChecker()
		status, err := checker.CheckMKV(ctx, path, int64(len(validPayload)))
		require.Error(t, err)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, status)
	})
}

func TestMKVCheckerCheckDir(t *testing.T) {
	t.Parallel()

	checker := NewMKVChecker()

	t.Run("accessible directory passes", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, checker.CheckDir(t.Context(), dir))
	})

	t.Run("empty path returns error", func(t *testing.T) {
		t.Parallel()
		require.Error(t, checker.CheckDir(t.Context(), "   "))
	})

	t.Run("missing directory returns error", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "not-mounted")
		require.Error(t, checker.CheckDir(t.Context(), missing))
	})

	t.Run("regular file returns not a directory error", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "file.txt")
		require.NoError(t, os.WriteFile(file, []byte("x"), 0600))
		err := checker.CheckDir(t.Context(), file)
		require.Error(t, err)
		require.Contains(t, err.Error(), "not a directory")
	})

	t.Run("canceled context returns error", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := checker.CheckDir(ctx, t.TempDir())
		require.ErrorIs(t, err, context.Canceled)
	})
}
