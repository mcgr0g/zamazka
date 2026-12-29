//go:build unix

package remuxer

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemuxPlanEpisodePermissionsFollowProcessUmask(t *testing.T) {
	requirePOSIXShell(t)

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

	binDir := t.TempDir()
	// Fake mkvmerge writes in place to the pre-created -o file, matching mkvmerge behavior on NAS.
	writeUtility(t, filepath.Join(binDir, "mkvmerge"), "#!/bin/sh\nout=''\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = '-o' ]; then\n    out=\"$2\"\n    shift 2\n    continue\n  fi\n  shift\ndone\nprintf '\\x1a\\x45\\xdf\\xa3mkv' > \"$out\"\n")
	t.Setenv("PATH", binDir)

	sourceDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0o600))

	targetDir := filepath.Join(root, "Show", "Season 01")
	runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	out, err := runner.RemuxPlanEpisode(t.Context(), &PlanEpisodeInput{
		SourceDir:  sourceDir,
		TargetDir:  targetDir,
		TargetName: "Show - S01E01.mkv",
		VideoPath:  "ep01.mkv",
	})
	require.NoError(t, err)

	for _, dir := range []string{filepath.Dir(targetDir), targetDir} {
		info, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		require.Equal(t, probeDirInfo.Mode().Perm(), info.Mode().Perm(), "dir %s must follow umask", dir)
	}
	info, err := os.Stat(out.FinalPath)
	require.NoError(t, err)
	require.Equal(t, probeFileInfo.Mode().Perm(), info.Mode().Perm(), "remux output must follow umask")
}
