package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func applyMigrations(db *sql.DB) error {
	// 1. Создать таблицу миграций если не существует
	ctx := context.Background()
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

	// 3. Найти все .up.sql файлы
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return fmt.Errorf("failed to read migrations: %w", err)
	}

	// 4. Применить новые миграции
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}

		versionStr := strings.Split(entry.Name(), "_")[0]
		version, _ := strconv.Atoi(versionStr)

		if version <= currentVersion {
			continue
		}

		content, _ := fs.ReadFile(migrationFS, filepath.Join("migrations", entry.Name()))
		_, err := db.ExecContext(ctx, string(content))
		if err != nil {
			return fmt.Errorf("migrations %s failed: %w", entry.Name(), err)
		}

		_, _ = db.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES (?)", version)
		fmt.Printf("migration applied %s (v%d)\n", entry.Name(), version)
	}

	return nil
}
