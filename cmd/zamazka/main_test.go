package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"zamazka/internal/infra/config"
)

func TestRunReturnsLogDirectoryError(t *testing.T) {
	dir := t.TempDir()
	history := filepath.Join(dir, "history")
	if err := os.WriteFile(history, nil, 0600); err != nil {
		t.Fatal(err)
	}
	defaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	contents := append([]byte(fmt.Sprintf("LOG_FILE = %q\n", filepath.Join(history, "app.log"))), defaults...)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), contents, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	err = run(t.Context())
	var cause *os.PathError
	if !errors.As(err, &cause) || cause.Path != history {
		t.Fatalf("expected filesystem error for %q, got %v", history, err)
	}
}

func TestRunStopsOnInvalidConfigBeforeOpeningHistoryOrConnecting(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	dir := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	path := filepath.Join(dir, "config.toml")
	defaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	valid := string(defaults)
	invalid := strings.Replace(valid, `target_dir = "./media/anime"`, `target_dir = ""`, 1)
	if invalid == valid {
		t.Fatal("could not invalidate the anime target directory in the fixture")
	}
	fixture := fmt.Sprintf("LOG_FILE = %q\n", filepath.Join(history, "app.log")) + invalid
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	t.Setenv("QBIT_ADDRESS", server.URL)
	for _, name := range []string{"WEB_PORT", "QBIT_USERNAME", "QBIT_PASSWORD"} {
		t.Setenv(name, "")
	}

	var loadErr *config.LoadError
	if err := run(t.Context()); !errors.As(err, &loadErr) || loadErr.Stage != config.StageValidate || loadErr.Key != "anime_processing.target_dir" || loadErr.Source != path {
		t.Fatal("startup must report the invalid target directory in the selected config")
	}
	if _, err := os.Lstat(history); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup must not prepare history on a configuration error: lstat returned %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("startup made %d requests to qBittorrent with invalid settings", got)
	}
}
