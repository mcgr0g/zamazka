package logger

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestNewManagerExplicitSettings(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "application.log")
	mgr, err := NewManager("WARN", file, map[string]string{"worker": "DEBUG", "quiet": "ERROR", "empty": ""})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	mgr.Logger("worker").Debug("module override")
	mgr.Logger("ordinary").Info("filtered global")
	mgr.Logger("ordinary").Warn("global threshold")
	mgr.Logger("quiet").Warn("filtered module")
	mgr.Logger("empty").Info("empty override")

	//nolint:gosec // G304: файл лога создан в t.TempDir()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d records, want 3", len(lines))
	}
	for i, want := range []struct{ level, module, message string }{
		{"DEBUG", "worker", "module override"},
		{"WARN", "ordinary", "global threshold"},
		{"INFO", "empty", "empty override"},
	} {
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &record); err != nil {
			t.Fatal(err)
		}
		if record["level"] != want.level || record["module"] != want.module || record["msg"] != want.message || record["time"] == nil || len(record) != 4 {
			t.Fatalf("unexpected JSON record: %v", record)
		}
	}
}

func TestNewManagerInvalidPathReturnsError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if writeErr := os.WriteFile(blocker, nil, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	badFile := filepath.Join(blocker, "cannot-create.log")
	mgr, err := NewManager("ERROR", badFile, map[string]string{"worker": "ERROR"})
	if err == nil {
		_ = mgr.Close()
		t.Fatal("expected NewManager error for invalid log path")
	}
}

func TestParallelManagersIsolated(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.log")
	fileB := filepath.Join(dir, "b.log")

	mgrA, err := NewManager("INFO", fileA, map[string]string{"worker": "DEBUG"})
	if err != nil {
		t.Fatal(err)
	}
	mgrB, err := NewManager("ERROR", fileB, nil)
	if err != nil {
		_ = mgrA.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgrB.Close() })

	mgrA.Logger("worker").Debug("only in A")
	if closeErr := mgrA.Close(); closeErr != nil {
		t.Fatalf("close mgrA: %v", closeErr)
	}
	// Повторный Close безопасен, а новый логгер закрытого менеджера не пишет в закрытый файл.
	if closeErr := mgrA.Close(); closeErr != nil {
		t.Fatalf("second close mgrA: %v", closeErr)
	}
	mgrA.Logger("worker").Error("after close dropped")

	mgrB.Logger("worker").Error("only in B")

	//nolint:gosec // G304: тестовые файлы в t.TempDir()
	rawA, err := os.ReadFile(fileA)
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G304: тестовые файлы в t.TempDir()
	rawB, err := os.ReadFile(fileB)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawA), "only in A") || strings.Contains(string(rawA), "only in B") || strings.Contains(string(rawA), "after close dropped") {
		t.Fatalf("unexpected logA content: %q", string(rawA))
	}
	if !strings.Contains(string(rawB), "only in B") || strings.Contains(string(rawB), "only in A") {
		t.Fatalf("unexpected logB content: %q", string(rawB))
	}
}

func TestManagerSetLevelDynamic(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "dynamic.log")
	mgr, err := NewManager("WARN", file, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	worker := mgr.Logger("worker")
	workerUpper := mgr.Logger("Worker")
	worker.Debug("before change")
	workerUpper.Debug("upper before change")
	mgr.SetLevel("worker", slog.LevelDebug)
	worker.Debug("after change")
	workerUpper.Debug("upper after change")

	//nolint:gosec // G304: файл лога создан в t.TempDir()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Contains(content, "before change") || !strings.Contains(content, "after change") || !strings.Contains(content, "upper after change") {
		t.Fatalf("unexpected dynamic log content: %q", content)
	}
}

func TestManagerCloseRedirectsExistingLoggersConcurrently(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "concurrent_close.log")
	mgr, err := NewManager("INFO", file, nil)
	if err != nil {
		t.Fatal(err)
	}

	worker := mgr.Logger("worker")
	appLog := mgr.Logger("app")

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 100 {
			worker.Info("worker tick")
		}
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			appLog.Warn("app tick")
		}
	}()
	go func() {
		defer wg.Done()
		if closeErr := mgr.Close(); closeErr != nil {
			t.Errorf("close manager: %v", closeErr)
		}
	}()
	wg.Wait()

	worker.Error("must not appear")
	appLog.Error("must not appear")

	//nolint:gosec // G304: файл лога создан в t.TempDir()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "must not appear") {
		t.Fatalf("existing logger wrote after Close: %q", string(data))
	}
}

func TestManagerConcurrentLoggerAndSetLevel(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "concurrent.log")
	mgr, err := NewManager("INFO", file, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			mgr.SetLevel("worker", slog.LevelDebug)
			mgr.SetLevel("worker", slog.LevelWarn)
		}
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			mgr.Logger("worker").Debug("concurrent log")
		}
	}()
	wg.Wait()
}
