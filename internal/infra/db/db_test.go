package db

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNewPreparesHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "history")
	store, err := New(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := os.Stat(filepath.Join(dir, "zamazka.db")); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM kino").Scan(&count); err != nil {
		t.Fatalf("read migrated history: %v", err)
	}
	if count != 0 {
		t.Fatalf("readiness check left %d history rows", count)
	}
	if _, err := store.ExecContext(t.Context(), `INSERT INTO kino (id, torrent_hash, title, mode, save_path)
		VALUES ('first', 'hash', 'Title', 'manual', '/media')`); err != nil {
		t.Fatalf("write migrated history: %v", err)
	}
}

func TestNewRejectsFileAsHistoryDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := New(path, slog.Default())
	if store != nil {
		_ = store.Close()
		t.Fatal("opened history using a regular file as its directory")
	}
	var cause *os.PathError
	if !errors.As(err, &cause) || cause.Path != path {
		t.Fatalf("expected filesystem error for %q, got %v", path, err)
	}
}

func TestNewReopensHistory(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, execErr := store.ExecContext(t.Context(), `INSERT INTO kino (id, torrent_hash, title, mode, save_path)
		VALUES ('existing', 'hash', 'Saved title', 'manual', '/media')`); execErr != nil {
		_ = store.Close()
		t.Fatal(execErr)
	}
	if closeErr := store.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	store, err = New(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var title string
	if err := store.QueryRowContext(t.Context(), "SELECT title FROM kino WHERE id = 'existing'").Scan(&title); err != nil || title != "Saved title" {
		t.Fatalf("reopened history: title=%q, error=%v", title, err)
	}
	if _, err := store.ExecContext(t.Context(), "UPDATE kino SET title = 'Updated' WHERE id = 'existing'"); err != nil {
		t.Fatalf("write reopened history: %v", err)
	}
	var count int
	if err := store.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration versions: count=%d, error=%v", count, err)
	}
}

func openFixtureDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestMigrationsRollBackWhenVersionWriteFails(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "fixture.db"))
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE TRIGGER reject_version BEFORE INSERT ON schema_migrations
	BEGIN SELECT RAISE(ABORT, 'version write denied'); END;`); err != nil {
		t.Fatal(err)
	}
	err := applyMigrations(db)
	if err == nil || !strings.Contains(err.Error(), "version write denied") {
		t.Fatalf("expected version write failure, got %v", err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE name IN ('kino', 'serial', 'anime')").Scan(&count); err != nil || count != 0 {
		t.Fatalf("migration DDL survived rollback: count=%d, error=%v", count, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("version survived rollback: count=%d, error=%v", count, err)
	}
	if _, err := db.ExecContext(t.Context(), "DROP TRIGGER reject_version"); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(db); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
}

type unreadableMigrationFS struct {
	fs.FS
	err error
}

func (f unreadableMigrationFS) Open(name string) (fs.File, error) {
	if strings.HasSuffix(name, ".sql") {
		return nil, f.err
	}
	return f.FS.Open(name)
}

func TestMigrationsPreserveReadError(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "fixture.db"))
	cause := errors.New("migration read denied")
	err := applyMigrationsFrom(db, unreadableMigrationFS{FS: migrationFS, err: cause})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "001_init.up.sql") {
		t.Fatalf("expected contextual migration read error, got %v", err)
	}
}

func TestMigrationsPreserveSQLFailureAndRollBack(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "fixture.db"))
	source := fstest.MapFS{
		"migrations/001_broken.up.sql": &fstest.MapFile{Data: []byte("CREATE TABLE partial (id INTEGER); INSERT INTO missing_table VALUES (1);")},
	}
	err := applyMigrationsFrom(db, source)
	if err == nil || !strings.Contains(err.Error(), "001_broken.up.sql") || !strings.Contains(err.Error(), "missing_table") {
		t.Fatalf("expected contextual SQL error, got %v", err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sqlite_master WHERE name = 'partial'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial SQL survived rollback: count=%d, error=%v", count, err)
	}
}

func TestWriteReadinessRejectsReadOnlySQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	writable := openFixtureDB(t, path)
	if err := applyMigrations(writable); err != nil {
		t.Fatal(err)
	}
	if err := writable.Close(); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db := openFixtureDB(t, uri.String())
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(db); err != nil {
		t.Fatalf("read-only current schema should not require migration writes: %v", err)
	}
	err := checkWritable(context.Background(), db)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "readonly") {
		t.Fatalf("expected SQLite read-only write refusal, got %v", err)
	}
	if err := initializeDB(context.Background(), db); err == nil {
		t.Fatal("initialized a read-only history database")
	}
	if err := db.PingContext(t.Context()); err == nil {
		t.Fatal("failed initialization left the database open")
	}
}

func TestWriteReadinessReleasesTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	db := openFixtureDB(t, path)
	if err := applyMigrations(db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "PRAGMA main.user_version = 37"); err != nil {
		t.Fatal(err)
	}
	if err := checkWritable(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var userVersion int
	if err := db.QueryRowContext(t.Context(), "PRAGMA main.user_version").Scan(&userVersion); err != nil || userVersion != 37 {
		t.Fatalf("readiness changed user_version: version=%d, error=%v", userVersion, err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM kino) +
		(SELECT COUNT(*) FROM serial) + (SELECT COUNT(*) FROM anime) +
		(SELECT COUNT(*) FROM schema_migrations)`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("readiness added service rows: count=%d, error=%v", count, err)
	}
	other := openFixtureDB(t, path)
	if _, err := other.ExecContext(t.Context(), "INSERT INTO schema_migrations (version) VALUES (2)"); err != nil {
		t.Fatalf("readiness check retained a write lock: %v", err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("readiness check retained a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	// Consumer transactions remain deferred: another connection can still write.
	if _, err := other.ExecContext(t.Context(), "DELETE FROM schema_migrations WHERE version = 2"); err != nil {
		t.Fatalf("changed consumer transaction locking: %v", err)
	}
}

func TestInitializeDBClosesAfterPingFailure(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "history.db"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := initializeDB(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled ping, got %v", err)
	}
	if err := db.PingContext(t.Context()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("failed initialization left the database open: %v", err)
	}
}

func TestNewRejectsMigrationFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "zamazka.db")
	fixture := openFixtureDB(t, path)
	if _, err := fixture.ExecContext(t.Context(), `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY);
		CREATE TRIGGER reject_version BEFORE INSERT ON schema_migrations
		BEGIN SELECT RAISE(ABORT, 'version write denied'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := New(dir, slog.Default())
	if store != nil {
		_ = store.Close()
		t.Fatal("returned history after migration failure")
	}
	if err == nil || !strings.Contains(err.Error(), "version write denied") {
		t.Fatalf("lost migration failure: %v", err)
	}
	db := openFixtureDB(t, path)
	if err := initializeDB(context.Background(), db); err == nil || !strings.Contains(err.Error(), "version write denied") {
		t.Fatalf("expected migration failure, got %v", err)
	}
	if err := db.PingContext(t.Context()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("migration failure left database open: %v", err)
	}
}

func TestNewRejectsUnwritableJournalDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix directory permissions")
	}
	dir := t.TempDir()
	path := prepareDeleteJournalSQLite(t, dir)
	//nolint:gosec // G302: для проверки отказа записи SQLite-журнала требуется read-only каталог 0500
	if chmodErr := os.Chmod(dir, 0500); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	t.Cleanup(func() {
		//nolint:gosec // G302: восстановление прав каталога теста 0700 для очистки t.TempDir()
		if restoreErr := os.Chmod(dir, 0700); restoreErr != nil {
			t.Errorf("restore directory permissions: %v", restoreErr)
		}
	})
	probe := filepath.Join(dir, "permission-probe")
	if writeErr := os.WriteFile(probe, nil, 0600); writeErr == nil {
		if removeErr := os.Remove(probe); removeErr != nil {
			t.Fatal(removeErr)
		}
		t.Skip("directory write permission is bypassed, for example when running as root")
	} else if !os.IsPermission(writeErr) {
		t.Fatalf("unexpected directory write error: %v", writeErr)
	}
	db := openFixtureDB(t, path)
	var count int
	if queryErr := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM kino").Scan(&count); queryErr != nil {
		t.Fatalf("existing history must remain readable: %v", queryErr)
	}
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	store, err := New(dir, slog.Default())
	if store != nil {
		_ = store.Close()
		t.Fatal("opened history without permission to create its SQLite journal")
	}
	if err == nil || !strings.Contains(err.Error(), "history database is not writable") {
		t.Fatalf("expected history write readiness failure, got %v", err)
	}
}

func prepareDeleteJournalSQLite(t *testing.T, dir string) string {
	t.Helper()
	store, err := New(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, execErr := store.ExecContext(t.Context(), "PRAGMA journal_mode = DELETE"); execErr != nil {
		_ = store.Close()
		t.Fatal(execErr)
	}
	if closeErr := store.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	path := filepath.Join(dir, "zamazka.db")
	if chmodErr := os.Chmod(path, 0600); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	return path
}
