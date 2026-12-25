package remuxer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"

	"zamazka/internal/domain"
)

func TestExecuteMissingMKVMergeDoesNotCreateDirectory(t *testing.T) {
	t.Setenv("PATH", "")
	runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	task := &domain.AnimeTask{TargetPath: filepath.Join(t.TempDir(), "media")}

	err := runner.Execute(context.Background(), task)
	if !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "mkvmerge") {
		t.Fatalf("expected mkvmerge lookup failure, got %v", err)
	}
	if _, err := os.Stat(task.TargetPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target directory must not be created, got %v", err)
	}
}

func requirePOSIXShell(t *testing.T) {
	t.Helper()
	const goosWindows = "windows"
	if runtime.GOOS == goosWindows {
		t.Skip("test utilities use POSIX executable scripts")
	}
}

func TestExecuteFoundMKVMergeFailures(t *testing.T) {
	requirePOSIXShell(t)
	for _, tc := range []struct {
		name     string
		body     string
		exitCode int
	}{
		{name: "process failure", body: "#!/bin/sh\nprintf 'broken media' >&2\nexit 23\n", exitCode: 23},
		{name: "launch failure", body: "not an executable format\n", exitCode: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			writeUtility(t, filepath.Join(bin, "mkvmerge"), tc.body)
			t.Setenv("PATH", bin)
			task := &domain.AnimeTask{
				TargetPath: filepath.Join(t.TempDir(), "media"),
				Episodes:   []domain.AnimeEpisode{{EpisodeNum: 1, TargetName: "episode", VideoPath: "input.mkv"}},
			}
			err := New(slog.New(slog.NewTextHandler(io.Discard, nil))).Execute(context.Background(), task)
			if err == nil || !strings.Contains(err.Error(), "mkvmerge execution failed") {
				t.Fatalf("expected execution failure, got %v", err)
			}
			var lookupErr *exec.Error
			if errors.As(err, &lookupErr) || errors.Is(err, exec.ErrNotFound) {
				t.Fatalf("found utility must not be reported as a lookup failure: %v", err)
			}
			var exitErr *exec.ExitError
			if tc.exitCode != 0 {
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.exitCode || !strings.Contains(err.Error(), "broken media") {
					t.Fatalf("process error and output must be preserved: %v", err)
				}
			} else {
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || errors.As(err, &exitErr) {
					t.Fatalf("expected launch error rather than process exit: %v", err)
				}
			}
			if _, err := os.Stat(task.TargetPath); err != nil {
				t.Fatalf("lookup must succeed before execution fails: %v", err)
			}
		})
	}
}

func TestExecuteUsesResolvedPathForEveryEpisode(t *testing.T) {
	requirePOSIXShell(t)
	t.Setenv("PATH", "")
	runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REMUX_TEST_BINARY", testBinary)
	shadowDir, bin := t.TempDir(), t.TempDir()
	shadow := filepath.Join(shadowDir, "mkvmerge")
	t.Setenv("REMUX_TEST_SHADOW", shadow)
	writeUtility(t, filepath.Join(bin, "mkvmerge"), "#!/bin/sh\nexec \"$REMUX_TEST_BINARY\" -test.run='^TestMKVMergeUtilityHelper$' -- mkvmerge-test-helper \"$REMUX_TEST_SHADOW\" \"$@\"\n")
	t.Setenv("PATH", shadowDir+string(os.PathListSeparator)+bin)
	task := &domain.AnimeTask{
		TargetPath: filepath.Join(t.TempDir(), "media"),
		Episodes: []domain.AnimeEpisode{
			{EpisodeNum: 1, TargetName: "episode-1", VideoPath: "input-1.mkv"},
			{EpisodeNum: 2, TargetName: "episode-2", VideoPath: "input-2.mkv"},
		},
	}
	if execErr := runner.Execute(context.Background(), task); execErr != nil {
		t.Fatalf("all episodes must use the initially resolved executable: %v", execErr)
	}
	for _, ep := range task.Episodes {
		data, readErr := os.ReadFile(filepath.Join(task.TargetPath, ep.TargetName+".mkv"))
		if readErr != nil || string(data) != "remuxed" {
			t.Fatalf("missing remuxed episode %d: %q, %v", ep.EpisodeNum, data, readErr)
		}
	}
	// A later Execute must resolve PATH again, rather than cache in New or the runner.
	task.TargetPath = filepath.Join(t.TempDir(), "second-media")
	err = runner.Execute(context.Background(), task)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 24 {
		t.Fatalf("a new execution must run the newly installed shadow utility and exit 24: %v", err)
	}
}

func TestMKVMergeUtilityHelper(t *testing.T) {
	for i, arg := range os.Args {
		if arg != "--" || len(os.Args) <= i+1 || os.Args[i+1] != "mkvmerge-test-helper" {
			continue
		}
		if len(os.Args) <= i+4 || os.Args[i+2] == "" || os.Args[i+3] != "-o" || os.Args[i+4] == "" {
			t.Fatal("missing mkvmerge helper arguments")
		}
		writeUtility(t, os.Args[i+2], "#!/bin/sh\nexit 24\n")
		//nolint:gosec // G703: тестовый аргумент выходного файла из temp-каталога
		if err := os.WriteFile(os.Args[i+4], []byte("remuxed"), 0600); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
}

func TestMKVMergeCancelHelper(t *testing.T) {
	for i, arg := range os.Args {
		if arg != "--" || len(os.Args) <= i+1 || os.Args[i+1] != "mkvmerge-cancel-helper" {
			continue
		}
		if len(os.Args) <= i+5 || os.Args[i+2] == "" || os.Args[i+3] != "-o" || os.Args[i+4] == "" {
			t.Fatal("missing mkvmerge cancel helper arguments")
		}
		//nolint:gosec // G703: тестовый аргумент выходного файла из temp-каталога
		if err := os.WriteFile(os.Args[i+4], []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
		//nolint:gosec // G703: тестовый файл-флаг старта из temp-каталога
		if err := os.WriteFile(os.Args[i+2], []byte("started"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

func writeUtility(t *testing.T, path, body string) {
	t.Helper()
	//nolint:gosec // G306: исполняемый тестовый shell-скрипт требует права 0700
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMKVMergeRunner_CheckAvailable(t *testing.T) {
	t.Run("missing mkvmerge", func(t *testing.T) {
		t.Setenv("PATH", "")
		runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		err := runner.CheckAvailable()
		require.Error(t, err)
		require.ErrorIs(t, err, exec.ErrNotFound)
	})

	t.Run("present mkvmerge", func(t *testing.T) {
		requirePOSIXShell(t)
		bin := t.TempDir()
		writeUtility(t, filepath.Join(bin, "mkvmerge"), "#!/bin/sh\nexit 0\n")
		t.Setenv("PATH", bin)

		runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		require.NoError(t, runner.CheckAvailable())
	})
}

func TestRemuxPlanEpisode_MissingMKVMergeDoesNotCreateTargetDir(t *testing.T) {
	t.Setenv("PATH", "")
	runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	targetDir := filepath.Join(t.TempDir(), "Season 01")

	_, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
		SourceDir:  t.TempDir(),
		TargetDir:  targetDir,
		TargetName: "Frieren - S01E01.mkv",
		VideoPath:  "ep01.mkv",
	})
	require.Error(t, err)
	require.ErrorIs(t, err, exec.ErrNotFound)

	_, statErr := os.Stat(targetDir)
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestRemuxPlanEpisode_PassesTrackMetadataFontsAndConvertedSubtitles(t *testing.T) {
	requirePOSIXShell(t)

	sourceDir := t.TempDir()
	targetDir := filepath.Join(t.TempDir(), "Frieren", "Season 01")
	tempSubDir := t.TempDir()
	bin := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args.txt")

	videoRel := filepath.Join("video", "ep01.mkv")
	audioRel := filepath.Join("Audio", "AniDUB", "01.mka")
	utf8SubRel := filepath.Join("Subs", "Commie", "01.ass")
	cp1251SubRel := filepath.Join("Subs", "SHIZA", "01.ass")
	ttfRel := filepath.Join("Fonts", "font1.ttf")
	otfRel := filepath.Join("Fonts", "font2.otf")

	for _, rel := range []string{videoRel, audioRel, utf8SubRel, cp1251SubRel, ttfRel, otfRel} {
		full := filepath.Join(sourceDir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0750))
		require.NoError(t, os.WriteFile(full, []byte("placeholder"), 0600))
	}

	utf8SubContent := []byte("[Script Info]\nTitle: UTF-8 Subs\n")
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, utf8SubRel), utf8SubContent, 0600))

	cp1251SubContent, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Русские субтитры"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, cp1251SubRel), cp1251SubContent, 0600))

	// Фейковый mkvmerge сохраняет переданные аргументы по одному на строку и пишет валидный EBML-файл в -o.
	script := "#!/bin/sh\n" +
		"out=''\n" +
		"prev=''\n" +
		": > \"$REMUX_ARGS_FILE\"\n" +
		"for a in \"$@\"; do\n" +
		"  printf '%s\\n' \"$a\" >> \"$REMUX_ARGS_FILE\"\n" +
		"  if [ \"$prev\" = \"-o\" ]; then out=\"$a\"; fi\n" +
		"  prev=\"$a\"\n" +
		"done\n" +
		"printf '\\x1a\\x45\\xdf\\xa3remuxed-mkv' > \"$out\"\n" +
		"exit 0\n"
	writeUtility(t, filepath.Join(bin, "mkvmerge"), script)
	t.Setenv("PATH", bin)
	t.Setenv("REMUX_ARGS_FILE", argsFile)

	runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	out, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
		SourceDir:  sourceDir,
		TargetDir:  targetDir,
		TargetName: "Frieren - S01E01.mkv",
		VideoPath:  videoRel,
		Tracks: []domain.AnimeEpisodeTrackPlan{
			{
				Kind:       domain.AnimeTrackKindAudio,
				Group:      "AniDUB",
				Language:   "ru",
				SourcePath: audioRel,
			},
			{
				Kind:       domain.AnimeTrackKindSubtitles,
				Group:      "Commie",
				Language:   "en",
				SourcePath: utf8SubRel,
			},
			{
				Kind:       domain.AnimeTrackKindSubtitles,
				Group:      "SHIZA",
				Language:   "ru",
				SourcePath: cp1251SubRel,
			},
		},
		FontPaths:  []string{ttfRel, otfRel, "Fonts/readme.txt"},
		TempSubDir: tempSubDir,
	})
	require.NoError(t, err)

	expectedFinal := filepath.Join(targetDir, "Frieren - S01E01.mkv")
	require.Equal(t, expectedFinal, out.FinalPath)
	require.Equal(t, int64(len([]byte{0x1a, 0x45, 0xdf, 0xa3})+len("remuxed-mkv")), out.FileSize)

	// Итоговый файл существует, временные *.tmp удалены.
	finalBytes := mustReadTestFile(t, expectedFinal)
	require.Equal(t, append([]byte{0x1a, 0x45, 0xdf, 0xa3}, []byte("remuxed-mkv")...), finalBytes)
	leftoverTmps, globErr := filepath.Glob(filepath.Join(targetDir, "*.tmp"))
	require.NoError(t, globErr)
	require.Empty(t, leftoverTmps)

	// Проверяем перекодированные субтитры во временном каталоге и неизменность исходников.
	convertedSubPath := filepath.Join(tempSubDir, "SHIZA+2", "01.ass")
	convertedBytes := mustReadTestFile(t, convertedSubPath)
	require.True(t, utf8.Valid(convertedBytes))
	require.Equal(t, "Русские субтитры", string(convertedBytes))

	origCP1251 := mustReadTestFile(t, filepath.Join(sourceDir, cp1251SubRel))
	require.Equal(t, cp1251SubContent, origCP1251)

	// Чистый UTF-8 файл Commie не копировался в tempSubDir.
	_, commieCopyErr := os.Stat(filepath.Join(tempSubDir, "Commie+1"))
	require.ErrorIs(t, commieCopyErr, os.ErrNotExist)

	argsRaw := mustReadTestFile(t, argsFile)
	gotArgs := strings.Split(strings.TrimSuffix(string(argsRaw), "\n"), "\n")
	require.GreaterOrEqual(t, len(gotArgs), 2)
	require.Equal(t, "-o", gotArgs[0])
	actualTmp := gotArgs[1]
	require.NotEqual(t, expectedFinal+".tmp", actualTmp)
	matchedTmp, matchErr := filepath.Match(filepath.Join(targetDir, "Frieren - S01E01.mkv.*.tmp"), actualTmp)
	require.NoError(t, matchErr)
	require.True(t, matchedTmp, "unexpected temp output path %q", actualTmp)
	wantArgs := []string{
		"-o", actualTmp,
		filepath.Join(sourceDir, videoRel),
		"--language", "0:rus",
		"--track-name", "0:AniDUB",
		filepath.Join(sourceDir, audioRel),
		"--language", "0:eng",
		"--track-name", "0:Commie",
		filepath.Join(sourceDir, utf8SubRel),
		"--language", "0:rus",
		"--track-name", "0:SHIZA",
		convertedSubPath,
		"--attachment-mime-type", "application/x-truetype-font",
		"--attach-file", filepath.Join(sourceDir, ttfRel),
		"--attachment-mime-type", "application/vnd.ms-opentype",
		"--attach-file", filepath.Join(sourceDir, otfRel),
	}
	require.Equal(t, wantArgs, gotArgs)
}

func TestRemuxPlanEpisode_ExitCode1WarningHandling(t *testing.T) {
	requirePOSIXShell(t)

	t.Run("accepts exit code 1 with valid EBML header and logs warning", func(t *testing.T) {
		bin := t.TempDir()
		targetDir := t.TempDir()
		sourceDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0600))

		script := "#!/bin/sh\n" +
			"printf '\\x1a\\x45\\xdf\\xa3ok' > \"$2\"\n" +
			"printf 'minor warning\\n' >&2\n" +
			"exit 1\n"
		writeUtility(t, filepath.Join(bin, "mkvmerge"), script)
		t.Setenv("PATH", bin)

		var logBuf syncBuffer
		runner := New(slog.New(slog.NewTextHandler(&logBuf, nil)))
		out, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
			SourceDir:  sourceDir,
			TargetDir:  targetDir,
			TargetName: "Show - S01E01.mkv",
			VideoPath:  "ep01.mkv",
		})
		require.NoError(t, err)
		require.Equal(t, filepath.Join(targetDir, "Show - S01E01.mkv"), out.FinalPath)
		require.Equal(t, int64(6), out.FileSize)
		require.Contains(t, logBuf.String(), "level=WARN")
		leftoverTmps, globErr := filepath.Glob(filepath.Join(targetDir, "*.tmp"))
		require.NoError(t, globErr)
		require.Empty(t, leftoverTmps)
	})

	for _, tc := range []struct {
		name   string
		script string
	}{
		{
			name:   "invalid EBML header",
			script: "#!/bin/sh\nprintf 'not-ebml' > \"$2\"\nexit 1\n",
		},
		{
			name:   "empty file",
			script: "#!/bin/sh\n: > \"$2\"\nexit 1\n",
		},
		{
			name:   "missing output file",
			script: "#!/bin/sh\nexit 1\n",
		},
	} {
		t.Run("rejects exit code 1 with "+tc.name, func(t *testing.T) {
			bin := t.TempDir()
			targetDir := t.TempDir()
			sourceDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0600))

			finalPath := filepath.Join(targetDir, "Show - S01E01.mkv")
			require.NoError(t, os.WriteFile(finalPath, []byte("previous-good"), 0600))

			writeUtility(t, filepath.Join(bin, "mkvmerge"), tc.script)
			t.Setenv("PATH", bin)

			runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
			_, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
				SourceDir:  sourceDir,
				TargetDir:  targetDir,
				TargetName: "Show - S01E01.mkv",
				VideoPath:  "ep01.mkv",
			})
			require.Error(t, err)

			// Временный файл зачищен, прежний готовый файл не испорчен.
			tmpMatches, globErr := filepath.Glob(filepath.Join(targetDir, "*.tmp"))
			require.NoError(t, globErr)
			require.Empty(t, tmpMatches)
			gotFinal := mustReadTestFile(t, finalPath)
			require.Equal(t, []byte("previous-good"), gotFinal)
		})
	}
}

func TestRemuxPlanEpisode_FailureAndCancelCleanUpTmp(t *testing.T) {
	requirePOSIXShell(t)

	t.Run("fatal exit code removes tmp and preserves existing final", func(t *testing.T) {
		bin := t.TempDir()
		targetDir := t.TempDir()
		sourceDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0600))

		finalPath := filepath.Join(targetDir, "Show - S01E01.mkv")
		require.NoError(t, os.WriteFile(finalPath, []byte("intact"), 0600))

		script := "#!/bin/sh\nprintf 'partial' > \"$2\"\nprintf 'disk full' >&2\nexit 2\n"
		writeUtility(t, filepath.Join(bin, "mkvmerge"), script)
		t.Setenv("PATH", bin)

		runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
			SourceDir:  sourceDir,
			TargetDir:  targetDir,
			TargetName: "Show - S01E01.mkv",
			VideoPath:  "ep01.mkv",
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "disk full")

		tmpMatches, globErr := filepath.Glob(filepath.Join(targetDir, "*.tmp"))
		require.NoError(t, globErr)
		require.Empty(t, tmpMatches)
		gotFinal := mustReadTestFile(t, finalPath)
		require.Equal(t, []byte("intact"), gotFinal)
	})

	t.Run("context cancellation terminates process and removes tmp", func(t *testing.T) {
		testBinary, err := os.Executable()
		require.NoError(t, err)

		bin := t.TempDir()
		targetDir := t.TempDir()
		sourceDir := t.TempDir()
		startedFlag := filepath.Join(t.TempDir(), "started")
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0600))

		script := "#!/bin/sh\n" +
			"exec \"$REMUX_TEST_BINARY\" -test.run='^TestMKVMergeCancelHelper$' -- mkvmerge-cancel-helper \"$REMUX_STARTED_FLAG\" \"$@\"\n"
		writeUtility(t, filepath.Join(bin, "mkvmerge"), script)
		t.Setenv("PATH", bin)
		t.Setenv("REMUX_TEST_BINARY", testBinary)
		t.Setenv("REMUX_STARTED_FLAG", startedFlag)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		runner := New(slog.New(slog.NewTextHandler(io.Discard, nil)))
		done := make(chan struct{})
		var remuxErr error

		go func() {
			defer close(done)
			_, remuxErr = runner.RemuxPlanEpisode(ctx, &PlanEpisodeInput{
				SourceDir:  sourceDir,
				TargetDir:  targetDir,
				TargetName: "Show - S01E01.mkv",
				VideoPath:  "ep01.mkv",
			})
		}()

		require.Eventually(t, func() bool {
			_, err := os.Stat(startedFlag)
			return err == nil
		}, 5*time.Second, 20*time.Millisecond)

		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("remux goroutine did not finish after cancel")
		}

		require.Error(t, remuxErr)
		require.ErrorIs(t, remuxErr, context.Canceled)

		finalPath := filepath.Join(targetDir, "Show - S01E01.mkv")
		_, finalErr := os.Stat(finalPath)
		require.ErrorIs(t, finalErr, os.ErrNotExist)
		tmpMatches, globErr := filepath.Glob(filepath.Join(targetDir, "*.tmp"))
		require.NoError(t, globErr)
		require.Empty(t, tmpMatches)
	})

	t.Run("nil input and auto temp dir with implicit mkv extension", func(t *testing.T) {
		runner := New(nil)
		_, nilErr := runner.RemuxPlanEpisode(context.Background(), nil)
		require.Error(t, nilErr)

		bin := t.TempDir()
		targetDir := t.TempDir()
		sourceDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "ep01.mkv"), []byte("video"), 0600))
		cp1251Sub, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Авто-каталог"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "01.ass"), cp1251Sub, 0600))

		script := "#!/bin/sh\n" +
			"printf '\\x1a\\x45\\xdf\\xa3ok' > \"$2\"\n" +
			"exit 0\n"
		writeUtility(t, filepath.Join(bin, "mkvmerge"), script)
		t.Setenv("PATH", bin)

		out, err := runner.RemuxPlanEpisode(context.Background(), &PlanEpisodeInput{
			SourceDir:  sourceDir,
			TargetDir:  targetDir,
			TargetName: "Show - S01E01",
			VideoPath:  "ep01.mkv",
			Tracks: []domain.AnimeEpisodeTrackPlan{
				{
					Kind:       domain.AnimeTrackKindSubtitles,
					Group:      "Group",
					Language:   "ru",
					SourcePath: "01.ass",
				},
			},
		})
		require.NoError(t, err)
		require.Equal(t, filepath.Join(targetDir, "Show - S01E01.mkv"), out.FinalPath)
		_, statErr := os.Stat(out.FinalPath)
		require.NoError(t, statErr)
	})
}

func TestResolveSourcePathNormalizesBackslashes(t *testing.T) {
	t.Parallel()

	got := resolveSourcePath(filepath.Join("tmp", "raw"), `Show\RUS Subs\01.ass`)
	require.Equal(t, filepath.Join("tmp", "raw", "Show", "RUS Subs", "01.ass"), got)
}
