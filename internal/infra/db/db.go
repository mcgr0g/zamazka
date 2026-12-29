package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	dbPingTimeout      = 5 * time.Second
	dbMigrationTimeout = 10 * time.Second
	dbWriteTimeout     = 5 * time.Second
	dbBusyTimeoutMS    = 5000
	dataDirPerm        = 0750
)

type Store struct {
	*sql.DB
	logger *slog.Logger
}

func New(dataDir string, logger *slog.Logger) (*Store, error) {
	return NewWithContext(context.Background(), dataDir, logger)
}

func NewWithContext(ctx context.Context, dataDir string, logger *slog.Logger) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, dataDirPerm); err != nil {
		return nil, fmt.Errorf("prepare history directory: %w", err)
	}

	dbPath := filepath.Join(dataDir, "zamazka.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Single-connection pool must be configured before initializeDB so connection-level
	// PRAGMAs (such as busy_timeout) apply to the same connection used by subsequent calls.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := initializeDB(ctx, db); err != nil {
		return nil, err
	}

	logger.Debug("database initialized", "path", dbPath)
	return &Store{DB: db, logger: logger}, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

// initializeDB takes ownership of db and closes it if preparation fails.
func initializeDB(ctx context.Context, db *sql.DB) (err error) {
	defer func() {
		if err != nil {
			_ = db.Close()
		}
	}()
	pingCtx, cancelPing := context.WithTimeout(ctx, dbPingTimeout)
	pingErr := db.PingContext(pingCtx)
	cancelPing()
	if pingErr != nil {
		return fmt.Errorf("failed to connect to the database: %w", pingErr)
	}
	pragmaCtx, cancelPragma := context.WithTimeout(ctx, dbPingTimeout)
	_, pragmaErr := db.ExecContext(pragmaCtx, fmt.Sprintf("PRAGMA busy_timeout = %d", dbBusyTimeoutMS))
	cancelPragma()
	if pragmaErr != nil {
		return fmt.Errorf("failed to configure database busy timeout: %w", pragmaErr)
	}
	migrationCtx, cancelMigration := context.WithTimeout(ctx, dbMigrationTimeout)
	migrationErr := applyMigrations(migrationCtx, db)
	cancelMigration()
	if migrationErr != nil {
		return fmt.Errorf("failed to apply migrations: %w", migrationErr)
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, dbWriteTimeout)
	defer cancelWrite()
	if err := checkWritable(writeCtx, db); err != nil {
		return fmt.Errorf("history database is not writable: %w", err)
	}
	if journalErr := configureJournalMode(ctx, db); journalErr != nil {
		return journalErr
	}
	return nil
}

func configureJournalMode(ctx context.Context, db *sql.DB) error {
	walCtx, cancelWAL := context.WithTimeout(ctx, dbPingTimeout)
	defer cancelWAL()

	var journalMode string
	if err := db.QueryRowContext(walCtx, "PRAGMA journal_mode = WAL").Scan(&journalMode); err != nil {
		return fmt.Errorf("failed to configure database journal mode: %w", err)
	}
	if _, err := db.ExecContext(walCtx, "PRAGMA synchronous = NORMAL"); err != nil {
		return fmt.Errorf("failed to configure database synchronous mode: %w", err)
	}
	return nil
}

func checkWritable(ctx context.Context, db *sql.DB) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire history connection: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close history connection: %w", closeErr))
		}
	}()

	// modernc BeginTx defaults to BEGIN (deferred). Its _txlock option affects
	// all consumer transactions, so reserve a write transaction only here, on
	// one pinned connection, without changing data or the pool's transaction mode.
	if _, execErr := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); execErr != nil {
		return fmt.Errorf("begin history write transaction: %w", execErr)
	}
	defer func() {
		// Cleanup must still run if the readiness context expires or writing fails.
		if _, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK"); rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("roll back history write transaction: %w", rollbackErr))
		}
	}()

	// BEGIN IMMEDIATE alone can succeed on a read-only database. Assigning
	// user_version emits SQLite's write Transaction and SetCookie opcodes even
	// for the same value. Roll back the header write without adding service rows.
	var userVersion int
	if err := conn.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&userVersion); err != nil {
		return fmt.Errorf("read history user version: %w", err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA main.user_version = %d", userVersion)); err != nil {
		return fmt.Errorf("write history user version: %w", err)
	}
	return nil
}
