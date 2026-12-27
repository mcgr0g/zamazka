package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"zamazka/internal/domain"
)

// historyExecer объединяет общие операции *Store и *sql.Tx, чтобы публикация
// и удаление выполнялись в одной транзакции.
type historyExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const (
	kinoCompletedPredicate   = `applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`
	serialCompletedPredicate = `applied = 1 AND completed_at IS NOT NULL AND history_revision <> ''`
	animeCompletedPredicate  = `applied = 1 AND processing_status = 'completed' AND completed_at IS NOT NULL
		AND history_revision <> '' AND remux_finalization_json IS NULL`
)

func nullUint64(v uint64) any {
	if v == 0 {
		return nil
	}
	//nolint:gosec // G115: SQLite INTEGER хранит беззнаковое значение побитово
	return int64(v)
}

func uint64FromNull(v sql.NullInt64) uint64 {
	if !v.Valid || v.Int64 <= 0 {
		return 0
	}
	return uint64(v.Int64)
}

// historyTable возвращает имя основной таблицы для типа контента.
func historyTable(contentType domain.DownloadCategory) (string, error) {
	switch contentType {
	case domain.CategorySerial:
		return "serial", nil
	case domain.CategoryKino:
		return "kino", nil
	case domain.CategoryAnime:
		return "anime", nil
	default:
		return "", fmt.Errorf("unsupported content type %q", contentType)
	}
}

func decodeHistorySummary(
	raw string,
	key domain.HistoryKey,
	hash string,
	completedAt time.Time,
	revision domain.HistoryRevision,
) (domain.HistorySummary, error) {
	var summary domain.HistorySummary
	if raw == "" {
		return summary, fmt.Errorf("%w: empty summary for %s", domain.ErrHistoryReportCorrupted, key)
	}
	if err := json.Unmarshal([]byte(raw), &summary.HistorySummaryData); err != nil {
		return summary, fmt.Errorf("%w: summary for %s: %w", domain.ErrHistoryReportCorrupted, key, err)
	}
	summary.Key = key
	summary.TorrentHash = hash
	summary.CompletedAt = completedAt
	summary.Revision = revision
	return summary, nil
}

func decodeHistoryFact(raw string, key domain.HistoryKey) (domain.EnrichmentFact, error) {
	var fact domain.EnrichmentFact
	if raw == "" {
		return fact, fmt.Errorf("%w: empty fact for %s", domain.ErrHistoryReportCorrupted, key)
	}
	if err := json.Unmarshal([]byte(raw), &fact); err != nil {
		return fact, fmt.Errorf("%w: fact for %s: %w", domain.ErrHistoryReportCorrupted, key, err)
	}
	return fact, nil
}

// ListCompleted возвращает завершённые обогащения указанного типа контента.
// Для аниме возвращаются обе стратегии; разделение выполняет сервис.
func (r *Repository) ListCompleted(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
	var query string
	switch kind {
	case domain.CategorySerial:
		query = `SELECT id, torrent_hash, history_summary_json, completed_at, history_revision
			FROM serial WHERE ` + serialCompletedPredicate + `
			ORDER BY completed_at DESC, id DESC`
	case domain.CategoryKino:
		query = `SELECT id, torrent_hash, history_summary_json, completed_at, history_revision
			FROM kino WHERE ` + kinoCompletedPredicate + `
			ORDER BY completed_at DESC, id DESC`
	case domain.CategoryAnime:
		query = `SELECT id, torrent_hash, strategy, history_summary_json, completed_at, history_revision
			FROM anime WHERE ` + animeCompletedPredicate + `
			ORDER BY completed_at DESC, id DESC`
	default:
		return nil, fmt.Errorf("unsupported content type %q", kind)
	}

	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list completed %s history: %w", kind, err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]domain.HistorySummary, 0)
	for rows.Next() {
		var (
			id          string
			hash        string
			summaryJSON string
			completedAt sql.NullTime
			revision    string
			strategy    string
		)
		var scanErr error
		if kind == domain.CategoryAnime {
			scanErr = rows.Scan(&id, &hash, &strategy, &summaryJSON, &completedAt, &revision)
		} else {
			scanErr = rows.Scan(&id, &hash, &summaryJSON, &completedAt, &revision)
		}
		if scanErr != nil {
			return nil, fmt.Errorf("failed to scan completed %s history: %w", kind, scanErr)
		}
		key := domain.HistoryKey{ContentType: kind, ID: id}
		summary, decodeErr := decodeHistorySummary(
			summaryJSON, key, hash, completedAt.Time, domain.HistoryRevision(revision),
		)
		if decodeErr != nil {
			return nil, decodeErr
		}
		if kind == domain.CategoryAnime && summary.Strategy == "" {
			summary.Strategy = domain.AnimeStrategy(strategy)
		}
		items = append(items, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate completed %s history: %w", kind, err)
	}
	return items, nil
}

// GetCompleted читает агрегат завершённого обогащения по ключу.
func (r *Repository) GetCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: invalid key %q", domain.ErrHistoryNotFound, key)
	}
	table, err := historyTable(key.ContentType)
	if err != nil {
		return nil, err
	}
	predicate := animeCompletedPredicate
	switch key.ContentType {
	case domain.CategorySerial:
		predicate = serialCompletedPredicate
	case domain.CategoryKino:
		predicate = kinoCompletedPredicate
	}

	query := `SELECT torrent_hash, history_summary_json, history_result_json, completed_at, history_revision
		FROM ` + table + ` WHERE id = ? AND ` + predicate
	var (
		hash        string
		summaryJSON string
		factJSON    string
		completedAt sql.NullTime
		revision    string
	)
	if scanErr := r.store.QueryRowContext(ctx, query, key.ID).Scan(
		&hash, &summaryJSON, &factJSON, &completedAt, &revision,
	); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, key)
		}
		return nil, fmt.Errorf("failed to read completed %s history: %w", key.ContentType, scanErr)
	}

	summary, err := decodeHistorySummary(summaryJSON, key, hash, completedAt.Time, domain.HistoryRevision(revision))
	if err != nil {
		return nil, err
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

// RemoveCompleted транзакционно сверяет ревизию и удаляет агрегат вместе с зависимыми данными.
func (r *Repository) RemoveCompleted(ctx context.Context, key domain.HistoryKey, revision domain.HistoryRevision) error {
	if !key.Valid() {
		return fmt.Errorf("%w: invalid key %q", domain.ErrHistoryNotFound, key)
	}
	table, err := historyTable(key.ContentType)
	if err != nil {
		return err
	}
	predicate := animeCompletedPredicate
	switch key.ContentType {
	case domain.CategorySerial:
		predicate = serialCompletedPredicate
	case domain.CategoryKino:
		predicate = kinoCompletedPredicate
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove completed history transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var hash, storedRevision string
	if scanErr := tx.QueryRowContext(ctx,
		`SELECT torrent_hash, history_revision FROM `+table+` WHERE id = ? AND `+predicate,
		key.ID,
	).Scan(&hash, &storedRevision); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, key)
		}
		return fmt.Errorf("failed to read history revision: %w", scanErr)
	}
	if domain.HistoryRevision(storedRevision) != revision {
		return fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, key)
	}

	if dependentsErr := deleteHistoryDependents(ctx, tx, key.ContentType, hash); dependentsErr != nil {
		return dependentsErr
	}
	res, err := tx.ExecContext(ctx,
		`DELETE FROM `+table+` WHERE id = ? AND history_revision = ?`, //nolint:gosec // G202: table name comes from a fixed whitelist
		key.ID, storedRevision,
	)
	if err != nil {
		return fmt.Errorf("failed to delete history row: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read deleted history rows: %w", err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, key)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit remove completed history transaction: %w", err)
	}
	return nil
}

// deleteHistoryDependents удаляет внешние файлы и контрольные точки переупаковки записи истории.
func deleteHistoryDependents(ctx context.Context, tx *sql.Tx, contentType domain.DownloadCategory, hash string) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(contentType), hash,
	); err != nil {
		return fmt.Errorf("failed to delete history external files: %w", err)
	}
	if contentType != domain.CategoryAnime {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM anime_remux_episodes WHERE torrent_hash = ?`, hash,
	); err != nil {
		return fmt.Errorf("failed to delete history remux episodes: %w", err)
	}
	return nil
}

// ListExternalArtifacts читает реестр внешних файлов для пары «тип, хеш».
func (r *Repository) ListExternalArtifacts(
	ctx context.Context,
	contentType domain.DownloadCategory,
	hash string,
) ([]domain.ExternalArtifact, error) {
	return listExternalArtifacts(ctx, r.store, contentType, hash)
}

const externalArtifactSelectColumns = `content_type, torrent_hash, artifact_kind, file_path, source_path,
	device_id, inode, file_size, mtime_unix_nano`

func listExternalArtifacts(
	ctx context.Context,
	q interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	},
	contentType domain.DownloadCategory,
	hash string,
) ([]domain.ExternalArtifact, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+externalArtifactSelectColumns+`
		FROM external_files WHERE content_type = ? AND torrent_hash = ? ORDER BY id ASC`,
		string(contentType), hash,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list external artifacts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var artifacts []domain.ExternalArtifact
	for rows.Next() {
		var (
			art      domain.ExternalArtifact
			rawType  string
			rawKind  string
			deviceID sql.NullInt64
			inode    sql.NullInt64
		)
		if err := rows.Scan(
			&rawType, &art.TorrentHash, &rawKind, &art.FilePath, &art.SourcePath,
			&deviceID, &inode, &art.Identity.Size, &art.Identity.ModTimeUnixNano,
		); err != nil {
			return nil, fmt.Errorf("failed to scan external artifact: %w", err)
		}
		art.ContentType = domain.DownloadCategory(rawType)
		art.Kind = domain.ExternalArtifactKind(rawKind)
		art.Identity.DeviceID = uint64FromNull(deviceID)
		art.Identity.Inode = uint64FromNull(inode)
		artifacts = append(artifacts, art)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate external artifacts: %w", err)
	}
	return artifacts, nil
}

func normalizeFact(fact *domain.EnrichmentFact) domain.EnrichmentFact {
	normalized := *fact
	if normalized.ReportVersion == 0 {
		normalized.ReportVersion = domain.HistoryReportVersion
	}
	if normalized.Revision.Empty() {
		normalized.Revision = domain.HistoryRevision(domain.NewUUIDv7())
	}
	if normalized.CompletedAt.IsZero() {
		normalized.CompletedAt = time.Now().UTC()
	}
	if normalized.Summary.BasePath == "" {
		normalized.Summary.BasePath = normalized.TargetPath
	}
	if normalized.TagOutcome.Valid() {
		normalized.Summary.TagAssigned = normalized.TagOutcome == domain.RemuxTagAssigned
	}
	return normalized
}

func encodeFact(fact *domain.EnrichmentFact) (summaryJSON, factJSON string, err error) {
	summary, err := json.Marshal(fact.Summary)
	if err != nil {
		return "", "", fmt.Errorf("failed to marshal history summary: %w", err)
	}
	encoded, err := json.Marshal(fact)
	if err != nil {
		return "", "", fmt.Errorf("failed to marshal history fact: %w", err)
	}
	return string(summary), string(encoded), nil
}

func upsertFactFiles(
	ctx context.Context,
	q historyExecer,
	contentType domain.DownloadCategory,
	hash string,
	files []domain.HistoryFactFile,
) error {
	for i := range files {
		file := &files[i]
		if file.Path == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, upsertExternalArtifactQuery,
			string(contentType), hash, string(file.Kind), file.Path, file.SourcePath,
			nullUint64(file.Identity.DeviceID), nullUint64(file.Identity.Inode),
			file.Identity.Size, file.Identity.ModTimeUnixNano,
		); err != nil {
			return fmt.Errorf("failed to register history artifact %q: %w", file.Path, err)
		}
	}
	return nil
}

const kinoCompletedUpsertQuery = `INSERT INTO kino (
	id, torrent_hash, title, year, detected_base, detected_parts,
	custom_pattern, poster_url, mode, applied, orphaned, save_path,
	plan_json, plan_digest, completed_at, history_revision,
	history_summary_json, history_result_json, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(torrent_hash) DO UPDATE SET
	title = excluded.title,
	year = excluded.year,
	detected_base = excluded.detected_base,
	detected_parts = excluded.detected_parts,
	custom_pattern = excluded.custom_pattern,
	poster_url = excluded.poster_url,
	mode = excluded.mode,
	applied = 1,
	orphaned = excluded.orphaned,
	save_path = excluded.save_path,
	plan_json = excluded.plan_json,
	plan_digest = excluded.plan_digest,
	completed_at = excluded.completed_at,
	history_revision = excluded.history_revision,
	history_summary_json = excluded.history_summary_json,
	history_result_json = excluded.history_result_json,
	updated_at = CURRENT_TIMESTAMP`

// SaveCompletedKino атомарно публикует факт завершения фильма и возвращает UUID результата.
func (r *Repository) SaveCompletedKino(
	ctx context.Context,
	row *domain.Kino,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, error) {
	if row == nil || fact == nil {
		return domain.HistoryKey{}, fmt.Errorf("%w: kino publication requires row and fact", domain.ErrHistoryPublishFailed)
	}
	partsJSON, err := marshalStringSlice("detected_parts for kino", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	normalized := normalizeFact(fact)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, err
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("begin kino history publication: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, execErr := tx.ExecContext(ctx, kinoCompletedUpsertQuery,
		row.ID, row.TorrentHash, row.Title, row.Year, row.DetectedBase, partsJSON,
		row.CustomPattern, row.PosterURL, row.Mode, row.Orphaned, row.SavePath,
		row.PlanJSON, row.PlanDigest, normalized.CompletedAt,
		string(normalized.Revision), summaryJSON, factJSON,
	); execErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to publish kino history: %w", execErr)
	}

	var id string
	if scanErr := tx.QueryRowContext(ctx, `SELECT id FROM kino WHERE torrent_hash = ?`, row.TorrentHash).Scan(&id); scanErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to read published kino id: %w", scanErr)
	}
	if err := upsertFactFiles(ctx, tx, domain.CategoryKino, row.TorrentHash, normalized.Files); err != nil {
		return domain.HistoryKey{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, fmt.Errorf("commit kino history publication: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategoryKino, ID: id}, nil
}

const serialCompletedUpsertQuery = `INSERT INTO serial (
	id, torrent_hash, title, detected_base, custom_pattern,
	detected_parts, poster_url, mode, applied, orphaned, save_path,
	plan_json, plan_digest, completed_at, history_revision,
	history_summary_json, history_result_json, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(torrent_hash) DO UPDATE SET
	title = excluded.title,
	detected_base = excluded.detected_base,
	custom_pattern = excluded.custom_pattern,
	detected_parts = excluded.detected_parts,
	poster_url = excluded.poster_url,
	mode = excluded.mode,
	applied = 1,
	orphaned = excluded.orphaned,
	save_path = excluded.save_path,
	plan_json = excluded.plan_json,
	plan_digest = excluded.plan_digest,
	completed_at = excluded.completed_at,
	history_revision = excluded.history_revision,
	history_summary_json = excluded.history_summary_json,
	history_result_json = excluded.history_result_json,
	updated_at = CURRENT_TIMESTAMP`

// SaveCompletedSerial атомарно публикует факт завершения сериала и возвращает UUID результата.
func (r *Repository) SaveCompletedSerial(
	ctx context.Context,
	row *domain.Serial,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, error) {
	if row == nil || fact == nil {
		return domain.HistoryKey{}, fmt.Errorf("%w: serial publication requires row and fact", domain.ErrHistoryPublishFailed)
	}
	partsJSON, err := marshalStringSlice("detected_parts for serial", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	normalized := normalizeFact(fact)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, err
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("begin serial history publication: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, execErr := tx.ExecContext(ctx, serialCompletedUpsertQuery,
		row.ID, row.TorrentHash, row.Title, row.DetectedBase, row.CustomPattern,
		partsJSON, row.PosterURL, row.Mode, row.Orphaned, row.SavePath,
		row.PlanJSON, row.PlanDigest, normalized.CompletedAt,
		string(normalized.Revision), summaryJSON, factJSON,
	); execErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to publish serial history: %w", execErr)
	}

	var id string
	if scanErr := tx.QueryRowContext(ctx, `SELECT id FROM serial WHERE torrent_hash = ?`, row.TorrentHash).Scan(&id); scanErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to read published serial id: %w", scanErr)
	}
	if err := upsertFactFiles(ctx, tx, domain.CategorySerial, row.TorrentHash, normalized.Files); err != nil {
		return domain.HistoryKey{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, fmt.Errorf("commit serial history publication: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategorySerial, ID: id}, nil
}

const animeCompletedUpsertQuery = `INSERT INTO anime (
	id, torrent_hash, title, season, detected_base, detected_parts,
	strategy, mode, processing_status, processing_error, applied, orphaned, save_path,
	target_path, voice_groups_json, subtitle_groups_json, custom_pattern, poster_url, plan_json, plan_digest,
	completed_at, history_revision, history_summary_json, history_result_json,
	remux_finalization_json, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'completed', ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, CURRENT_TIMESTAMP)
ON CONFLICT(torrent_hash) DO UPDATE SET
	title = excluded.title,
	season = excluded.season,
	detected_base = excluded.detected_base,
	detected_parts = excluded.detected_parts,
	strategy = excluded.strategy,
	mode = excluded.mode,
	processing_status = 'completed',
	processing_error = excluded.processing_error,
	applied = 1,
	orphaned = excluded.orphaned,
	save_path = excluded.save_path,
	target_path = excluded.target_path,
	voice_groups_json = excluded.voice_groups_json,
	subtitle_groups_json = excluded.subtitle_groups_json,
	custom_pattern = excluded.custom_pattern,
	poster_url = excluded.poster_url,
	plan_json = excluded.plan_json,
	plan_digest = excluded.plan_digest,
	completed_at = excluded.completed_at,
	history_revision = excluded.history_revision,
	history_summary_json = excluded.history_summary_json,
	history_result_json = excluded.history_result_json,
	remux_finalization_json = NULL,
	updated_at = CURRENT_TIMESTAMP`

// SaveCompletedFlatRename атомарно публикует результат flat-rename вместе с внешними файлами.
func (r *Repository) SaveCompletedFlatRename(
	ctx context.Context,
	row *domain.Anime,
	fact *domain.EnrichmentFact,
	artifacts []domain.ExternalArtifact,
) (domain.HistoryKey, error) {
	if row == nil || fact == nil {
		return domain.HistoryKey{}, fmt.Errorf("%w: anime publication requires row and fact", domain.ErrHistoryPublishFailed)
	}
	if err := validateContentType(domain.CategoryAnime); err != nil {
		return domain.HistoryKey{}, err
	}
	partsJSON, err := marshalStringSlice("detected_parts for anime", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	voiceJSON, err := marshalStringSlice("voice_groups_json for anime", row.VoiceGroups)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	subtitleJSON, err := marshalStringSlice("subtitle_groups_json for anime", row.SubtitleGroups)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	normalized := normalizeFact(fact)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, err
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("begin flat-rename publication: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, execErr := tx.ExecContext(ctx, animeCompletedUpsertQuery,
		row.ID, row.TorrentHash, row.Title, row.Season, row.DetectedBase, partsJSON,
		row.Strategy, row.Mode, row.ProcessingError, row.Orphaned, row.SavePath,
		row.TargetPath, voiceJSON, subtitleJSON, row.CustomPattern, row.PosterURL, row.PlanJSON, row.PlanDigest,
		normalized.CompletedAt, string(normalized.Revision), summaryJSON, factJSON,
	); execErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to publish flat-rename history: %w", execErr)
	}

	var id string
	if scanErr := tx.QueryRowContext(ctx, `SELECT id FROM anime WHERE torrent_hash = ?`, row.TorrentHash).Scan(&id); scanErr != nil {
		return domain.HistoryKey{}, fmt.Errorf("failed to read published anime id: %w", scanErr)
	}
	if err := replaceAnimeHistoryArtifacts(ctx, tx, row.TorrentHash, artifacts); err != nil {
		return domain.HistoryKey{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, fmt.Errorf("commit flat-rename publication: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: id}, nil
}

// replaceAnimeHistoryArtifacts атомарно заменяет внешние файлы и очищает старые чекпоинты.
func replaceAnimeHistoryArtifacts(
	ctx context.Context,
	tx *sql.Tx,
	hash string,
	artifacts []domain.ExternalArtifact,
) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(domain.CategoryAnime), hash,
	); err != nil {
		return fmt.Errorf("failed to replace anime history artifacts: %w", err)
	}
	for i := range artifacts {
		artifact := &artifacts[i]
		if _, err := tx.ExecContext(ctx, upsertExternalArtifactQuery,
			string(domain.CategoryAnime), hash, string(artifact.Kind), artifact.FilePath, artifact.SourcePath,
			nullUint64(artifact.Identity.DeviceID), nullUint64(artifact.Identity.Inode),
			artifact.Identity.Size, artifact.Identity.ModTimeUnixNano,
		); err != nil {
			return fmt.Errorf("failed to register anime history artifact %q: %w", artifact.FilePath, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM anime_remux_episodes WHERE torrent_hash = ?`, hash,
	); err != nil {
		return fmt.Errorf("failed to clear anime history checkpoints: %w", err)
	}
	return nil
}

// historyQuerier объединяет QueryContext у *Store и *sql.Tx.
type historyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// findRemuxStage ищет подготовленную стадию по идентификатору попытки.
func findRemuxStage(
	ctx context.Context,
	q historyQuerier,
	id domain.RemuxFinalizationID,
) (rowID, rawStage string, found bool, err error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, remux_finalization_json FROM anime
		 WHERE remux_finalization_json IS NOT NULL AND remux_finalization_json <> ''`,
	)
	if err != nil {
		return "", "", false, fmt.Errorf("failed to find remux stage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var candidate string
		if scanErr := rows.Scan(&rowID, &candidate); scanErr != nil {
			return "", "", false, fmt.Errorf("failed to scan remux stage: %w", scanErr)
		}
		stage, parseErr := parseRemuxStage(candidate)
		if parseErr != nil {
			continue
		}
		if stage.ID == id {
			return rowID, candidate, true, nil
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return "", "", false, fmt.Errorf("failed to iterate remux stages: %w", rowsErr)
	}
	return "", "", false, nil
}

// remuxFinalizationStage хранится в anime.remux_finalization_json до публикации.
type remuxFinalizationStage struct {
	ID               domain.RemuxFinalizationID   `json:"id"`
	Tag              string                       `json:"tag,omitempty"`
	Fact             domain.EnrichmentFact        `json:"fact"`
	SupersededScopes []domain.HistoryScope        `json:"superseded_scopes,omitempty"`
	ReplaceHistory   *domain.HistoryReplaceTarget `json:"replace_history,omitempty"`
}

func parseRemuxStage(raw string) (remuxFinalizationStage, error) {
	var stage remuxFinalizationStage
	if raw == "" {
		return stage, fmt.Errorf("%w: empty stage", domain.ErrHistoryRemuxStageConflict)
	}
	if err := json.Unmarshal([]byte(raw), &stage); err != nil {
		return stage, fmt.Errorf("%w: %w", domain.ErrHistoryRemuxStageConflict, err)
	}
	if stage.ID.Empty() {
		return stage, fmt.Errorf("%w: stage without id", domain.ErrHistoryRemuxStageConflict)
	}
	return stage, nil
}

// GetRemuxFinalization возвращает подготовленную стадию переупаковки для хеша.
func (r *Repository) GetRemuxFinalization(ctx context.Context, hash string) (*domain.RemuxCompletion, error) {
	var raw sql.NullString
	if err := r.store.QueryRowContext(ctx,
		`SELECT remux_finalization_json FROM anime WHERE torrent_hash = ?`, hash,
	).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read remux finalization: %w", err)
	}
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	stage, err := parseRemuxStage(raw.String)
	if err != nil {
		return nil, err
	}
	return &domain.RemuxCompletion{
		ID:               stage.ID,
		TorrentHash:      hash,
		Tag:              stage.Tag,
		Fact:             stage.Fact,
		SupersededScopes: stage.SupersededScopes,
		ReplaceHistory:   stage.ReplaceHistory,
	}, nil
}

// ListRemuxFinalizations возвращает все подготовленные стадии финализации.
func (r *Repository) ListRemuxFinalizations(ctx context.Context) ([]domain.RemuxCompletion, error) {
	rows, err := r.store.QueryContext(ctx,
		`SELECT torrent_hash, remux_finalization_json FROM anime
		 WHERE remux_finalization_json IS NOT NULL AND remux_finalization_json <> ''
		 ORDER BY updated_at ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list remux finalizations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var stages []domain.RemuxCompletion
	for rows.Next() {
		var hash, raw string
		if err := rows.Scan(&hash, &raw); err != nil {
			return nil, fmt.Errorf("failed to scan remux finalization: %w", err)
		}
		stage, err := parseRemuxStage(raw)
		if err != nil {
			return nil, err
		}
		stages = append(stages, domain.RemuxCompletion{
			ID:               stage.ID,
			TorrentHash:      hash,
			Tag:              stage.Tag,
			Fact:             stage.Fact,
			SupersededScopes: stage.SupersededScopes,
			ReplaceHistory:   stage.ReplaceHistory,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate remux finalizations: %w", err)
	}
	return stages, nil
}

// StageRemuxCompletion фиксирует подготовленный результат переупаковки до публикации.
func (r *Repository) StageRemuxCompletion(
	ctx context.Context,
	completion *domain.RemuxCompletion,
) (domain.RemuxFinalizationID, error) {
	if completion == nil || completion.TorrentHash == "" {
		return "", fmt.Errorf("%w: stage requires torrent hash", domain.ErrHistoryRemuxStageConflict)
	}
	id := completion.ID
	if id.Empty() {
		id = domain.RemuxFinalizationID(domain.NewUUIDv7())
	}
	stage := remuxFinalizationStage{
		ID:               id,
		Tag:              completion.Tag,
		Fact:             completion.Fact,
		SupersededScopes: completion.SupersededScopes,
		ReplaceHistory:   completion.ReplaceHistory,
	}
	raw, err := json.Marshal(stage)
	if err != nil {
		return "", fmt.Errorf("failed to marshal remux stage: %w", err)
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin remux stage transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE anime SET remux_finalization_json = ?, updated_at = CURRENT_TIMESTAMP
		 WHERE torrent_hash = ? AND (remux_finalization_json IS NULL OR remux_finalization_json = '')`,
		string(raw), completion.TorrentHash,
	)
	if err != nil {
		return "", fmt.Errorf("failed to stage remux completion: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("failed to read staged remux rows: %w", err)
	}
	if affected == 0 {
		var exists int
		if scanErr := tx.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM anime WHERE torrent_hash = ?`, completion.TorrentHash,
		).Scan(&exists); scanErr != nil {
			return "", fmt.Errorf("failed to check anime for remux stage: %w", scanErr)
		}
		if exists == 0 {
			return "", fmt.Errorf("%w: anime %s", domain.ErrHistoryNotFound, completion.TorrentHash)
		}
		return "", fmt.Errorf("%w: anime %s already has prepared finalization",
			domain.ErrHistoryRemuxStageConflict, completion.TorrentHash)
	}

	if _, execErr := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(domain.CategoryAnime), completion.TorrentHash,
	); execErr != nil {
		return "", fmt.Errorf("failed to replace staged artifacts: %w", execErr)
	}
	if err := upsertFactFiles(ctx, tx, domain.CategoryAnime, completion.TorrentHash, completion.Fact.Files); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit remux stage: %w", err)
	}
	return id, nil
}

// PublishRemuxCompletion сверяет ID попытки и публикует подготовленный результат.
func (r *Repository) PublishRemuxCompletion(
	ctx context.Context,
	id domain.RemuxFinalizationID,
	tag domain.RemuxTagOutcome,
) (domain.HistoryKey, error) {
	if id.Empty() {
		return domain.HistoryKey{}, fmt.Errorf("%w: empty id", domain.ErrHistoryRemuxStageConflict)
	}
	if !tag.Valid() {
		return domain.HistoryKey{}, fmt.Errorf("%w: invalid tag outcome %q", domain.ErrHistoryRemuxStageConflict, tag)
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("begin remux publish transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rowID, rawStage, found, err := findRemuxStage(ctx, tx, id)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	if !found {
		return domain.HistoryKey{}, fmt.Errorf("%w: %s", domain.ErrHistoryRemuxStageConflict, id)
	}

	stage, err := parseRemuxStage(rawStage)
	if err != nil {
		return domain.HistoryKey{}, err
	}
	fact, summaryJSON, factJSON, warning, err := preparePublishedRemuxFact(&stage, tag)
	if err != nil {
		return domain.HistoryKey{}, err
	}

	var publishedID string
	if stage.ReplaceHistory != nil {
		publishedID, err = publishRemuxReplaceTx(ctx, tx, rowID, rawStage, &stage, &fact, summaryJSON, factJSON, warning)
		if err != nil {
			return domain.HistoryKey{}, err
		}
	} else {
		publishedID = rowID
		res, execErr := tx.ExecContext(ctx,
			`UPDATE anime SET
				completed_at = ?, history_revision = ?, history_summary_json = ?, history_result_json = ?,
				applied = 1, processing_status = 'completed', processing_error = ?,
				remux_finalization_json = NULL, updated_at = CURRENT_TIMESTAMP
			 WHERE id = ? AND remux_finalization_json = ?`,
			fact.CompletedAt, string(fact.Revision), summaryJSON, factJSON, warning, rowID, rawStage,
		)
		if execErr != nil {
			return domain.HistoryKey{}, fmt.Errorf("failed to publish remux completion: %w", execErr)
		}
		affected, affErr := res.RowsAffected()
		if affErr != nil {
			return domain.HistoryKey{}, fmt.Errorf("failed to read published remux rows: %w", affErr)
		}
		if affected != 1 {
			return domain.HistoryKey{}, fmt.Errorf("%w: %s changed concurrently", domain.ErrHistoryRemuxStageConflict, id)
		}
		if _, delErr := tx.ExecContext(ctx,
			`DELETE FROM anime_remux_episodes WHERE torrent_hash = (SELECT torrent_hash FROM anime WHERE id = ?)`, rowID,
		); delErr != nil {
			return domain.HistoryKey{}, fmt.Errorf("failed to clear published remux checkpoints: %w", delErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, fmt.Errorf("commit remux publication: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: publishedID}, nil
}

// preparePublishedRemuxFact дополняет подготовленный факт исходом тега и ревизией публикации.
func preparePublishedRemuxFact(
	stage *remuxFinalizationStage,
	tag domain.RemuxTagOutcome,
) (fact domain.EnrichmentFact, summaryJSON, factJSON, warning string, err error) {
	fact = stage.Fact
	if fact.ReportVersion == 0 {
		fact.ReportVersion = domain.HistoryReportVersion
	}
	fact.Revision = domain.HistoryRevision(domain.NewUUIDv7())
	if fact.CompletedAt.IsZero() {
		fact.CompletedAt = time.Now().UTC()
	}
	fact.TagOutcome = tag
	if fact.Tag == "" {
		fact.Tag = stage.Tag
	}
	fact.Summary.TagAssigned = tag == domain.RemuxTagAssigned
	fact.Summary.RemuxTag = fact.Tag
	summaryJSON, factJSON, err = encodeFact(&fact)
	if err != nil {
		return fact, "", "", "", err
	}
	switch tag {
	case domain.RemuxTagNotAssigned:
		warning = "remux tag was not assigned in qbittorrent"
	case domain.RemuxTagUnknown:
		warning = "remux tag assignment outcome is unknown"
	}
	return fact, summaryJSON, factJSON, warning, nil
}

// ResetRemuxCompletion сбрасывает подготовленную стадию в failed с типизированным исходом.
func (r *Repository) ResetRemuxCompletion(
	ctx context.Context,
	id domain.RemuxFinalizationID,
) (domain.RemuxResetResult, error) {
	result := domain.RemuxResetResult{ID: id}
	if id.Empty() {
		result.Outcome = domain.RemuxResetMissing
		return result, nil
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("begin remux reset transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rowID, rawStage, found, err := findRemuxStage(ctx, tx, id)
	if err != nil {
		return result, err
	}
	if !found {
		result.Outcome = domain.RemuxResetMissing
		return result, nil
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE anime SET remux_finalization_json = NULL, processing_status = 'failed',
			processing_error = CASE WHEN processing_error = '' THEN ? ELSE processing_error END,
			applied = 0, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND remux_finalization_json = ?`,
		"remux finalization was reset for a rebuild", rowID, rawStage,
	)
	if err != nil {
		return result, fmt.Errorf("failed to reset remux stage: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return result, fmt.Errorf("failed to read reset remux rows: %w", err)
	}
	if affected != 1 {
		result.Outcome = domain.RemuxResetStale
		return result, nil
	}
	if restoreErr := restoreSupersededArtifacts(ctx, tx, rowID, rawStage); restoreErr != nil {
		return result, restoreErr
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("commit remux reset: %w", err)
	}
	result.Outcome = domain.RemuxResetCompleted
	return result, nil
}

// restoreSupersededArtifacts возвращает пути замещённых артефактов из сбрасываемой стадии
// обратно в external_files, чтобы последующая пересборка не потеряла их и не оставила сиротами.
func restoreSupersededArtifacts(ctx context.Context, tx *sql.Tx, rowID, rawStage string) error {
	stage, parseErr := parseRemuxStage(rawStage)
	if parseErr != nil || len(stage.SupersededScopes) == 0 {
		return nil
	}
	var files []domain.HistoryFactFile
	for i := range stage.SupersededScopes {
		scope := &stage.SupersededScopes[i]
		for j := range scope.Paths {
			p := &scope.Paths[j]
			if p.Path == "" {
				continue
			}
			files = append(files, domain.HistoryFactFile{
				Kind:     p.Kind,
				Path:     p.Path,
				Identity: p.Identity,
			})
		}
	}
	if len(files) == 0 {
		return nil
	}
	var hash string
	if err := tx.QueryRowContext(ctx, `SELECT torrent_hash FROM anime WHERE id = ?`, rowID).Scan(&hash); err != nil {
		return fmt.Errorf("failed to resolve torrent hash for reset stage: %w", err)
	}
	return upsertFactFiles(ctx, tx, domain.CategoryAnime, hash, files)
}
