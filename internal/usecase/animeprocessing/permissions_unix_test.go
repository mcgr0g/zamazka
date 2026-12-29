//go:build unix

package animeprocessing

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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

	// 1. flat_rename .ignore file and parent directory
	svc := &Service{}
	ignoreDir := filepath.Join(root, "FlatShow", "Sub")
	ignorePath := filepath.Join(ignoreDir, ".ignore")
	_, err = svc.applyFlatRenameChanges(t.Context(), "hash-perm", &TorrentDownload{}, root, nil, []string{ignorePath}, true)
	require.NoError(t, err)

	for _, dir := range []string{filepath.Dir(ignoreDir), ignoreDir} {
		info, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		require.Equal(t, probeDirInfo.Mode().Perm(), info.Mode().Perm(), "dir %s must follow umask", dir)
	}
	ignoreInfo, err := os.Stat(ignorePath)
	require.NoError(t, err)
	require.Equal(t, probeFileInfo.Mode().Perm(), ignoreInfo.Mode().Perm(), "ignore file must follow umask")

	// 2. copyFileAtomic extras file and parent directory
	srcPath := filepath.Join(root, "src-extra.mkv")
	require.NoError(t, os.WriteFile(srcPath, []byte("extra-video"), 0o600))
	extrasDir := filepath.Join(root, "RemuxShow", "extras")
	dstPath := filepath.Join(extrasDir, "NCOP.mkv")
	require.NoError(t, copyFileAtomic(t.Context(), srcPath, dstPath))

	for _, dir := range []string{filepath.Dir(extrasDir), extrasDir} {
		info, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		require.Equal(t, probeDirInfo.Mode().Perm(), info.Mode().Perm(), "dir %s must follow umask", dir)
	}
	dstInfo, err := os.Stat(dstPath)
	require.NoError(t, err)
	require.Equal(t, probeFileInfo.Mode().Perm(), dstInfo.Mode().Perm(), "copied asset must follow umask")
}
