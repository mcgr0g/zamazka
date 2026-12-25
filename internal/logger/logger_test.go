package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestInitExplicitSettings(t *testing.T) {
	file := filepath.Join(t.TempDir(), "application.log")
	t.Setenv("ZAMAZKA_LOG_LEVEL_GLOBAL", "ERROR")
	t.Setenv("ZAMAZKA_LOG_FILE", filepath.Join(t.TempDir(), "ignored.log"))
	closer, err := Init("WARN", file, map[string]string{"worker": "DEBUG", "quiet": "ERROR", "empty": ""})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	New("worker").Debug("module override")
	New("ordinary").Info("filtered global")
	New("ordinary").Warn("global threshold")
	New("quiet").Warn("filtered module")
	New("empty").Info("empty override")
	//nolint:gosec // G304: файл лога в t.TempDir()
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

func TestInitFailurePreservesPreviousState(t *testing.T) {
	dir := t.TempDir()
	validFile := filepath.Join(dir, "valid.log")
	closer, err := Init("INFO", validFile, map[string]string{"worker": "DEBUG"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })

	blocker := filepath.Join(dir, "blocker")
	if writeErr := os.WriteFile(blocker, nil, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	badFile := filepath.Join(blocker, "cannot-create.log")
	badCloser, initErr := Init("ERROR", badFile, map[string]string{"worker": "ERROR"})
	if initErr == nil {
		_ = badCloser.Close()
		t.Fatal("expected Init error for invalid log path")
	}

	New("worker").Debug("kept debug")
	New("ordinary").Info("kept info")
	//nolint:gosec // G304: validFile в t.TempDir()
	data, err := os.ReadFile(validFile)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "kept debug") || !strings.Contains(content, "kept info") {
		t.Fatalf("failed Init corrupted previous logger state: %q", content)
	}
}

func TestConcurrentInitAndNew(t *testing.T) {
	file := filepath.Join(t.TempDir(), "concurrent.log")
	initialCloser, err := Init("INFO", file, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = initialCloser.Close() })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 50 {
			c, initErr := Init("DEBUG", file, map[string]string{"worker": "DEBUG"})
			if initErr != nil {
				t.Errorf("concurrent Init failed: %v", initErr)
				return
			}
			_ = c.Close()
		}
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			l := New("worker")
			l.Debug("concurrent log")
		}
	}()
	wg.Wait()
}
