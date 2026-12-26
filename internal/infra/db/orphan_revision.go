package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"zamazka/internal/domain"
)

var revisionContentTypes = []domain.DownloadCategory{
	domain.CategorySerial,
	domain.CategoryKino,
	domain.CategoryAnime,
}

func historyTableAndPredicate(contentType domain.DownloadCategory) (table, predicate string, err error) {
	switch contentType {
	case domain.CategorySerial:
		return "serial", serialCompletedPredicate, nil
	case domain.CategoryKino:
		return "kino", kinoCompletedPredicate, nil
	case domain.CategoryAnime:
		return "anime", animeCompletedPredicate, nil
	default:
		return "", "", fmt.Errorf("unsupported content type %q", contentType)
	}
}

// ListCompletedForRevision возвращает минимальные проекции всех опубликованных
// завершённых записей истории across serial, kino и anime для сверки с qBittorrent.
func (r *Repository) ListCompletedForRevision(ctx context.Context) ([]domain.RevisionTarget, error) {
	query := `SELECT 'serial', id, torrent_hash, orphaned FROM serial WHERE ` + serialCompletedPredicate + `
		UNION ALL
		SELECT 'kino', id, torrent_hash, orphaned FROM kino WHERE ` + kinoCompletedPredicate + `
		UNION ALL
		SELECT 'anime', id, torrent_hash, orphaned FROM anime WHERE ` + animeCompletedPredicate + `
		ORDER BY 1 ASC, 2 ASC`

	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list completed records for revision: %w", err)
	}
	defer func() { _ = rows.Close() }()

	targets := make([]domain.RevisionTarget, 0)
	for rows.Next() {
		var (
			rawType  string
			id       string
			hash     string
			orphaned bool
		)
		if err := rows.Scan(&rawType, &id, &hash, &orphaned); err != nil {
			return nil, fmt.Errorf("failed to scan revision target: %w", err)
		}
		targets = append(targets, domain.RevisionTarget{
			Key:         domain.HistoryKey{ContentType: domain.DownloadCategory(rawType), ID: id},
			TorrentHash: hash,
			Orphaned:    orphaned,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate revision targets: %w", err)
	}
	return targets, nil
}

// ApplyOrphanStatusDiff атомарно выставляет orphaned = 1 для markOrphan и orphaned = 0
// для restoreActive в одной транзакции SQLite, ограничивая каждый UPDATE предикатом завершённости.
func (r *Repository) ApplyOrphanStatusDiff(
	ctx context.Context,
	markOrphan, restoreActive []domain.HistoryKey,
) error {
	if len(markOrphan) == 0 && len(restoreActive) == 0 {
		return nil
	}
	if err := validateHistoryKeys(markOrphan); err != nil {
		return err
	}
	if err := validateHistoryKeys(restoreActive); err != nil {
		return err
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin orphan status diff transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := updateOrphanStatus(ctx, tx, markOrphan, 1); err != nil {
		return err
	}
	if err := updateOrphanStatus(ctx, tx, restoreActive, 0); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit orphan status diff transaction: %w", err)
	}
	return nil
}

func validateHistoryKeys(keys []domain.HistoryKey) error {
	for _, key := range keys {
		if !key.Valid() {
			return fmt.Errorf("%w: invalid key %q", domain.ErrOrphanInvalidRequest, key)
		}
	}
	return nil
}

func updateOrphanStatus(ctx context.Context, tx *sql.Tx, keys []domain.HistoryKey, orphaned int) error {
	for _, key := range keys {
		table, predicate, err := historyTableAndPredicate(key.ContentType)
		if err != nil {
			return fmt.Errorf("%w: %w", domain.ErrOrphanInvalidRequest, err)
		}
		//nolint:gosec // G202: table name and predicate come from fixed whitelists/constants
		query := `UPDATE ` + table + ` SET orphaned = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND ` + predicate
		if _, err := tx.ExecContext(ctx, query, orphaned, key.ID); err != nil {
			return fmt.Errorf("failed to update orphan status for %s: %w", key, err)
		}
	}
	return nil
}

// ListOrphanedCompleted возвращает все завершённые обогащения с признаком orphaned = 1
// вместе с их внешними файлами в детерминированном порядке (CompletedAt DESC, ContentType ASC, ID ASC).
func (r *Repository) ListOrphanedCompleted(ctx context.Context) ([]domain.CompletedEnrichment, error) {
	items := make([]domain.CompletedEnrichment, 0)
	for _, kind := range revisionContentTypes {
		part, err := r.listOrphanedByType(ctx, kind)
		if err != nil {
			return nil, err
		}
		items = append(items, part...)
	}

	// Загружаем артефакты после закрытия курсоров (MaxOpenConns(1) в SQLite).
	for i := range items {
		artifacts, err := r.ListExternalArtifacts(ctx, items[i].Summary.Key.ContentType, items[i].Summary.TorrentHash)
		if err != nil {
			return nil, err
		}
		items[i].Artifacts = artifacts
	}

	slices.SortFunc(items, func(a, b domain.CompletedEnrichment) int {
		if cmp := b.Summary.CompletedAt.Compare(a.Summary.CompletedAt); cmp != 0 {
			return cmp
		}
		if cmp := strings.Compare(string(a.Summary.Key.ContentType), string(b.Summary.Key.ContentType)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Summary.Key.ID, b.Summary.Key.ID)
	})
	return items, nil
}

func (r *Repository) listOrphanedByType(
	ctx context.Context,
	kind domain.DownloadCategory,
) ([]domain.CompletedEnrichment, error) {
	table, predicate, err := historyTableAndPredicate(kind)
	if err != nil {
		return nil, err
	}
	query := `SELECT id, torrent_hash, history_summary_json, history_result_json, completed_at, history_revision
		FROM ` + table + ` WHERE orphaned = 1 AND ` + predicate
	if kind == domain.CategoryAnime {
		query = `SELECT id, torrent_hash, strategy, history_summary_json, history_result_json, completed_at, history_revision
			FROM anime WHERE orphaned = 1 AND ` + animeCompletedPredicate
	}

	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list orphaned completed %s history: %w", kind, err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]domain.CompletedEnrichment, 0)
	for rows.Next() {
		var (
			id          string
			hash        string
			strategy    string
			summaryJSON string
			factJSON    string
			completedAt sql.NullTime
			revision    string
		)
		var scanErr error
		if kind == domain.CategoryAnime {
			scanErr = rows.Scan(&id, &hash, &strategy, &summaryJSON, &factJSON, &completedAt, &revision)
		} else {
			scanErr = rows.Scan(&id, &hash, &summaryJSON, &factJSON, &completedAt, &revision)
		}
		if scanErr != nil {
			return nil, fmt.Errorf("failed to scan orphaned completed %s history: %w", kind, scanErr)
		}
		key := domain.HistoryKey{ContentType: kind, ID: id}
		summary, err := decodeHistorySummary(summaryJSON, key, hash, completedAt.Time, domain.HistoryRevision(revision))
		if err != nil {
			return nil, err
		}
		if kind == domain.CategoryAnime && summary.Strategy == "" {
			summary.Strategy = domain.AnimeStrategy(strategy)
		}
		fact, err := decodeHistoryFact(factJSON, key)
		if err != nil {
			return nil, err
		}
		items = append(items, domain.CompletedEnrichment{Summary: summary, Fact: fact})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate orphaned completed %s history: %w", kind, err)
	}
	return items, nil
}

// GetOrphanedCompleted читает завершённое обогащение (вместе с внешними файлами),
// только если запись существует, завершена и отмечена как orphaned = 1.
func (r *Repository) GetOrphanedCompleted(
	ctx context.Context,
	key domain.HistoryKey,
) (*domain.CompletedEnrichment, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: invalid key %q", domain.ErrOrphanInvalidRequest, key)
	}
	table, predicate, err := historyTableAndPredicate(key.ContentType)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrOrphanInvalidRequest, err)
	}

	var (
		hash        string
		strategy    string
		summaryJSON string
		factJSON    string
		completedAt sql.NullTime
		revision    string
		orphaned    bool
		scanErr     error
	)
	if key.ContentType == domain.CategoryAnime {
		query := `SELECT torrent_hash, strategy, history_summary_json, history_result_json, completed_at, history_revision, orphaned
			FROM anime WHERE id = ? AND ` + animeCompletedPredicate
		scanErr = r.store.QueryRowContext(ctx, query, key.ID).Scan(
			&hash, &strategy, &summaryJSON, &factJSON, &completedAt, &revision, &orphaned,
		)
	} else {
		query := `SELECT torrent_hash, history_summary_json, history_result_json, completed_at, history_revision, orphaned
			FROM ` + table + ` WHERE id = ? AND ` + predicate
		scanErr = r.store.QueryRowContext(ctx, query, key.ID).Scan(
			&hash, &summaryJSON, &factJSON, &completedAt, &revision, &orphaned,
		)
	}
	if scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", domain.ErrOrphanNotFound, key)
		}
		return nil, fmt.Errorf("failed to read orphaned completed %s history: %w", key.ContentType, scanErr)
	}
	if !orphaned {
		return nil, fmt.Errorf("%w: %s", domain.ErrOrphanNotOrphaned, key)
	}

	summary, err := decodeHistorySummary(summaryJSON, key, hash, completedAt.Time, domain.HistoryRevision(revision))
	if err != nil {
		return nil, err
	}
	if key.ContentType == domain.CategoryAnime && summary.Strategy == "" {
		summary.Strategy = domain.AnimeStrategy(strategy)
	}
	fact, err := decodeHistoryFact(factJSON, key)
	if err != nil {
		return nil, err
	}
	artifacts, err := r.ListExternalArtifacts(ctx, key.ContentType, hash)
	if err != nil {
		return nil, err
	}
	return &domain.CompletedEnrichment{Summary: summary, Fact: fact, Artifacts: artifacts}, nil
}
