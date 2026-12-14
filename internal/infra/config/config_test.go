package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"zamazka/internal/logger"
)

func TestLoadLoggingFromSelectedTOML(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    string
		level   string
		modules map[string]string
	}{
		{"explicit", "LoG_LeVeL_GlObAl = 'WARN'\nLOG_FILE = 'selected.log'\nLOG_LEVEL_WORKER = 'DEBUG'\nLOG_LEVEL_QBIT = 'ERROR'\nLOG_LEVEL_EMPTY = ''\n", "WARN", map[string]string{"worker": "DEBUG", "qbit": "ERROR", "empty": ""}},
		{"missing", "", "", map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			history := filepath.Join(t.TempDir(), "history")
			logFile := filepath.Join(history, "selected.log")
			t.Setenv("CONFIG_DIR", dir)
			t.Setenv("DATA_DIR", history)
			t.Setenv("ZAMAZKA_LOG_LEVEL_GLOBAL", "ERROR")
			t.Setenv("ZAMAZKA_LOG_FILE", "ignored.log")
			t.Setenv("ZAMAZKA_LOG_LEVEL_WORKER", "ERROR")
			keys := strings.ReplaceAll(tc.keys, "'selected.log'", fmt.Sprintf("%q", logFile))
			fixture := keys + string(defaultConfigFile)
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(fixture), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			wantFile := ""
			if tc.keys != "" {
				wantFile = logFile
			}
			if cfg.Logging.Level != tc.level || cfg.Logging.File != wantFile || !reflect.DeepEqual(cfg.Logging.ModuleLevels, tc.modules) {
				t.Fatalf("logging settings differ from selected TOML: %#v", cfg.Logging)
			}
			if _, ok := cfg.Logging.ModuleLevels["qbittorrent"]; ok {
				t.Fatal("LOG_LEVEL_QBIT must not alias qbittorrent")
			}
			if tc.keys != "" {
				assertSelectedLogRecords(t, cfg, logFile)
			}
		})
	}
}

func assertSelectedLogRecords(t *testing.T, cfg *Config, logFile string) {
	t.Helper()
	closer, err := logger.Init(cfg.Logging.Level, cfg.Logging.File, cfg.Logging.ModuleLevels)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	logger.New("worker").Debug("selected module")
	logger.New("ordinary").Info("filtered global")
	logger.New("ordinary").Warn("selected global")
	logger.New("qbittorrent").Warn("no alias")
	logger.New("qbit").Warn("filtered module")
	//nolint:gosec // G304: logFile создан в t.TempDir()
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 3 || !strings.Contains(string(data), "selected module") || !strings.Contains(string(data), "selected global") || !strings.Contains(string(data), "no alias") {
		t.Fatalf("unexpected selected-source log records: %s", data)
	}
}

func TestLoadLeavesHistoryDirectoryAbsent(t *testing.T) {
	dir := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), defaultConfigFile, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Data.Dir != history {
		t.Fatalf("history directory = %q, want %q", cfg.Data.Dir, history)
	}
	if _, err := os.Stat(history); !os.IsNotExist(err) {
		t.Fatalf("history directory must remain absent after Load: stat error = %v", err)
	}
}
