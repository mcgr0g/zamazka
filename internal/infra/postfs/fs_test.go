package postfs

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test helper reads files created inside t.TempDir
	require.NoError(t, err)
	return data
}

func TestCheckFilesExist(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	existing := filepath.Join(root, "Show", "Season 01", "ep1.mkv")
	missingPath := filepath.Join(root, "Show", "Season 01", "ep2.mkv")
	dirPath := filepath.Join(root, "Show", "Season 01")
	require.NoError(t, os.MkdirAll(dirPath, 0o750))
	require.NoError(t, os.WriteFile(existing, []byte("video"), 0o600))

	missing, err := f.CheckFilesExist(ctx, root, []string{existing, missingPath, dirPath})
	require.NoError(t, err)
	require.Equal(t, []string{missingPath, dirPath}, missing)

	absentRoot := filepath.Join(root, "does-not-exist")
	missing, err = f.CheckFilesExist(ctx, absentRoot, []string{filepath.Join(absentRoot, "a.mkv")})
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(absentRoot, "a.mkv")}, missing)

	_, err = f.CheckFilesExist(ctx, root, []string{filepath.Join(root, "..", "escape.mkv")})
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	_, err = f.CheckFilesExist(ctx, root, []string{root + "/Show/../escape.mkv"})
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "target.mkv")
	require.NoError(t, os.WriteFile(outsideFile, []byte("x"), 0o600))
	linkPath := filepath.Join(root, "link.mkv")
	require.NoError(t, os.Symlink(outsideFile, linkPath))
	_, err = f.CheckFilesExist(ctx, root, []string{linkPath})
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)
}

func TestPathExists(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	filePath := filepath.Join(root, "sub", "poster.jpg")
	exists, err := f.PathExists(ctx, root, filePath)
	require.NoError(t, err)
	require.False(t, exists)

	require.NoError(t, os.MkdirAll(filepath.Dir(filePath), 0o750))
	require.NoError(t, os.WriteFile(filePath, []byte("jpg"), 0o600))

	exists, err = f.PathExists(ctx, root, filePath)
	require.NoError(t, err)
	require.True(t, exists)

	exists, err = f.PathExists(ctx, filepath.Join(root, "missing-root"), filepath.Join(root, "missing-root", "a.jpg"))
	require.NoError(t, err)
	require.False(t, exists)

	_, err = f.PathExists(ctx, root, root+"/sub/../poster.jpg")
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	outside := t.TempDir()
	symDir := filepath.Join(root, "symdir")
	require.NoError(t, os.Symlink(outside, symDir))
	_, err = f.PathExists(ctx, root, filepath.Join(symDir, "file.jpg"))
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)
}

func TestWriteFileAtomicAndIdentity(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	target := filepath.Join(root, "Show", "Season 01", "poster.jpg")
	firstContent := []byte("first-poster-bytes")
	id1, err := f.WriteFileAtomic(ctx, root, target, firstContent)
	require.NoError(t, err)
	require.True(t, id1.IsComplete())
	require.Equal(t, int64(len(firstContent)), id1.Size)

	got := readTestFile(t, target)
	require.Equal(t, firstContent, got)

	// Временный файл не должен остаться в каталоге.
	entries, err := os.ReadDir(filepath.Dir(target))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "poster.jpg", entries[0].Name())

	secondContent := []byte("updated-poster-bytes-longer")
	id2, err := f.WriteFileAtomic(ctx, root, target, secondContent)
	require.NoError(t, err)
	require.True(t, id2.IsComplete())
	require.Equal(t, int64(len(secondContent)), id2.Size)
	require.False(t, id1.Matches(id2))

	got = readTestFile(t, target)
	require.Equal(t, secondContent, got)
}

func TestWriteFileAtomicRejectsTraversalAndSymlink(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	f := New()

	_, err := f.WriteFileAtomic(ctx, root, root+"/../escape.txt", []byte("bad"))
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	_, err = f.WriteFileAtomic(ctx, root, filepath.Join(outside, "escape.txt"), []byte("bad"))
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	symDir := filepath.Join(root, "symdir")
	require.NoError(t, os.Symlink(outside, symDir))
	_, err = f.WriteFileAtomic(ctx, root, filepath.Join(symDir, "escape.txt"), []byte("bad"))
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)

	outsideFile := filepath.Join(outside, "real.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("orig"), 0o600))
	symFile := filepath.Join(root, "symfile.txt")
	require.NoError(t, os.Symlink(outsideFile, symFile))
	_, err = f.WriteFileAtomic(ctx, root, symFile, []byte("overwrite"))
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)
	origData := readTestFile(t, outsideFile)
	require.Equal(t, []byte("orig"), origData)
}

func TestWriteEpisodeNFOEscapesSpecialCharacters(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	target := filepath.Join(root, "Show", "ep1.nfo")
	nfo := &domain.EpisodeNFO{
		Title:     `Tom & Jerry: <"Special"> 'Ep' - S01E01`,
		ShowTitle: `Tom & Jerry <TV> "Classic"`,
		Season:    1,
		Episode:   1,
	}

	identity, err := f.WriteEpisodeNFO(ctx, root, target, nfo)
	require.NoError(t, err)
	require.True(t, identity.IsComplete())

	raw := readTestFile(t, target)
	text := string(raw)
	require.True(t, strings.HasPrefix(text, `<?xml version="1.0" encoding="utf-8" standalone="yes"?>`+"\n<episodedetails>"))
	require.Contains(t, text, "&amp;")
	require.Contains(t, text, "&lt;")
	require.Contains(t, text, "&gt;")
	require.Contains(t, text, "&#34;")

	var parsed struct {
		XMLName   xml.Name `xml:"episodedetails"`
		Title     string   `xml:"title"`
		ShowTitle string   `xml:"showtitle"`
		Season    int      `xml:"season"`
		Episode   int      `xml:"episode"`
	}
	require.NoError(t, xml.Unmarshal(raw, &parsed))
	require.Equal(t, nfo.Title, parsed.Title)
	require.Equal(t, nfo.ShowTitle, parsed.ShowTitle)
	require.Equal(t, nfo.Season, parsed.Season)
	require.Equal(t, nfo.Episode, parsed.Episode)

	_, err = f.WriteEpisodeNFO(ctx, root, target, nil)
	require.ErrorIs(t, err, domain.ErrPostActionInvalidRequest)
}

func TestRemoveFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	filePath := filepath.Join(root, "ep.nfo")
	require.NoError(t, os.WriteFile(filePath, []byte("<episodedetails/>"), 0o600))

	alreadyAbsent, err := f.RemoveFile(ctx, root, filePath)
	require.NoError(t, err)
	require.False(t, alreadyAbsent)
	_, statErr := os.Stat(filePath)
	require.True(t, errors.Is(statErr, os.ErrNotExist))

	alreadyAbsent, err = f.RemoveFile(ctx, root, filePath)
	require.NoError(t, err)
	require.True(t, alreadyAbsent)

	absentRoot := filepath.Join(root, "no-root")
	alreadyAbsent, err = f.RemoveFile(ctx, absentRoot, filepath.Join(absentRoot, "ep.nfo"))
	require.NoError(t, err)
	require.True(t, alreadyAbsent)

	dirPath := filepath.Join(root, "subdir")
	require.NoError(t, os.Mkdir(dirPath, 0o750))
	alreadyAbsent, err = f.RemoveFile(ctx, root, dirPath)
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)
	require.False(t, alreadyAbsent)
	info, statErr := os.Stat(dirPath)
	require.NoError(t, statErr)
	require.True(t, info.IsDir())

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "keep.nfo")
	require.NoError(t, os.WriteFile(outsideFile, []byte("keep"), 0o600))
	linkPath := filepath.Join(root, "link.nfo")
	require.NoError(t, os.Symlink(outsideFile, linkPath))
	_, err = f.RemoveFile(ctx, root, linkPath)
	require.ErrorIs(t, err, domain.ErrPostActionFilesystemFailed)
	_, statErr = os.Stat(outsideFile)
	require.NoError(t, statErr)
}

func TestRenameFilesMoveChainCycleAndConflict(t *testing.T) {
	ctx := context.Background()
	f := New()

	t.Run("move to new subdir", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "Old", "Season 01", "ep1.mkv")
		dst := filepath.Join(root, "New", "Season 02", "ep1.mkv")
		require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o750))
		require.NoError(t, os.WriteFile(src, []byte("video-data"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: src, TargetPath: dst, Kind: "remux_episode"},
		})
		require.NoError(t, err)
		require.Len(t, moved, 1)
		require.Equal(t, src, moved[0].SourcePath)
		require.Equal(t, dst, moved[0].TargetPath)
		require.Equal(t, "remux_episode", moved[0].Kind)
		require.True(t, moved[0].Identity.IsComplete())
		require.Equal(t, int64(len("video-data")), moved[0].Identity.Size)

		got := readTestFile(t, dst)
		require.Equal(t, []byte("video-data"), got)
		_, err = os.Stat(src)
		require.True(t, errors.Is(err, os.ErrNotExist))
	})

	t.Run("chain A->B B->C", func(t *testing.T) {
		root := t.TempDir()
		pathA := filepath.Join(root, "A.mkv")
		pathB := filepath.Join(root, "B.mkv")
		pathC := filepath.Join(root, "C.mkv")
		require.NoError(t, os.WriteFile(pathA, []byte("content-A"), 0o600))
		require.NoError(t, os.WriteFile(pathB, []byte("content-B"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: pathA, TargetPath: pathB, Kind: "remux_episode"},
			{SourcePath: pathB, TargetPath: pathC, Kind: "remux_episode"},
		})
		require.NoError(t, err)
		require.Len(t, moved, 2)

		gotB := readTestFile(t, pathB)
		require.Equal(t, []byte("content-A"), gotB)
		gotC := readTestFile(t, pathC)
		require.Equal(t, []byte("content-B"), gotC)
		_, err = os.Stat(pathA)
		require.True(t, errors.Is(err, os.ErrNotExist))
	})

	t.Run("cycle A<->B", func(t *testing.T) {
		root := t.TempDir()
		pathA := filepath.Join(root, "A.mkv")
		pathB := filepath.Join(root, "B.mkv")
		require.NoError(t, os.WriteFile(pathA, []byte("content-A"), 0o600))
		require.NoError(t, os.WriteFile(pathB, []byte("content-B"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: pathA, TargetPath: pathB, Kind: "remux_episode"},
			{SourcePath: pathB, TargetPath: pathA, Kind: "remux_episode"},
		})
		require.NoError(t, err)
		require.Len(t, moved, 2)

		gotA := readTestFile(t, pathA)
		require.Equal(t, []byte("content-B"), gotA)
		gotB := readTestFile(t, pathB)
		require.Equal(t, []byte("content-A"), gotB)

		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		require.Len(t, entries, 2)
	})

	t.Run("conflict with existing file prevents any move", func(t *testing.T) {
		root := t.TempDir()
		src1 := filepath.Join(root, "1.mkv")
		dst1 := filepath.Join(root, "1-new.mkv")
		src2 := filepath.Join(root, "2.mkv")
		existing := filepath.Join(root, "occupied.mkv")
		require.NoError(t, os.WriteFile(src1, []byte("one"), 0o600))
		require.NoError(t, os.WriteFile(src2, []byte("two"), 0o600))
		require.NoError(t, os.WriteFile(existing, []byte("keep"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: src1, TargetPath: dst1, Kind: "remux_episode"},
			{SourcePath: src2, TargetPath: existing, Kind: "remux_episode"},
		})
		require.ErrorIs(t, err, domain.ErrPostActionTargetConflict)
		require.Empty(t, moved)

		_, err = os.Stat(src1)
		require.NoError(t, err)
		_, err = os.Stat(dst1)
		require.True(t, errors.Is(err, os.ErrNotExist))
		gotExisting := readTestFile(t, existing)
		require.Equal(t, []byte("keep"), gotExisting)
	})

	t.Run("no-op move returns identity", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "same.mkv")
		require.NoError(t, os.WriteFile(path, []byte("same"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: path, TargetPath: path, Kind: "remux_episode"},
		})
		require.NoError(t, err)
		require.Len(t, moved, 1)
		require.True(t, moved[0].Identity.IsComplete())
	})

	t.Run("case-only rename succeeds", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "episode.mkv")
		dst := filepath.Join(root, "Episode.mkv")
		require.NoError(t, os.WriteFile(src, []byte("case"), 0o600))

		moved, err := f.RenameFiles(ctx, root, []domain.PostActionFileMove{
			{SourcePath: src, TargetPath: dst, Kind: "remux_episode"},
		})
		require.NoError(t, err)
		require.Len(t, moved, 1)
		require.Equal(t, []byte("case"), readTestFile(t, dst))
	})
}

func TestRemoveEmptyDirs(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := New()

	nestedEmpty := filepath.Join(root, "EmptyShow", "Season 01")
	emptyParent := filepath.Join(root, "EmptyShow")
	nonEmptyDir := filepath.Join(root, "KeepShow")
	absentDir := filepath.Join(root, "MissingShow")

	require.NoError(t, os.MkdirAll(nestedEmpty, 0o750))
	require.NoError(t, os.MkdirAll(nonEmptyDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(nonEmptyDir, "ep.mkv"), []byte("v"), 0o600))

	results := f.RemoveEmptyDirs(ctx, root, []string{root, emptyParent, nestedEmpty, nonEmptyDir, absentDir})
	byDir := make(map[string]domain.PostActionDirCleanupResult, len(results))
	for i := range results {
		byDir[results[i].Dir] = results[i]
	}

	require.True(t, byDir[nestedEmpty].Removed)
	require.NoError(t, byDir[nestedEmpty].Err)
	require.True(t, byDir[emptyParent].Removed)
	require.NoError(t, byDir[emptyParent].Err)
	require.True(t, byDir[nonEmptyDir].NotEmpty)
	require.False(t, byDir[nonEmptyDir].Removed)
	require.True(t, byDir[absentDir].AlreadyAbsent)
	require.False(t, byDir[root].Removed)
	require.NoError(t, byDir[root].Err)

	_, err := os.Stat(emptyParent)
	require.True(t, errors.Is(err, os.ErrNotExist))
	_, err = os.Stat(nonEmptyDir)
	require.NoError(t, err)
	_, err = os.Stat(root)
	require.NoError(t, err)

	outside := t.TempDir()
	symDir := filepath.Join(root, "SymShow")
	require.NoError(t, os.Symlink(outside, symDir))
	extra := f.RemoveEmptyDirs(ctx, root, []string{symDir, outside})
	extraByDir := make(map[string]domain.PostActionDirCleanupResult, len(extra))
	for i := range extra {
		extraByDir[extra[i].Dir] = extra[i]
	}
	require.ErrorIs(t, extraByDir[symDir].Err, domain.ErrPostActionFilesystemFailed)
	require.False(t, extraByDir[symDir].Removed)
	require.ErrorIs(t, extraByDir[outside].Err, domain.ErrPostActionFilesystemFailed)
	require.False(t, extraByDir[outside].Removed)
	_, err = os.Stat(outside)
	require.NoError(t, err)
}
