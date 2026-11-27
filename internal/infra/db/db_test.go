package db

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestNewPreparesHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "history")
	store, err := New(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := os.Stat(filepath.Join(dir, "zamazka.db")); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.QueryRow("SELECT COUNT(*) FROM kino").Scan(&count); err != nil {
		t.Fatalf("read migrated history: %v", err)
	}
}

func TestNewRejectsFileAsHistoryDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := New(path, slog.Default())
	if store != nil {
		defer store.Close()
		t.Fatal("opened history using a regular file as its directory")
	}
	var cause *os.PathError
	if !errors.As(err, &cause) || cause.Path != path {
		t.Fatalf("expected filesystem error for %q, got %v", path, err)
	}
}
