package logger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
