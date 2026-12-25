package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

type migrationFile struct {
	version int
	name    string
}

func applyMigrations(ctx context.Context, db *sql.DB) error {
	return applyMigrationsFrom(ctx, db, migrationFS)
}

func applyMigrationsFrom(ctx context.Context, db *sql.DB, source fs.FS) error {
	// 1. Создать таблицу миграций если не существует
	_, err := db.ExecContext(ctx, `
        CREATE TABLE IF NOT EXISTS schema_migrations (
            version INTEGER PRIMARY KEY,
            applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
	if err != nil {
		return fmt.Errorf("failed to create migration table: %w", err)
	}

	// 2. Получить текущую версию
	var currentVersion int
	err = db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&currentVersion)
	if err != nil {
		return fmt.Errorf("failed to get version: %w", err)
	}

	// 3. Найти, провалидировать и отсортировать все .up.sql файлы
	entries, err := fs.ReadDir(source, "migrations")
	if err != nil {
		return fmt.Errorf("failed to read migrations: %w", err)
	}

	migrations := make([]migrationFile, 0, len(entries))
	seen := make(map[int]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}

		versionStr, _, ok := strings.Cut(name, "_")
		version, convErr := strconv.Atoi(versionStr)
		if !ok || convErr != nil || version <= 0 {
			return fmt.Errorf("invalid migration filename %s: version must be a positive integer", name)
		}
		if prev, exists := seen[version]; exists {
			return fmt.Errorf("duplicate migration version %d: %s and %s", version, prev, name)
		}
		seen[version] = name
		migrations = append(migrations, migrationFile{version: version, name: name})
	}

	slices.SortFunc(migrations, func(a, b migrationFile) int {
		return a.version - b.version
	})

	// 4. Применить новые миграции в числовом порядке версий
	for _, m := range migrations {
		if m.version <= currentVersion {
			continue
		}

		content, err := fs.ReadFile(source, path.Join("migrations", m.name))
		if err != nil {
			return fmt.Errorf("failed to read migration %s: %w", m.name, err)
		}
		if err := applyMigration(ctx, db, m.version, content); err != nil {
			return fmt.Errorf("migration %s failed: %w", m.name, err)
		}
	}

	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, version int, content []byte) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, string(content)); err != nil {
		return fmt.Errorf("execute migration SQL: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES (?)", version); err != nil {
		return fmt.Errorf("record migration version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration transaction: %w", err)
	}
	return nil
}
