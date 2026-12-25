package historyfs_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
)

func writeFile(t *testing.T, path, content string) domain.FileIdentity {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	info, err := os.Lstat(path)
	require.NoError(t, err)
	return testIdentity(t, info)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test reads a temporary file it created
	require.NoError(t, err)
	return string(data)
}

func scale(t *testing.T, root string, entries []domain.HistoryPath) *domain.HistoryScope {
	t.Helper()
	cleaner := historyfs.New()
	scope := &domain.HistoryScope{Root: root, Paths: entries}
	set, err := cleaner.Capture(t.Context(), scope)
	require.NoError(t, err)
	require.Len(t, set.Items, len(entries))
	for i := range scope.Paths {
		scope.Paths[i].Identity = set.Items[i].Identity
	}
	return scope
}

func cleanupError(t *testing.T, err error) *domain.HistoryCleanupError {
	t.Helper()
	var cleanupErr *domain.HistoryCleanupError
	require.ErrorAs(t, err, &cleanupErr)
	return cleanupErr
}

func stepByTarget(t *testing.T, steps []domain.HistoryStep, target string) domain.HistoryStep {
	t.Helper()
	for i := range steps {
		if steps[i].Target == target {
			return steps[i]
		}
	}
	t.Fatalf("no step for target %q", target)
	return domain.HistoryStep{}
}

func TestCaptureRecordsIdentityAndObservesState(t *testing.T) {
	root := t.TempDir()
	present := filepath.Join(root, "media", "show.mkv")
	identity := writeFile(t, present, "video")

	cleaner := historyfs.New()
	scope := &domain.HistoryScope{
		Root: root,
		Paths: []domain.HistoryPath{
			{Path: present, Kind: domain.ArtifactRemuxEpisode},
			{Path: filepath.Join(root, "media", "missing.nfo"), Kind: domain.ArtifactNFOFile},
		},
	}
	set, err := cleaner.Capture(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, root, set.Root)
	require.Len(t, set.Items, 2)
	require.Equal(t, domain.HistoryPathPresent, set.Items[0].State)
	require.Equal(t, identity, set.Items[0].Identity)
	require.Equal(t, domain.HistoryPathAbsent, set.Items[1].State)
	require.True(t, set.Items[1].Identity.IsZero())
}

func TestCleanupDeletesRegisteredFilesAndEmptyPrivateDirsBottomUp(t *testing.T) {
	root := t.TempDir()
	fileA := filepath.Join(root, "private", "nested", "a.nfo")
	fileB := filepath.Join(root, "private", "b.ignore")
	writeFile(t, fileA, "nfo")
	writeFile(t, fileB, "ignore")
	privateNested := filepath.Dir(fileA)
	privateRoot := filepath.Join(root, "private")

	scope := scale(t, root, []domain.HistoryPath{
		{Path: fileA, Kind: domain.ArtifactNFOFile},
		{Path: fileB, Kind: domain.ArtifactIgnoreFile},
	})
	scope.PrivateDirs = []string{privateRoot, privateNested}

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.NoError(t, err)
	require.NotEmpty(t, steps)

	_, err = os.Lstat(fileA)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(fileB)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(privateNested)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(privateRoot)
	require.ErrorIs(t, err, os.ErrNotExist)

	for i := range steps {
		require.Equal(t, domain.HistoryStepDone, steps[i].Outcome)
	}
}

func TestCleanupRejectsSubstitutedFileWithoutMutating(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "media", "show.mkv")
	writeFile(t, path, "original")
	scope := scale(t, root, []domain.HistoryPath{{Path: path, Kind: domain.ArtifactRemuxEpisode}})

	require.NoError(t, os.WriteFile(path, []byte("substituted-content"), 0o600))

	_, err := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)

	_, statErr := os.Lstat(path)
	require.NoError(t, statErr)
}

func TestCleanupRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	writeFile(t, outside, "outside")
	link := filepath.Join(root, "media", "link.nfo")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o700))
	require.NoError(t, os.Symlink(outside, link))

	cleaner := historyfs.New()
	scope := &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: link, Kind: domain.ArtifactNFOFile}},
	}
	set, err := cleaner.Capture(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryPathMismatch, set.Items[0].State)

	_, err = cleaner.Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)

	info, statErr := os.Lstat(outside)
	require.NoError(t, statErr)
	require.False(t, info.IsDir())
	require.Equal(t, "outside", readFile(t, outside))
	_, linkErr := os.Lstat(link)
	require.NoError(t, linkErr)
}

func TestCleanupRejectsSymlinkedAncestor(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	writeFile(t, filepath.Join(realDir, "a.nfo"), "nfo")
	linkDir := filepath.Join(root, "media")
	require.NoError(t, os.Symlink(realDir, linkDir))

	scope := &domain.HistoryScope{
		Root: root,
		Paths: []domain.HistoryPath{{
			Path: filepath.Join(linkDir, "a.nfo"),
			Kind: domain.ArtifactNFOFile,
		}},
	}
	_, err := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.Equal(t, "nfo", readFile(t, filepath.Join(realDir, "a.nfo")))
}

func TestCleanupProtectsSharedPathsAndRootDirs(t *testing.T) {
	root := t.TempDir()
	sharedDir := filepath.Join(root, "shared")
	owned := filepath.Join(sharedDir, "owned.nfo")
	writeFile(t, owned, "nfo")

	scope := scale(t, root, []domain.HistoryPath{
		{Path: owned, Kind: domain.ArtifactNFOFile},
		{Path: sharedDir, Kind: domain.ArtifactNFOFile},
	})
	scope.PrivateDirs = []string{sharedDir, root}
	scope.SharedPaths = []string{sharedDir}

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	cleanupErr := cleanupError(t, err)
	require.Contains(t, cleanupErr.ProblemPaths, sharedDir)
	require.NotContains(t, cleanupErr.ProblemPaths, owned)
	sharedStep := stepByTarget(t, steps, sharedDir)
	require.Equal(t, domain.HistoryStepNotPerformed, sharedStep.Outcome)

	_, statErr := os.Lstat(owned)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	info, statErr := os.Lstat(sharedDir)
	require.NoError(t, statErr)
	require.True(t, info.IsDir())
	_, rootErr := os.Lstat(root)
	require.NoError(t, rootErr)
}

func TestCleanupProtectsPrivateDirNestedInSharedPath(t *testing.T) {
	root := t.TempDir()
	sharedDir := filepath.Join(root, "shared")
	nestedPrivate := filepath.Join(sharedDir, "private")
	require.NoError(t, os.MkdirAll(nestedPrivate, 0o700))

	scope := &domain.HistoryScope{
		Root:        root,
		PrivateDirs: []string{nestedPrivate},
		SharedPaths: []string{sharedDir},
	}
	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.NoError(t, err)
	step := stepByTarget(t, steps, nestedPrivate)
	require.Equal(t, domain.HistoryStepNotPerformed, step.Outcome)

	info, statErr := os.Lstat(nestedPrivate)
	require.NoError(t, statErr)
	require.True(t, info.IsDir())
	_, sharedErr := os.Lstat(sharedDir)
	require.NoError(t, sharedErr)
}

func TestCleanupPreservesEmptyMediaRoot(t *testing.T) {
	root := t.TempDir()
	mediaRoot := filepath.Join(root, "media")
	privateDir := filepath.Join(mediaRoot, "private")
	owned := filepath.Join(privateDir, "owned.nfo")
	writeFile(t, owned, "nfo")

	scope := scale(t, root, []domain.HistoryPath{{Path: owned, Kind: domain.ArtifactNFOFile}})
	scope.MediaRoot = mediaRoot
	scope.PrivateDirs = []string{privateDir, mediaRoot}

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryStepDone, stepByTarget(t, steps, privateDir).Outcome)
	require.Equal(t, domain.HistoryStepNotPerformed, stepByTarget(t, steps, mediaRoot).Outcome)

	_, ownedErr := os.Lstat(owned)
	require.ErrorIs(t, ownedErr, os.ErrNotExist)
	_, privateErr := os.Lstat(privateDir)
	require.ErrorIs(t, privateErr, os.ErrNotExist)
	info, mediaErr := os.Lstat(mediaRoot)
	require.NoError(t, mediaErr)
	require.True(t, info.IsDir())
}

func TestCleanupSkipsNonEmptyPrivateDir(t *testing.T) {
	root := t.TempDir()
	privateDir := filepath.Join(root, "private")
	owned := filepath.Join(privateDir, "owned.nfo")
	foreign := filepath.Join(privateDir, "foreign.txt")
	writeFile(t, owned, "nfo")
	writeFile(t, foreign, "foreign")

	scope := scale(t, root, []domain.HistoryPath{{Path: owned, Kind: domain.ArtifactNFOFile}})
	scope.PrivateDirs = []string{privateDir}

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.NoError(t, err)
	step := stepByTarget(t, steps, privateDir)
	require.Equal(t, domain.HistoryStepDirCleanup, step.Kind)
	require.Equal(t, domain.HistoryStepNotPerformed, step.Outcome)
	require.Contains(t, step.Message, "not empty")

	_, ownedErr := os.Lstat(owned)
	require.ErrorIs(t, ownedErr, os.ErrNotExist)
	require.Equal(t, "foreign", readFile(t, foreign))
	info, dirErr := os.Lstat(privateDir)
	require.NoError(t, dirErr)
	require.True(t, info.IsDir())
}

func TestCleanupMissingFileIsWarningAndAlreadyAbsent(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "media", "gone.nfo")

	scope := scale(t, root, []domain.HistoryPath{{Path: missing, Kind: domain.ArtifactNFOFile}})
	require.NoError(t, historyfs.New().InspectPaths(t.Context(), []domain.HistoryScope{*scope}))

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Equal(t, domain.HistoryStepAlreadyAbsent, steps[0].Outcome)
	require.Equal(t, domain.HistoryStepFileCleanup, steps[0].Kind)
	require.Equal(t, missing, steps[0].Target)
	require.NotEmpty(t, steps[0].Message)
}

func TestCleanupAccessDeniedReportsPathAndCleansRemaining(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("permission checks are not reliable for this user")
	}
	root := t.TempDir()
	deniedDir := filepath.Join(root, "denied")
	denied := filepath.Join(deniedDir, "secret.nfo")
	writeFile(t, denied, "secret")
	ok := filepath.Join(root, "media", "ok.nfo")
	writeFile(t, ok, "ok")

	scope := scale(t, root, []domain.HistoryPath{
		{Path: denied, Kind: domain.ArtifactNFOFile},
		{Path: ok, Kind: domain.ArtifactNFOFile},
	})
	require.NoError(t, os.Chmod(deniedDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(deniedDir, 0o700) }) //nolint:gosec // restore directory permissions for cleanup

	steps, err := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryCleanupFailed)
	cleanupErr := cleanupError(t, err)
	require.Contains(t, cleanupErr.ProblemPaths, denied)
	require.NotContains(t, cleanupErr.ProblemPaths, ok)
	require.Equal(t, domain.HistoryStepError, stepByTarget(t, steps, denied).Outcome)
	require.Equal(t, domain.HistoryStepDone, stepByTarget(t, steps, ok).Outcome)

	_, statErr := os.Lstat(ok)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	require.NoError(t, os.Chmod(deniedDir, 0o700)) //nolint:gosec // restore directory permissions for cleanup
	_, statErr = os.Lstat(denied)
	require.NoError(t, statErr)
}

func TestCleanupRejectsPathOutsideRoot(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.nfo")
	writeFile(t, outside, "outside")

	scope := &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: outside, Kind: domain.ArtifactNFOFile}},
	}
	set, err := historyfs.New().Capture(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryPathOutsideRoot, set.Items[0].State)

	inspectErr := historyfs.New().InspectPaths(t.Context(), []domain.HistoryScope{*scope})
	require.ErrorIs(t, inspectErr, domain.ErrHistoryScopeOutsideRoot)

	steps, cleanupErr := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, cleanupErr, domain.ErrHistoryScopeOutsideRoot)
	require.Equal(t, domain.HistoryStepNotPerformed, stepByTarget(t, steps, outside).Outcome)
	require.Equal(t, "outside", readFile(t, outside))
}

func TestCleanupRemuxOnlyFilterDeletesOnlyRemuxPaths(t *testing.T) {
	root := t.TempDir()
	episode := filepath.Join(root, "media", "episode.mkv")
	poster := filepath.Join(root, "media", "poster.jpg")
	nfo := filepath.Join(root, "media", "tvshow.nfo")
	writeFile(t, episode, "episode")
	writeFile(t, poster, "poster")
	writeFile(t, nfo, "nfo")

	scope := scale(t, root, []domain.HistoryPath{
		{Path: episode, Kind: domain.ArtifactRemuxEpisode},
		{Path: poster, Kind: domain.ArtifactRemuxPoster},
		{Path: nfo, Kind: domain.ArtifactNFOFile},
	})
	filtered := &domain.HistoryScope{Root: scope.Root}
	for i := range scope.Paths {
		if domain.IsRemuxArtifact(scope.Paths[i].Kind) {
			filtered.Paths = append(filtered.Paths, scope.Paths[i])
		}
	}

	steps, err := historyfs.New().Cleanup(t.Context(), filtered)
	require.NoError(t, err)
	require.Len(t, steps, 2)

	_, err = os.Lstat(episode)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(poster)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(nfo)
	require.NoError(t, err)
}

func TestInspectPathsDetectsMismatchAndAllowsAbsent(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "media", "show.mkv")
	writeFile(t, path, "original")
	scope := scale(t, root, []domain.HistoryPath{{Path: path, Kind: domain.ArtifactRemuxEpisode}})

	require.NoError(t, os.WriteFile(path, []byte("changed-size"), 0o600))
	err := historyfs.New().InspectPaths(t.Context(), []domain.HistoryScope{*scope})
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)

	absent := &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: filepath.Join(root, "media", "none.mkv"), Kind: domain.ArtifactRemuxEpisode}},
	}
	require.NoError(t, historyfs.New().InspectPaths(t.Context(), []domain.HistoryScope{*absent}))
}

func TestCleanupProtectsSymlinkedPrivateDir(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	writeFile(t, filepath.Join(realDir, "keep.txt"), "keep")
	linkDir := filepath.Join(root, "private")
	require.NoError(t, os.Symlink(realDir, linkDir))

	scope := &domain.HistoryScope{Root: root, PrivateDirs: []string{linkDir}}
	_, err := historyfs.New().Cleanup(t.Context(), scope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.Equal(t, "keep", readFile(t, filepath.Join(realDir, "keep.txt")))
	_, linkErr := os.Lstat(linkDir)
	require.NoError(t, linkErr)
}

func TestCleanupErrorUnwrapsCause(t *testing.T) {
	cause := errors.New("remove failed")
	err := &domain.HistoryCleanupError{ProblemPaths: []string{"/tmp/a"}, Err: cause}
	require.ErrorIs(t, err, cause)
	require.Contains(t, err.Error(), "/tmp/a")
}

func TestInspectAndCleanupAllowMismatchDeletesSubstitutedButRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	showDir := filepath.Join(root, "Show")
	seasonDir := filepath.Join(showDir, "Season 01")
	require.NoError(t, os.MkdirAll(seasonDir, 0o700))

	epPath := filepath.Join(seasonDir, "Show - S01E01.mkv")
	require.NoError(t, os.WriteFile(epPath, []byte("new content after rewrite"), 0o600))

	scope := &domain.HistoryScope{
		Root:        root,
		MediaRoot:   root,
		PrivateDirs: []string{seasonDir, showDir},
		Paths: []domain.HistoryPath{
			{
				Path: epPath,
				Identity: domain.FileIdentity{
					Size:            99999,
					ModTimeUnixNano: 12345,
				},
			},
		},
	}

	cleaner := historyfs.New()
	require.ErrorIs(t, cleaner.InspectPaths(t.Context(), []domain.HistoryScope{*scope}), domain.ErrHistoryScopeConflict)
	require.NoError(t, cleaner.InspectPathsAllowMismatch(t.Context(), []domain.HistoryScope{*scope}))

	_, err := cleaner.CleanupAllowMismatch(t.Context(), scope)
	require.NoError(t, err)
	_, statErr := os.Stat(epPath)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	_, statDirErr := os.Stat(showDir)
	require.ErrorIs(t, statDirErr, os.ErrNotExist)

	// Symlink must still be rejected even with AllowMismatch.
	target := filepath.Join(root, "real.mkv")
	link := filepath.Join(root, "link.mkv")
	require.NoError(t, os.WriteFile(target, []byte("data"), 0o600))
	require.NoError(t, os.Symlink(target, link))

	symScope := &domain.HistoryScope{
		Root:      root,
		MediaRoot: root,
		Paths:     []domain.HistoryPath{{Path: link}},
	}
	require.ErrorIs(t, cleaner.InspectPathsAllowMismatch(t.Context(), []domain.HistoryScope{*symScope}), domain.ErrHistoryScopeConflict)
	_, err = cleaner.CleanupAllowMismatch(t.Context(), symScope)
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	_, statTargetErr := os.Stat(target)
	require.NoError(t, statTargetErr)

	// Non-existent scope root must not block AllowMismatch inspect/cleanup.
	missingRoot := filepath.Join(root, "already-deleted-root")
	missingFile := filepath.Join(missingRoot, "Show", "Season 01", "Ep1.mkv")
	missingScope := &domain.HistoryScope{
		Root:      missingRoot,
		MediaRoot: missingRoot,
		Paths:     []domain.HistoryPath{{Path: missingFile, Kind: domain.ArtifactRemuxEpisode}},
	}
	require.NoError(t, cleaner.InspectPathsAllowMismatch(t.Context(), []domain.HistoryScope{*missingScope}))
	steps, err := cleaner.CleanupAllowMismatch(t.Context(), missingScope)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Equal(t, domain.HistoryStepAlreadyAbsent, steps[0].Outcome)
}

func TestVerifyRequiresIdentityAndDetectsChanges(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "media", "show.mkv")
	identity := writeFile(t, path, "original")

	cleaner := historyfs.New()
	set, err := cleaner.Verify(t.Context(), &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: path, Kind: domain.ArtifactRemuxEpisode, Identity: identity}},
	})
	require.NoError(t, err)
	require.Len(t, set.Items, 1)
	require.Equal(t, domain.HistoryPathPresent, set.Items[0].State)

	// Нулевая идентичность в Verify отклоняется как mismatch, в отличие от Capture.
	setZero, err := cleaner.Verify(t.Context(), &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: path, Kind: domain.ArtifactRemuxEpisode}},
	})
	require.NoError(t, err)
	require.Equal(t, domain.HistoryPathMismatch, setZero.Items[0].State)
}
