package remuxer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

func TestExecuteFoundMKVMergeFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test utilities use POSIX executable scripts")
	}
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
	if runtime.GOOS == "windows" {
		t.Skip("test utilities use POSIX executable scripts")
	}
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

func writeUtility(t *testing.T, path, body string) {
	t.Helper()
	//nolint:gosec // G306: исполняемый тестовый shell-скрипт требует права 0700
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}
