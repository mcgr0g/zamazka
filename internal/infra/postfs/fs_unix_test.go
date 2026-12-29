//go:build unix

package postfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestMediaPermissionsFollowProcessUmask(t *testing.T) {
	root := t.TempDir()

	probeDir := filepath.Join(root, "probe-dir")
	//nolint:gosec // G301: эталонный каталог создаётся для измерения действующей umask процесса
	require.NoError(t, os.Mkdir(probeDir, 0o777))
	probeDirInfo, err := os.Stat(probeDir)
	require.NoError(t, err)

	probeFilePath := filepath.Join(root, "probe-file")
	//nolint:gosec // G302: эталонный файл создаётся для измерения действующей umask процесса
	probeFile, err := os.OpenFile(probeFilePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	require.NoError(t, err)
	require.NoError(t, probeFile.Close())
	probeFileInfo, err := os.Stat(probeFilePath)
	require.NoError(t, err)

	fsAdapter := New()
	nestedDir := filepath.Join(root, "Show", "Season 01")

	posterPath := filepath.Join(nestedDir, "poster.jpg")
	_, err = fsAdapter.WriteFileAtomic(t.Context(), root, posterPath, []byte("jpeg"))
	require.NoError(t, err)

	nfoPath := filepath.Join(nestedDir, "ep01.nfo")
	_, err = fsAdapter.WriteEpisodeNFO(t.Context(), root, nfoPath, &domain.EpisodeNFO{
		Title: "Episode 1",
	})
	require.NoError(t, err)

	for _, dir := range []string{filepath.Dir(nestedDir), nestedDir} {
		info, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		require.Equal(t, probeDirInfo.Mode().Perm(), info.Mode().Perm(), "dir %s must follow umask", dir)
	}
	for _, file := range []string{posterPath, nfoPath} {
		info, statErr := os.Stat(file)
		require.NoError(t, statErr)
		require.Equal(t, probeFileInfo.Mode().Perm(), info.Mode().Perm(), "file %s must follow umask", file)
	}
}
