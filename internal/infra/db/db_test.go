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

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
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
	err := applyMigrations(t.Context(), db)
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
	if err := applyMigrations(t.Context(), db); err != nil {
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
	err := applyMigrationsFrom(t.Context(), db, unreadableMigrationFS{FS: migrationFS, err: cause})
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "001_init.up.sql") {
		t.Fatalf("expected contextual migration read error, got %v", err)
	}
}

func TestMigrationsPreserveSQLFailureAndRollBack(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "fixture.db"))
	source := fstest.MapFS{
		"migrations/001_broken.up.sql": &fstest.MapFile{Data: []byte("CREATE TABLE partial (id INTEGER); INSERT INTO missing_table VALUES (1);")},
	}
	err := applyMigrationsFrom(t.Context(), db, source)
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
	if err := applyMigrations(t.Context(), writable); err != nil {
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
	if err := applyMigrations(t.Context(), db); err != nil {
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
	if err := applyMigrations(t.Context(), db); err != nil {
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

func TestNewInitializesAnimeOrphanedPartialIndex(t *testing.T) {
	store, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var indexSQL string
	err = store.QueryRowContext(t.Context(),
		"SELECT sql FROM sqlite_master WHERE type = 'index' AND tbl_name = 'anime' AND name = 'idx_anime_orphaned'",
	).Scan(&indexSQL)
	require.NoError(t, err)
	require.Contains(t, indexSQL, "WHERE orphaned = 1")
}

func TestNewInitializesAnimeRemuxEpisodesTable(t *testing.T) {
	store, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	var tableCount int
	err = store.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'anime_remux_episodes'",
	).Scan(&tableCount)
	require.NoError(t, err)
	require.Equal(t, 1, tableCount)

	var indexCount int
	err = store.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_anime_remux_episodes_hash'",
	).Scan(&indexCount)
	require.NoError(t, err)
	require.Equal(t, 1, indexCount)

	_, err = store.ExecContext(t.Context(), `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint
	) VALUES ('h-init', 1, 'Show - S01E01.mkv', '/media/Show - S01E01.mkv', 'ep01.mkv', 'fp-1')`)
	require.NoError(t, err)

	var audioJSON, subJSON, fontJSON, completedAt string
	var fileSize int64
	err = store.QueryRowContext(t.Context(), `SELECT audio_paths_json, subtitle_paths_json, font_paths_json, file_size, completed_at
		FROM anime_remux_episodes WHERE torrent_hash = 'h-init' AND episode_number = 1`).
		Scan(&audioJSON, &subJSON, &fontJSON, &fileSize, &completedAt)
	require.NoError(t, err)
	require.Equal(t, "[]", audioJSON)
	require.Equal(t, "[]", subJSON)
	require.Equal(t, "[]", fontJSON)
	require.Equal(t, int64(0), fileSize)
	require.NotEmpty(t, completedAt)

	_, err = store.ExecContext(t.Context(), `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint
	) VALUES ('h-init', 1, 'dup', '/media/dup.mkv', 'ep01.mkv', 'fp-dup')`)
	require.Error(t, err)
}

func TestRepositoryGetIncompleteRemux(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-failed", TorrentHash: "h-failed", Title: "Frieren", Season: 1,
		DetectedParts: []string{"01", "02"}, Strategy: string(domain.StrategyRemux), Mode: "manual",
		ProcessingStatus: string(domain.StatusFailed), ProcessingError: "disk full",
		Applied: false, SavePath: "/dl/frieren", TargetPath: "/media/Frieren/Season 01",
	}))
	// Insert episode 2 before episode 1 to verify deterministic ascending ordering.
	_, err := repo.store.ExecContext(ctx, `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path,
		audio_paths_json, subtitle_paths_json, font_paths_json, build_fingerprint, file_size
	) VALUES
		('h-failed', 2, 'Frieren - S01E02.mkv', '/media/Frieren/Season 01/Frieren - S01E02.mkv', '02.mkv',
		 '["RUS/02.mka"]', '["RUS/02.ass"]', '["Fonts/f1.ttf"]', 'fp-2', 2048),
		('h-failed', 1, 'Frieren - S01E01.mkv', '/media/Frieren/Season 01/Frieren - S01E01.mkv', '01.mkv',
		 '["RUS/01.mka","JAP/01.mka"]', '["RUS/01.ass"]', '[]', 'fp-1', 1024)`)
	require.NoError(t, err)

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-proc", TorrentHash: "h-proc", Title: "Processing", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusProcessing), Applied: true, SavePath: "/dl/proc", TargetPath: "/media/Proc",
	}))
	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint, file_size
	) VALUES ('h-proc', 1, 'Proc - S01E01.mkv', '/media/Proc/Proc - S01E01.mkv', '01.mkv', 'fp-p1', 512)`)
	require.NoError(t, err)

	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime (
		id, torrent_hash, title, strategy, mode, processing_status, applied, save_path, target_path
	) VALUES ('a-idle-null', 'h-idle-null', 'Idle Show', 'remux', 'auto', 'idle', 0, '/dl/idle', NULL)`)
	require.NoError(t, err)
	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint, file_size
	) VALUES ('h-idle-null', 1, 'Idle - S01E01.mkv', '/media/Idle/Idle - S01E01.mkv', '01.mkv', 'fp-i1', 256)`)
	require.NoError(t, err)

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-completed", TorrentHash: "h-completed", Title: "Done", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusCompleted), Applied: true, SavePath: "/dl/done", TargetPath: "/media/Done",
	}))
	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint, file_size
	) VALUES ('h-completed', 1, 'Done - S01E01.mkv', '/media/Done/Done - S01E01.mkv', '01.mkv', 'fp-d1', 4096)`)
	require.NoError(t, err)

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-flat", TorrentHash: "h-flat", Title: "Flat", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyFlatRename), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/flat",
	}))
	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint, file_size
	) VALUES ('h-flat', 1, 'Flat - S01E01.mkv', '/dl/flat/Flat - S01E01.mkv', '01.mkv', 'fp-f1', 100)`)
	require.NoError(t, err)

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-empty-eps", TorrentHash: "h-empty-eps", Title: "No Episodes", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/noeps",
	}))

	cp, err := repo.GetIncompleteRemux(ctx, "h-failed")
	require.NoError(t, err)
	require.NotNil(t, cp)
	require.Equal(t, "h-failed", cp.TorrentHash)
	require.Equal(t, domain.StatusFailed, cp.ProcessingStatus)
	require.Equal(t, "/media/Frieren/Season 01", cp.TargetPath)
	require.Len(t, cp.CompletedEpisodes, 2)
	require.Equal(t, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    1,
		TargetName:       "Frieren - S01E01.mkv",
		TargetFilePath:   "/media/Frieren/Season 01/Frieren - S01E01.mkv",
		VideoPath:        "01.mkv",
		AudioPaths:       []string{"RUS/01.mka", "JAP/01.mka"},
		SubtitlePaths:    []string{"RUS/01.ass"},
		FontPaths:        []string{},
		BuildFingerprint: "fp-1",
		FileSize:         1024,
	}, cp.CompletedEpisodes[0])
	require.Equal(t, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    2,
		TargetName:       "Frieren - S01E02.mkv",
		TargetFilePath:   "/media/Frieren/Season 01/Frieren - S01E02.mkv",
		VideoPath:        "02.mkv",
		AudioPaths:       []string{"RUS/02.mka"},
		SubtitlePaths:    []string{"RUS/02.ass"},
		FontPaths:        []string{"Fonts/f1.ttf"},
		BuildFingerprint: "fp-2",
		FileSize:         2048,
	}, cp.CompletedEpisodes[1])

	cpProc, err := repo.GetIncompleteRemux(ctx, "h-proc")
	require.NoError(t, err)
	require.NotNil(t, cpProc)
	require.Equal(t, domain.StatusProcessing, cpProc.ProcessingStatus)
	require.Len(t, cpProc.CompletedEpisodes, 1)

	cpIdle, err := repo.GetIncompleteRemux(ctx, "h-idle-null")
	require.NoError(t, err)
	require.NotNil(t, cpIdle)
	require.Equal(t, domain.AnimeProcessingStatus("idle"), cpIdle.ProcessingStatus)
	require.Empty(t, cpIdle.TargetPath)
	require.Len(t, cpIdle.CompletedEpisodes, 1)

	for _, emptyHash := range []string{"h-completed", "h-flat", "h-empty-eps", "h-unknown"} {
		emptyCP, getErr := repo.GetIncompleteRemux(ctx, emptyHash)
		require.NoError(t, getErr, "hash %s", emptyHash)
		require.Nil(t, emptyCP, "hash %s", emptyHash)
	}
}

func TestRepositoryGetIncompleteRemuxReadOnly(t *testing.T) {
	dir := t.TempDir()
	store, err := New(dir, slog.Default())
	require.NoError(t, err)
	repo := NewRepository(store, slog.Default())

	require.NoError(t, repo.SaveAnime(t.Context(), &domain.Anime{
		ID: "a-ro", TorrentHash: "h-ro", Title: "ReadOnly", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/ro", TargetPath: "/media/ro",
	}))
	_, err = store.ExecContext(t.Context(), `INSERT INTO anime_remux_episodes (
		torrent_hash, episode_number, target_name, target_file_path, video_path, build_fingerprint, file_size
	) VALUES ('h-ro', 1, 'RO - S01E01.mkv', '/media/ro/RO - S01E01.mkv', '01.mkv', 'fp-ro', 777)`)
	require.NoError(t, err)
	require.NoError(t, store.Close())

	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "zamazka.db"), RawQuery: "mode=ro"}
	roDB := openFixtureDB(t, uri.String())
	roRepo := NewRepository(&Store{DB: roDB, logger: slog.Default()}, slog.Default())

	cp, err := roRepo.GetIncompleteRemux(t.Context(), "h-ro")
	require.NoError(t, err)
	require.NotNil(t, cp)
	require.Len(t, cp.CompletedEpisodes, 1)
	require.Equal(t, int64(777), cp.CompletedEpisodes[0].FileSize)
}

func TestRepositoryGetIncompleteRemuxInvalidJSON(t *testing.T) {
	for _, tc := range []struct {
		name   string
		column string
	}{
		{name: "audio_paths_json", column: "audio_paths_json"},
		{name: "subtitle_paths_json", column: "subtitle_paths_json"},
		{name: "font_paths_json", column: "font_paths_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := openTestRepository(t)
			ctx := t.Context()

			require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
				ID: "a-bad", TorrentHash: "h-bad", Title: "BadJSON", Season: 1,
				DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
				ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/bad",
			}))
			query := "INSERT INTO anime_remux_episodes (torrent_hash, episode_number, target_name, target_file_path, video_path, " +
				tc.column + ", build_fingerprint) VALUES ('h-bad', 1, 'Bad - S01E01.mkv', '/media/Bad.mkv', '01.mkv', '{bad', 'fp')"
			_, err := repo.store.ExecContext(ctx, query)
			require.NoError(t, err)

			cp, err := repo.GetIncompleteRemux(ctx, "h-bad")
			require.Error(t, err)
			require.Nil(t, cp)
		})
	}
}

func TestNewInitializesAnimePlanAndExternalFilesSchema(t *testing.T) {
	store, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := t.Context()

	rows, err := store.QueryContext(ctx, "PRAGMA table_info(anime)")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		require.NoError(t, rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk))
		columns[name] = true
	}
	require.NoError(t, rows.Err())

	for _, expected := range []string{"voice_groups_json", "subtitle_groups_json", "custom_pattern", "plan_json"} {
		require.True(t, columns[expected], "missing column %s in anime", expected)
	}
	for _, removed := range []string{"voice_preference", "subs_preference"} {
		require.False(t, columns[removed], "legacy column %s must be removed from anime", removed)
	}

	var tableCount int
	err = store.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'external_files'",
	).Scan(&tableCount)
	require.NoError(t, err)
	require.Equal(t, 1, tableCount)

	var indexCount int
	err = store.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_external_files_lookup'",
	).Scan(&indexCount)
	require.NoError(t, err)
	require.Equal(t, 1, indexCount)

	_, err = store.ExecContext(ctx, `INSERT INTO anime (
		id, torrent_hash, title, strategy, mode, save_path
	) VALUES ('a-def', 'h-def', 'Defaults', 'remux', 'auto', '/dl/def')`)
	require.NoError(t, err)

	var voiceJSON, subJSON, customPattern, planJSON string
	err = store.QueryRowContext(ctx,
		`SELECT voice_groups_json, subtitle_groups_json, custom_pattern, plan_json FROM anime WHERE torrent_hash = 'h-def'`,
	).Scan(&voiceJSON, &subJSON, &customPattern, &planJSON)
	require.NoError(t, err)
	require.Equal(t, "[]", voiceJSON)
	require.Equal(t, "[]", subJSON)
	require.Equal(t, "", customPattern)
	require.Equal(t, "", planJSON)

	_, err = store.ExecContext(ctx, `INSERT INTO external_files (
		content_type, torrent_hash, artifact_kind, file_path
	) VALUES ('anime', 'h-def', 'remux_episode', '/media/Defaults/Season 01/Defaults - S01E01.mkv')`)
	require.NoError(t, err)

	// Duplicate (content_type, torrent_hash, file_path) must fail UNIQUE constraint.
	_, err = store.ExecContext(ctx, `INSERT INTO external_files (
		content_type, torrent_hash, artifact_kind, file_path
	) VALUES ('anime', 'h-def', 'remux_episode', '/media/Defaults/Season 01/Defaults - S01E01.mkv')`)
	require.Error(t, err)

	// Invalid content_type and artifact_kind must fail CHECK constraints.
	_, err = store.ExecContext(ctx, `INSERT INTO external_files (
		content_type, torrent_hash, artifact_kind, file_path
	) VALUES ('music', 'h-def', 'remux_episode', '/media/a.mkv')`)
	require.Error(t, err)

	_, err = store.ExecContext(ctx, `INSERT INTO external_files (
		content_type, torrent_hash, artifact_kind, file_path
	) VALUES ('anime', 'h-def', 'unknown_kind', '/media/b.mkv')`)
	require.Error(t, err)
}

func TestRepositoryAnimePlanGroupsAndNullScan(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	want := &domain.Anime{
		ID:               "a-plan",
		TorrentHash:      "h-plan",
		Title:            "Frieren",
		Season:           1,
		DetectedBase:     "Frieren - ",
		DetectedParts:    []string{"01", "02"},
		Strategy:         string(domain.StrategyRemux),
		Mode:             "manual",
		ProcessingStatus: string(domain.StatusIdle),
		ProcessingError:  "",
		Applied:          false,
		Orphaned:         false,
		SavePath:         "/dl/frieren",
		TargetPath:       "/media/Frieren/Season 01",
		VoiceGroups:      []string{"AniLibria", "StudioBand"},
		SubtitleGroups:   []string{"SubsA", "SubsB"},
		CustomPattern:    `(?P<ep>\d+)`,
		PlanJSON:         `{"title":"Frieren","season":"01"}`,
	}
	require.NoError(t, repo.SaveAnime(ctx, want))

	gotByHash, err := repo.GetAnimeByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.VoiceGroups, gotByHash.VoiceGroups)
	require.Equal(t, want.SubtitleGroups, gotByHash.SubtitleGroups)
	require.Equal(t, want.CustomPattern, gotByHash.CustomPattern)
	require.Equal(t, want.PlanJSON, gotByHash.PlanJSON)

	gotByPath, err := repo.FindAnimeByPath(ctx, want.SavePath)
	require.NoError(t, err)
	require.NotNil(t, gotByPath)
	require.Equal(t, want.VoiceGroups, gotByPath.VoiceGroups)
	require.Equal(t, want.SubtitleGroups, gotByPath.SubtitleGroups)
	require.Equal(t, want.CustomPattern, gotByPath.CustomPattern)
	require.Equal(t, want.PlanJSON, gotByPath.PlanJSON)

	// Update via SaveAnime upsert.
	want.VoiceGroups = []string{"StudioBand"}
	want.SubtitleGroups = nil
	want.CustomPattern = `ep(?P<ep>\d+)`
	want.PlanJSON = `{"title":"Frieren","season":"02"}`
	require.NoError(t, repo.SaveAnime(ctx, want))

	updated, err := repo.GetAnimeByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, []string{"StudioBand"}, updated.VoiceGroups)
	require.Empty(t, updated.SubtitleGroups)
	require.Equal(t, `ep(?P<ep>\d+)`, updated.CustomPattern)
	require.Equal(t, `{"title":"Frieren","season":"02"}`, updated.PlanJSON)

	// Direct SQL row with NULLs in nullable columns must scan safely via sql.NullString.
	_, err = repo.store.ExecContext(ctx, `INSERT INTO anime (
		id, torrent_hash, title, detected_base, detected_parts, strategy, mode, save_path, target_path
	) VALUES ('a-nulls', 'h-nulls', 'Nulls', NULL, NULL, 'flat_rename', 'auto', '/dl/nulls', NULL)`)
	require.NoError(t, err)

	nullRow, err := repo.GetAnimeByHash(ctx, "h-nulls")
	require.NoError(t, err)
	require.Empty(t, nullRow.DetectedBase)
	require.Nil(t, nullRow.DetectedParts)
	require.Empty(t, nullRow.TargetPath)
	require.Empty(t, nullRow.VoiceGroups)
	require.Empty(t, nullRow.SubtitleGroups)

	nullByPath, err := repo.FindAnimeByPath(ctx, "/dl/nulls")
	require.NoError(t, err)
	require.NotNil(t, nullByPath)
	require.Empty(t, nullByPath.TargetPath)

	// Invalid JSON in voice_groups_json must return an error.
	_, err = repo.store.ExecContext(ctx, `UPDATE anime SET voice_groups_json = '{bad' WHERE torrent_hash = 'h-nulls'`)
	require.NoError(t, err)
	_, err = repo.GetAnimeByHash(ctx, "h-nulls")
	require.Error(t, err)
}

func TestRepositoryUpdateAnimeProcessingStatus(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-status", TorrentHash: "h-status", Title: "Status Show", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusIdle), Applied: false, SavePath: "/dl/status",
	}))

	require.NoError(t, repo.UpdateAnimeProcessingStatus(ctx, "h-status", string(domain.StatusProcessing), "", false))
	got, err := repo.GetAnimeByHash(ctx, "h-status")
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusProcessing), got.ProcessingStatus)
	require.Empty(t, got.ProcessingError)
	require.False(t, got.Applied)

	require.NoError(t, repo.UpdateAnimeProcessingStatus(ctx, "h-status", string(domain.StatusFailed), "mkvmerge exited 2", false))
	got, err = repo.GetAnimeByHash(ctx, "h-status")
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusFailed), got.ProcessingStatus)
	require.Equal(t, "mkvmerge exited 2", got.ProcessingError)
	require.False(t, got.Applied)

	require.NoError(t, repo.UpdateAnimeProcessingStatus(ctx, "h-status", string(domain.StatusCompleted), "tag assign failed", true))
	got, err = repo.GetAnimeByHash(ctx, "h-status")
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusCompleted), got.ProcessingStatus)
	require.Equal(t, "tag assign failed", got.ProcessingError)
	require.True(t, got.Applied)

	err = repo.UpdateAnimeProcessingStatus(ctx, "h-status", "bogus", "", false)
	require.Error(t, err)
}

func TestRepositoryRemuxEpisodeCheckpointsUpsertAndDelete(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-ep", TorrentHash: "h-ep", Title: "Ep Show", Season: 1,
		DetectedParts: []string{"01", "02"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/ep", TargetPath: "/media/ep",
	}))
	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-other", TorrentHash: "h-other", Title: "Other Show", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), Applied: false, SavePath: "/dl/other", TargetPath: "/media/other",
	}))

	ep2 := domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    2,
		TargetName:       "Ep Show - S01E02.mkv",
		TargetFilePath:   "/media/ep/Ep Show - S01E02.mkv",
		VideoPath:        "02.mkv",
		AudioPaths:       []string{"Voice/02.mka"},
		SubtitlePaths:    nil,
		FontPaths:        nil,
		BuildFingerprint: "fp-2",
		FileSize:         2000,
	}
	ep1 := domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    1,
		TargetName:       "Ep Show - S01E01.mkv",
		TargetFilePath:   "/media/ep/Ep Show - S01E01.mkv",
		VideoPath:        "01.mkv",
		AudioPaths:       []string{"Voice/01.mka"},
		SubtitlePaths:    []string{"Subs/01.ass"},
		FontPaths:        []string{"Fonts/f.ttf"},
		BuildFingerprint: "fp-1-v1",
		FileSize:         1000,
	}
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-ep", ep2))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-ep", ep1))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-other", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Other - S01E01.mkv", TargetFilePath: "/media/other/Other - S01E01.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-other", FileSize: 500,
	}))

	// Upsert episode 1 with updated fingerprint and size.
	ep1.BuildFingerprint = "fp-1-v2"
	ep1.FileSize = 1500
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-ep", ep1))

	cp, err := repo.GetIncompleteRemux(ctx, "h-ep")
	require.NoError(t, err)
	require.NotNil(t, cp)
	require.Len(t, cp.CompletedEpisodes, 2)
	require.Equal(t, "fp-1-v2", cp.CompletedEpisodes[0].BuildFingerprint)
	require.Equal(t, int64(1500), cp.CompletedEpisodes[0].FileSize)
	require.Equal(t, []string{}, cp.CompletedEpisodes[1].SubtitlePaths)
	require.Equal(t, []string{}, cp.CompletedEpisodes[1].FontPaths)

	require.NoError(t, repo.DeleteRemuxEpisodes(ctx, "h-ep"))
	cpAfterDelete, err := repo.GetIncompleteRemux(ctx, "h-ep")
	require.NoError(t, err)
	require.Nil(t, cpAfterDelete)

	cpOther, err := repo.GetIncompleteRemux(ctx, "h-other")
	require.NoError(t, err)
	require.NotNil(t, cpOther)
	require.Len(t, cpOther.CompletedEpisodes, 1)
}

func TestRepositoryExternalArtifactsUpsertAndReplace(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-art",
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    "/media/Show/Season 01/Show - S01E01.mkv",
		SourcePath:  "01.mkv",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-art",
		Kind:        domain.ArtifactRemuxPoster,
		FilePath:    "/media/Show/Season 01/poster.jpg",
		SourcePath:  "cover.jpg",
	}))
	// Upsert same (content_type, torrent_hash, file_path) updates source_path and kind.
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-art",
		Kind:        domain.ArtifactRemuxExtra,
		FilePath:    "/media/Show/Season 01/poster.jpg",
		SourcePath:  "extras/ncop.mkv",
	}))

	// Unrelated records that ReplaceExternalArtifacts for (anime, h-art) must preserve.
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategorySerial,
		TorrentHash: "h-art",
		Kind:        domain.ArtifactPosterFile,
		FilePath:    "/dl/serial/poster.jpg",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-other",
		Kind:        domain.ArtifactIgnoreFile,
		FilePath:    "/dl/other/Voice/.ignore",
	}))

	got := listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "h-art")
	require.Len(t, got, 2)
	require.Equal(t, domain.ArtifactRemuxExtra, got[1].Kind)
	require.Equal(t, "extras/ncop.mkv", got[1].SourcePath)

	// Replace with new flat_rename artifacts.
	err := repo.ReplaceExternalArtifacts(ctx, domain.CategoryAnime, "h-art", []domain.ExternalArtifact{
		{
			Kind:       domain.ArtifactIgnoreFile,
			FilePath:   "/dl/show/Unused/.ignore",
			SourcePath: "",
		},
		{
			Kind:       domain.ArtifactNFOFile,
			FilePath:   "/dl/show/tvshow.nfo",
			SourcePath: "",
		},
	})
	require.NoError(t, err)

	gotReplaced := listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "h-art")
	require.Len(t, gotReplaced, 2)
	require.Equal(t, domain.ArtifactIgnoreFile, gotReplaced[0].Kind)
	require.Equal(t, "/dl/show/Unused/.ignore", gotReplaced[0].FilePath)
	require.Equal(t, domain.ArtifactNFOFile, gotReplaced[1].Kind)

	// Other content types and hashes remain intact.
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategorySerial, "h-art"), 1)
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "h-other"), 1)

	// Replace with empty slice clears all artifacts for that (content_type, hash).
	require.NoError(t, repo.ReplaceExternalArtifacts(ctx, domain.CategoryAnime, "h-art", nil))
	require.Empty(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "h-art"))

	// Unsupported content type must fail.
	err = repo.ReplaceExternalArtifacts(ctx, domain.DownloadCategory("invalid"), "h-art", nil)
	require.Error(t, err)
}

func TestRepositoryListAnimeTargetPathOwners(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-owner-1",
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    "/media/anime/Show/Season 01/Show - S01E01.mkv",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "h-owner-1",
		Kind:        domain.ArtifactRemuxPoster,
		FilePath:    "/media/anime/Show/Season 01/poster.jpg",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategorySerial,
		TorrentHash: "h-serial-1",
		Kind:        domain.ArtifactIgnoreFile,
		FilePath:    "/media/serial/.ignore",
	}))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-owner-2", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    2,
		TargetName:       "Show - S01E02.mkv",
		TargetFilePath:   "/media/anime/Show/Season 01/Show - S01E02.mkv",
		VideoPath:        "02.mkv",
		BuildFingerprint: "fp-2",
		FileSize:         200,
	}))

	owners, err := repo.ListAnimeTargetPathOwners(ctx, "h-owner-2")
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"/media/anime/Show/Season 01/Show - S01E01.mkv": "h-owner-1",
		"/media/anime/Show/Season 01/poster.jpg":        "h-owner-1",
	}, owners)

	ownersForNew, err := repo.ListAnimeTargetPathOwners(ctx, "h-new")
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"/media/anime/Show/Season 01/Show - S01E01.mkv": "h-owner-1",
		"/media/anime/Show/Season 01/poster.jpg":        "h-owner-1",
		"/media/anime/Show/Season 01/Show - S01E02.mkv": "h-owner-2",
	}, ownersForNew)
}

func TestRepositoryRecoverStaleAnimeProcessing(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-stale-1", TorrentHash: "h-stale-1", Title: "Stale 1", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusProcessing), Applied: true, SavePath: "/dl/s1", TargetPath: "/media/s1",
	}))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "h-stale-1", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "S1 - S01E01.mkv", TargetFilePath: "/media/s1/S1 - S01E01.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-s1", FileSize: 100,
	}))

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-stale-2", TorrentHash: "h-stale-2", Title: "Stale 2", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusProcessing), Applied: false, SavePath: "/dl/s2", TargetPath: "/media/s2",
	}))

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-idle", TorrentHash: "h-idle", Title: "Idle", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusIdle), Applied: false, SavePath: "/dl/idle",
	}))
	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-done", TorrentHash: "h-done", Title: "Done", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusCompleted), Applied: true, SavePath: "/dl/done",
	}))
	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-fail", TorrentHash: "h-fail", Title: "Fail", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), ProcessingError: "disk full", Applied: false, SavePath: "/dl/fail",
	}))

	recovered, err := repo.RecoverStaleAnimeProcessing(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(2), recovered)

	for _, h := range []string{"h-stale-1", "h-stale-2"} {
		a, getErr := repo.GetAnimeByHash(ctx, h)
		require.NoError(t, getErr)
		require.Equal(t, string(domain.StatusFailed), a.ProcessingStatus)
		require.False(t, a.Applied)
		require.NotEmpty(t, a.ProcessingError)
	}

	// Checkpoints must be preserved after recovery.
	cp, err := repo.GetIncompleteRemux(ctx, "h-stale-1")
	require.NoError(t, err)
	require.NotNil(t, cp)
	require.Equal(t, domain.StatusFailed, cp.ProcessingStatus)
	require.Len(t, cp.CompletedEpisodes, 1)

	// Non-processing rows remain unchanged.
	idleAnime, err := repo.GetAnimeByHash(ctx, "h-idle")
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusIdle), idleAnime.ProcessingStatus)

	doneAnime, err := repo.GetAnimeByHash(ctx, "h-done")
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusCompleted), doneAnime.ProcessingStatus)
	require.True(t, doneAnime.Applied)

	failAnime, err := repo.GetAnimeByHash(ctx, "h-fail")
	require.NoError(t, err)
	require.Equal(t, "disk full", failAnime.ProcessingError)

	recoveredAgain, err := repo.RecoverStaleAnimeProcessing(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(0), recoveredAgain)
}

func listExternalArtifactsForTest(t *testing.T, repo *Repository, contentType domain.DownloadCategory, hash string) []domain.ExternalArtifact {
	t.Helper()
	rows, err := repo.store.QueryContext(t.Context(), `SELECT content_type, torrent_hash, artifact_kind, file_path, source_path
		FROM external_files
		WHERE content_type = ? AND torrent_hash = ?
		ORDER BY file_path ASC`, string(contentType), hash)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var out []domain.ExternalArtifact
	for rows.Next() {
		var item domain.ExternalArtifact
		var ct, kind string
		require.NoError(t, rows.Scan(&ct, &item.TorrentHash, &kind, &item.FilePath, &item.SourcePath))
		item.ContentType = domain.DownloadCategory(ct)
		item.Kind = domain.ExternalArtifactKind(kind)
		out = append(out, item)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestNewInitializesPlanAndDigestColumns(t *testing.T) {
	store, err := New(t.TempDir(), slog.Default())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	ctx := t.Context()

	readCols := func(table string) map[string]bool {
		t.Helper()
		rows, qErr := store.QueryContext(ctx, "PRAGMA table_info("+table+")")
		require.NoError(t, qErr)
		defer func() { _ = rows.Close() }()

		cols := make(map[string]bool)
		for rows.Next() {
			var cid, notNull, pk int
			var name, colType string
			var dflt sql.NullString
			require.NoError(t, rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk))
			cols[name] = true
		}
		require.NoError(t, rows.Err())
		return cols
	}

	kinoCols := readCols("kino")
	for _, col := range []string{"custom_pattern", "plan_json", "plan_digest"} {
		require.True(t, kinoCols[col], "missing column %s in kino", col)
	}

	serialCols := readCols("serial")
	for _, col := range []string{"plan_json", "plan_digest"} {
		require.True(t, serialCols[col], "missing column %s in serial", col)
	}

	animeCols := readCols("anime")
	require.True(t, animeCols["plan_digest"], "missing column plan_digest in anime")

	_, err = store.ExecContext(ctx, `INSERT INTO kino (id, torrent_hash, title, mode, save_path)
		VALUES ('k-def', 'hk-def', 'Default Kino', 'auto', '/dl/k-def')`)
	require.NoError(t, err)

	var kCustom, kPlan, kDigest string
	err = store.QueryRowContext(ctx,
		`SELECT custom_pattern, plan_json, plan_digest FROM kino WHERE torrent_hash = 'hk-def'`,
	).Scan(&kCustom, &kPlan, &kDigest)
	require.NoError(t, err)
	require.Empty(t, kCustom)
	require.Empty(t, kPlan)
	require.Empty(t, kDigest)

	_, err = store.ExecContext(ctx, `INSERT INTO serial (id, torrent_hash, title, mode, save_path)
		VALUES ('s-def', 'hs-def', 'Default Serial', 'auto', '/dl/s-def')`)
	require.NoError(t, err)

	var sPlan, sDigest string
	err = store.QueryRowContext(ctx,
		`SELECT plan_json, plan_digest FROM serial WHERE torrent_hash = 'hs-def'`,
	).Scan(&sPlan, &sDigest)
	require.NoError(t, err)
	require.Empty(t, sPlan)
	require.Empty(t, sDigest)

	_, err = store.ExecContext(ctx, `INSERT INTO anime (id, torrent_hash, title, strategy, mode, save_path)
		VALUES ('a-def2', 'ha-def2', 'Default Anime', 'flat_rename', 'auto', '/dl/a-def2')`)
	require.NoError(t, err)

	var aDigest string
	err = store.QueryRowContext(ctx,
		`SELECT plan_digest FROM anime WHERE torrent_hash = 'ha-def2'`,
	).Scan(&aDigest)
	require.NoError(t, err)
	require.Empty(t, aDigest)
}

func TestRepositoryKinoPlanDigestRoundTripAndNullScan(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	want := &domain.Kino{
		ID:            "k-1",
		TorrentHash:   "hk-1",
		Title:         "Blade Runner",
		Year:          "1982",
		DetectedBase:  "Blade.Runner.1982",
		DetectedParts: []string{"1080p", "BluRay"},
		CustomPattern: `(?P<title>.+)\.(?P<year>\d{4})`,
		PosterURL:     "https://example.com/br.jpg",
		Mode:          "manual",
		Applied:       true,
		SavePath:      "/media/movies/blade-runner",
		PlanJSON:      `{"title":"Blade Runner","year":"1982"}`,
		PlanDigest:    "sha256:kino-v1",
	}
	require.NoError(t, repo.SaveKino(ctx, want))

	gotByHash, err := repo.GetKinoByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.CustomPattern, gotByHash.CustomPattern)
	require.Equal(t, want.PlanJSON, gotByHash.PlanJSON)
	require.Equal(t, want.PlanDigest, gotByHash.PlanDigest)
	require.Equal(t, want.DetectedParts, gotByHash.DetectedParts)

	gotByPath, err := repo.FindKinoByPath(ctx, want.SavePath)
	require.NoError(t, err)
	require.NotNil(t, gotByPath)
	require.Equal(t, want.CustomPattern, gotByPath.CustomPattern)
	require.Equal(t, want.PlanJSON, gotByPath.PlanJSON)
	require.Equal(t, want.PlanDigest, gotByPath.PlanDigest)

	want.CustomPattern = `(?P<title>.+)`
	want.PlanJSON = `{"title":"Blade Runner","year":"1982","v":2}`
	want.PlanDigest = "sha256:kino-v2"
	require.NoError(t, repo.SaveKino(ctx, want))

	updated, err := repo.GetKinoByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.CustomPattern, updated.CustomPattern)
	require.Equal(t, want.PlanJSON, updated.PlanJSON)
	require.Equal(t, want.PlanDigest, updated.PlanDigest)

	_, err = repo.store.ExecContext(ctx, `INSERT INTO kino (
		id, torrent_hash, title, year, detected_base, detected_parts, poster_url, mode, save_path
	) VALUES ('k-null', 'hk-null', 'Null Kino', NULL, NULL, NULL, NULL, 'auto', '/dl/k-null')`)
	require.NoError(t, err)

	nullRow, err := repo.GetKinoByHash(ctx, "hk-null")
	require.NoError(t, err)
	require.Empty(t, nullRow.Year)
	require.Empty(t, nullRow.DetectedBase)
	require.Empty(t, nullRow.DetectedParts)
	require.Empty(t, nullRow.PosterURL)
	require.Empty(t, nullRow.CustomPattern)
	require.Empty(t, nullRow.PlanJSON)
	require.Empty(t, nullRow.PlanDigest)

	nullByPath, err := repo.FindKinoByPath(ctx, "/dl/k-null")
	require.NoError(t, err)
	require.NotNil(t, nullByPath)
	require.Empty(t, nullByPath.Year)
	require.Empty(t, nullByPath.DetectedParts)

	_, err = repo.store.ExecContext(ctx, `UPDATE kino SET detected_parts = '{bad' WHERE torrent_hash = 'hk-null'`)
	require.NoError(t, err)
	_, err = repo.GetKinoByHash(ctx, "hk-null")
	require.Error(t, err)
}

func TestRepositorySerialPlanDigestRoundTripAndNullScan(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	want := &domain.Serial{
		ID:            "s-1",
		TorrentHash:   "hs-1",
		Title:         "Andor",
		DetectedBase:  "Andor S01E",
		DetectedParts: []string{"01", "02"},
		CustomPattern: `S\d+E(?P<ep>\d+)`,
		PosterURL:     "https://example.com/andor.jpg",
		Mode:          "manual",
		Applied:       true,
		SavePath:      "/media/series/andor",
		PlanJSON:      `{"title":"Andor","season":"01"}`,
		PlanDigest:    "sha256:serial-v1",
	}
	require.NoError(t, repo.SaveSerial(ctx, want))

	gotByHash, err := repo.GetSerialByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.CustomPattern, gotByHash.CustomPattern)
	require.Equal(t, want.PlanJSON, gotByHash.PlanJSON)
	require.Equal(t, want.PlanDigest, gotByHash.PlanDigest)
	require.Equal(t, want.DetectedParts, gotByHash.DetectedParts)

	gotByPath, err := repo.FindSerialByPath(ctx, want.SavePath)
	require.NoError(t, err)
	require.NotNil(t, gotByPath)
	require.Equal(t, want.PlanJSON, gotByPath.PlanJSON)
	require.Equal(t, want.PlanDigest, gotByPath.PlanDigest)

	want.PlanJSON = `{"title":"Andor","season":"02"}`
	want.PlanDigest = "sha256:serial-v2"
	require.NoError(t, repo.SaveSerial(ctx, want))

	updated, err := repo.GetSerialByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.PlanJSON, updated.PlanJSON)
	require.Equal(t, want.PlanDigest, updated.PlanDigest)

	_, err = repo.store.ExecContext(ctx, `INSERT INTO serial (
		id, torrent_hash, title, detected_base, detected_parts, custom_pattern, poster_url, mode, save_path
	) VALUES ('s-null', 'hs-null', 'Null Serial', NULL, NULL, NULL, NULL, 'auto', '/dl/s-null')`)
	require.NoError(t, err)

	nullRow, err := repo.GetSerialByHash(ctx, "hs-null")
	require.NoError(t, err)
	require.Empty(t, nullRow.DetectedBase)
	require.Empty(t, nullRow.DetectedParts)
	require.Empty(t, nullRow.CustomPattern)
	require.Empty(t, nullRow.PosterURL)
	require.Empty(t, nullRow.PlanJSON)
	require.Empty(t, nullRow.PlanDigest)

	nullByPath, err := repo.FindSerialByPath(ctx, "/dl/s-null")
	require.NoError(t, err)
	require.NotNil(t, nullByPath)
	require.Empty(t, nullByPath.CustomPattern)
	require.Empty(t, nullByPath.DetectedParts)

	_, err = repo.store.ExecContext(ctx, `UPDATE serial SET detected_parts = '{bad' WHERE torrent_hash = 'hs-null'`)
	require.NoError(t, err)
	_, err = repo.GetSerialByHash(ctx, "hs-null")
	require.Error(t, err)
}

func TestRepositoryAnimePlanDigestRoundTrip(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	want := &domain.Anime{
		ID:               "a-digest",
		TorrentHash:      "ha-digest",
		Title:            "Dungeon Meshi",
		Season:           1,
		DetectedBase:     "Dungeon Meshi - ",
		DetectedParts:    []string{"01", "02"},
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusFailed),
		SavePath:         "/dl/meshi",
		TargetPath:       "/media/meshi",
		PlanJSON:         `{"title":"Dungeon Meshi"}`,
		PlanDigest:       "sha256:anime-v1",
	}
	require.NoError(t, repo.SaveAnime(ctx, want))

	gotByHash, err := repo.GetAnimeByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.PlanJSON, gotByHash.PlanJSON)
	require.Equal(t, want.PlanDigest, gotByHash.PlanDigest)

	gotByPath, err := repo.FindAnimeByPath(ctx, want.SavePath)
	require.NoError(t, err)
	require.NotNil(t, gotByPath)
	require.Equal(t, want.PlanDigest, gotByPath.PlanDigest)

	want.PlanJSON = `{"title":"Dungeon Meshi","v":2}`
	want.PlanDigest = "sha256:anime-v2"
	require.NoError(t, repo.SaveAnime(ctx, want))

	updated, err := repo.GetAnimeByHash(ctx, want.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, want.PlanJSON, updated.PlanJSON)
	require.Equal(t, want.PlanDigest, updated.PlanDigest)
}

func TestNewWithContextHonorsCancellationAndSpecialPaths(t *testing.T) {
	t.Run("canceled context does not create directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "should-not-exist")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		store, err := NewWithContext(ctx, dir, slog.Default())
		require.Nil(t, store)
		require.ErrorIs(t, err, context.Canceled)
		_, statErr := os.Stat(dir)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("configures busy timeout and handles special characters in path", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "history dir #1?v=2")
		store, err := NewWithContext(t.Context(), dir, slog.Default())
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })

		var busyTimeout int
		require.NoError(t, store.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout))
		require.Equal(t, dbBusyTimeoutMS, busyTimeout)
	})
}

func TestNewRejectsCorruptDatabaseFile(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "zamazka.db")
	raw := []byte("this is definitely not a sqlite database file")
	require.NoError(t, os.WriteFile(dbPath, raw, 0o600))

	store, err := NewWithContext(t.Context(), dir, slog.Default())
	require.Nil(t, store)
	require.Error(t, err)

	//nolint:gosec // G304: dbPath создан в t.TempDir()
	after, readErr := os.ReadFile(dbPath)
	require.NoError(t, readErr)
	require.Equal(t, raw, after)
}

func TestNewRejectsReadOnlyDatabaseFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix file permissions")
	}
	dir := t.TempDir()
	store, err := NewWithContext(t.Context(), dir, slog.Default())
	require.NoError(t, err)
	require.NoError(t, store.Close())

	dbPath := filepath.Join(dir, "zamazka.db")
	require.NoError(t, os.Chmod(dbPath, 0o400))
	t.Cleanup(func() {
		if restoreErr := os.Chmod(dbPath, 0o600); restoreErr != nil {
			t.Errorf("restore db file permissions: %v", restoreErr)
		}
	})

	//nolint:gosec // G304: dbPath создан в t.TempDir()
	probe, openErr := os.OpenFile(dbPath, os.O_WRONLY, 0)
	if openErr == nil {
		_ = probe.Close()
		t.Skip("file write permission is bypassed, for example when running as root")
	}
	require.True(t, os.IsPermission(openErr), "unexpected open error: %v", openErr)

	store, err = NewWithContext(t.Context(), dir, slog.Default())
	require.Nil(t, store)
	require.Error(t, err)
	require.Contains(t, err.Error(), "history database is not writable")
}

func TestApplyMigrationsFromNumericOrder(t *testing.T) {
	t.Run("padded versions 001 002 010", func(t *testing.T) {
		db := openFixtureDB(t, filepath.Join(t.TempDir(), "order_padded.db"))
		source := fstest.MapFS{
			"migrations/010_tenth.up.sql":  &fstest.MapFile{Data: []byte("INSERT INTO migration_log (step) VALUES (10);")},
			"migrations/001_first.up.sql":  &fstest.MapFile{Data: []byte("CREATE TABLE migration_log (seq INTEGER PRIMARY KEY AUTOINCREMENT, step INTEGER NOT NULL); INSERT INTO migration_log (step) VALUES (1);")},
			"migrations/002_second.up.sql": &fstest.MapFile{Data: []byte("INSERT INTO migration_log (step) VALUES (2);")},
			"migrations/002_second.down.sql": &fstest.MapFile{
				Data: []byte("DELETE FROM migration_log WHERE step = 2;"),
			},
		}
		require.NoError(t, applyMigrationsFrom(t.Context(), db, source))

		rows, err := db.QueryContext(t.Context(), "SELECT step FROM migration_log ORDER BY seq ASC")
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()

		var steps []int
		for rows.Next() {
			var step int
			require.NoError(t, rows.Scan(&step))
			steps = append(steps, step)
		}
		require.NoError(t, rows.Err())
		require.Equal(t, []int{1, 2, 10}, steps)
	})

	t.Run("unpadded versions sort numerically instead of lexicographically", func(t *testing.T) {
		db := openFixtureDB(t, filepath.Join(t.TempDir(), "order_unpadded.db"))
		source := fstest.MapFS{
			"migrations/10_tenth.up.sql": &fstest.MapFile{Data: []byte("INSERT INTO seq_check (v) VALUES (10);")},
			"migrations/2_second.up.sql": &fstest.MapFile{Data: []byte("CREATE TABLE seq_check (seq INTEGER PRIMARY KEY AUTOINCREMENT, v INTEGER NOT NULL); INSERT INTO seq_check (v) VALUES (2);")},
		}
		require.NoError(t, applyMigrationsFrom(t.Context(), db, source))

		rows, err := db.QueryContext(t.Context(), "SELECT v FROM seq_check ORDER BY seq ASC")
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()

		var versions []int
		for rows.Next() {
			var v int
			require.NoError(t, rows.Scan(&v))
			versions = append(versions, v)
		}
		require.NoError(t, rows.Err())
		require.Equal(t, []int{2, 10}, versions)
	})
}

func TestApplyMigrationsFromRejectsDuplicateVersions(t *testing.T) {
	db := openFixtureDB(t, filepath.Join(t.TempDir(), "dup.db"))
	source := fstest.MapFS{
		"migrations/001_init.up.sql": &fstest.MapFile{Data: []byte("CREATE TABLE t1 (id INTEGER);")},
		"migrations/1_copy.up.sql":   &fstest.MapFile{Data: []byte("CREATE TABLE t2 (id INTEGER);")},
	}
	err := applyMigrationsFrom(t.Context(), db, source)
	require.Error(t, err)
	require.Contains(t, err.Error(), "duplicate migration version 1")

	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations").Scan(&count))
	require.Zero(t, count)
}

func TestApplyMigrationsFromRejectsInvalidFilenames(t *testing.T) {
	for _, filename := range []string{"v2_bad.up.sql", "0_zero.up.sql", "-1_neg.up.sql", "missingunderscore.up.sql"} {
		t.Run(filename, func(t *testing.T) {
			db := openFixtureDB(t, filepath.Join(t.TempDir(), "invalid.db"))
			source := fstest.MapFS{
				"migrations/001_valid.up.sql": &fstest.MapFile{Data: []byte("CREATE TABLE should_not_run (id INTEGER);")},
				"migrations/" + filename:      &fstest.MapFile{Data: []byte("SELECT 1;")},
			}
			err := applyMigrationsFrom(t.Context(), db, source)
			require.Error(t, err)
			require.Contains(t, err.Error(), filename)

			var count int
			require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations").Scan(&count))
			require.Zero(t, count)
		})
	}
}
