package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

type rawPostActionRow struct {
	hash          string
	title         string
	year          sql.NullString
	season        int
	strategy      string
	targetPath    sql.NullString
	mode          string
	customPattern sql.NullString
	posterURL     sql.NullString
	savePath      string
	planJSON      sql.NullString
	planDigest    sql.NullString
	summaryJSON   string
	factJSON      string
	completedAt   sql.NullTime
	revision      string
}

func (r *Repository) fetchPostActionRow(ctx context.Context, key domain.HistoryKey) (*rawPostActionRow, error) {
	var raw rawPostActionRow
	var err error

	switch key.ContentType {
	case domain.CategoryKino:
		query := `SELECT torrent_hash, title, year, mode, custom_pattern, poster_url,
			save_path, plan_json, plan_digest, history_summary_json, history_result_json,
			completed_at, history_revision
			FROM kino WHERE id = ? AND ` + kinoCompletedPredicate
		err = r.store.QueryRowContext(ctx, query, key.ID).Scan(
			&raw.hash, &raw.title, &raw.year, &raw.mode, &raw.customPattern, &raw.posterURL,
			&raw.savePath, &raw.planJSON, &raw.planDigest, &raw.summaryJSON, &raw.factJSON,
			&raw.completedAt, &raw.revision,
		)
	case domain.CategorySerial:
		query := `SELECT torrent_hash, title, mode, custom_pattern, poster_url,
			save_path, plan_json, plan_digest, history_summary_json, history_result_json,
			completed_at, history_revision
			FROM serial WHERE id = ? AND ` + serialCompletedPredicate
		err = r.store.QueryRowContext(ctx, query, key.ID).Scan(
			&raw.hash, &raw.title, &raw.mode, &raw.customPattern, &raw.posterURL,
			&raw.savePath, &raw.planJSON, &raw.planDigest, &raw.summaryJSON, &raw.factJSON,
			&raw.completedAt, &raw.revision,
		)
	case domain.CategoryAnime:
		query := `SELECT torrent_hash, title, season, strategy, target_path, mode, custom_pattern,
			poster_url, save_path, plan_json, plan_digest, history_summary_json, history_result_json,
			completed_at, history_revision
			FROM anime WHERE id = ? AND ` + animeCompletedPredicate
		err = r.store.QueryRowContext(ctx, query, key.ID).Scan(
			&raw.hash, &raw.title, &raw.season, &raw.strategy, &raw.targetPath, &raw.mode,
			&raw.customPattern, &raw.posterURL, &raw.savePath, &raw.planJSON, &raw.planDigest,
			&raw.summaryJSON, &raw.factJSON, &raw.completedAt, &raw.revision,
		)
	default:
		return nil, fmt.Errorf("unsupported content type %q", key.ContentType)
	}

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, key)
		}
		return nil, fmt.Errorf("failed to read completed %s post-action record: %w", key.ContentType, err)
	}
	return &raw, nil
}

// GetCompletedForPostActions загружает завершённую запись истории со всеми данными,
// необходимыми для редактирования названия/паттерна, управления постером и nfo-файлом.
func (r *Repository) GetCompletedForPostActions(ctx context.Context, key domain.HistoryKey) (*domain.PostActionRecord, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: invalid key %q", domain.ErrHistoryNotFound, key)
	}

	raw, err := r.fetchPostActionRow(ctx, key)
	if err != nil {
		return nil, err
	}

	summary, err := decodeHistorySummary(
		raw.summaryJSON, key, raw.hash, raw.completedAt.Time, domain.HistoryRevision(raw.revision),
	)
	if err != nil {
		return nil, err
	}
	fact, err := decodeHistoryFact(raw.factJSON, key)
	if err != nil {
		return nil, err
	}
	artifacts, err := r.ListExternalArtifacts(ctx, key.ContentType, raw.hash)
	if err != nil {
		return nil, err
	}

	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary:   summary,
			Fact:      fact,
			Artifacts: artifacts,
		},
		Title:         raw.title,
		Year:          raw.year.String,
		Season:        raw.season,
		MovieVersion:  fact.MovieVersion,
		Mode:          raw.mode,
		CustomPattern: raw.customPattern.String,
		PosterURL:     raw.posterURL.String,
		SavePath:      raw.savePath,
		TargetPath:    raw.targetPath.String,
		Strategy:      domain.AnimeStrategy(raw.strategy),
		PlanJSON:      raw.planJSON.String,
		PlanDigest:    raw.planDigest.String,
	}

	if key.ContentType == domain.CategoryAnime && rec.Strategy == domain.StrategyRemux {
		episodes, epErr := r.listRemuxEpisodes(ctx, raw.hash)
		if epErr != nil {
			return nil, epErr
		}
		rec.RemuxEpisodes = episodes
	}
	return rec, nil
}

func (r *Repository) listRemuxEpisodes(ctx context.Context, hash string) ([]domain.AnimeCompletedEpisodeRecord, error) {
	rows, err := r.store.QueryContext(ctx, `SELECT episode_number, target_name, target_file_path, video_path,
		audio_paths_json, subtitle_paths_json, font_paths_json, build_fingerprint, file_size
		FROM anime_remux_episodes
		WHERE torrent_hash = ?
		ORDER BY episode_number ASC`, hash,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list remux episodes for post-actions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var episodes []domain.AnimeCompletedEpisodeRecord
	for rows.Next() {
		var ep domain.AnimeCompletedEpisodeRecord
		var audioJSON, subtitleJSON, fontJSON string
		if scanErr := rows.Scan(
			&ep.EpisodeNumber,
			&ep.TargetName,
			&ep.TargetFilePath,
			&ep.VideoPath,
			&audioJSON,
			&subtitleJSON,
			&fontJSON,
			&ep.BuildFingerprint,
			&ep.FileSize,
		); scanErr != nil {
			return nil, fmt.Errorf("failed to scan remux episode for post-actions: %w", scanErr)
		}
		if decodeErr := unmarshalRemuxEpisodePaths(ep.EpisodeNumber, audioJSON, subtitleJSON, fontJSON, &ep); decodeErr != nil {
			return nil, decodeErr
		}
		episodes = append(episodes, ep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate remux episodes for post-actions: %w", err)
	}
	return episodes, nil
}

// UpdateCompletedPostActions атомарно проверяет ревизию завершённой записи,
// обновляет метаданные, опубликованный факт, дельту external_files и (при необходимости)
// контрольные точки anime_remux_episodes. Поля plan_json и plan_digest не изменяются.
func (r *Repository) UpdateCompletedPostActions(ctx context.Context, update *domain.PostActionDBUpdate) error {
	if update == nil || !update.Key.Valid() || update.ExpectedRevision.Empty() || update.NewRevision.Empty() {
		return fmt.Errorf("%w: update requires valid key, expected revision, and new revision", domain.ErrPostActionInvalidRequest)
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin post-action update transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	hash, err := verifyCompletedRevisionTx(ctx, tx, update.Key, update.ExpectedRevision)
	if err != nil {
		return err
	}

	fact := update.Fact
	fact.Revision = update.NewRevision
	summaryJSON, factJSON, err := encodeFact(&fact)
	if err != nil {
		return err
	}

	if updateErr := updateCompletedRowTx(ctx, tx, update, summaryJSON, factJSON); updateErr != nil {
		return updateErr
	}
	if deltaErr := applyExternalArtifactDeltaTx(ctx, tx, update.Key.ContentType, hash, update.RemoveArtifactPaths, update.UpsertArtifacts); deltaErr != nil {
		return deltaErr
	}
	if update.Key.ContentType == domain.CategoryAnime && update.ReplaceRemuxEpisodes {
		if epErr := replaceRemuxEpisodesTx(ctx, tx, hash, update.RemuxEpisodes); epErr != nil {
			return epErr
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit post-action update transaction: %w", err)
	}
	return nil
}

func verifyCompletedRevisionTx(
	ctx context.Context,
	tx *sql.Tx,
	key domain.HistoryKey,
	expected domain.HistoryRevision,
) (string, error) {
	var query string
	switch key.ContentType {
	case domain.CategoryKino:
		query = `SELECT torrent_hash, history_revision FROM kino WHERE id = ? AND ` + kinoCompletedPredicate
	case domain.CategorySerial:
		query = `SELECT torrent_hash, history_revision FROM serial WHERE id = ? AND ` + serialCompletedPredicate
	case domain.CategoryAnime:
		query = `SELECT torrent_hash, history_revision FROM anime WHERE id = ? AND ` + animeCompletedPredicate
	default:
		return "", fmt.Errorf("unsupported content type %q", key.ContentType)
	}

	var hash, storedRevision string
	if err := tx.QueryRowContext(ctx, query, key.ID).Scan(&hash, &storedRevision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, key)
		}
		return "", fmt.Errorf("failed to read history revision for post-action: %w", err)
	}
	if domain.HistoryRevision(storedRevision) != expected {
		return "", fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, key)
	}
	return hash, nil
}

func updateCompletedRowTx(
	ctx context.Context,
	tx *sql.Tx,
	update *domain.PostActionDBUpdate,
	summaryJSON string,
	factJSON string,
) error {
	var (
		res sql.Result
		err error
	)
	switch update.Key.ContentType {
	case domain.CategoryKino:
		res, err = tx.ExecContext(ctx, `UPDATE kino SET
			title = ?, year = ?, mode = ?, custom_pattern = ?, poster_url = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND history_revision = ?`,
			update.Title, update.Year, update.Mode, update.CustomPattern, update.PosterURL,
			string(update.NewRevision), summaryJSON, factJSON,
			update.Key.ID, string(update.ExpectedRevision),
		)
	case domain.CategorySerial:
		res, err = tx.ExecContext(ctx, `UPDATE serial SET
			title = ?, mode = ?, custom_pattern = ?, poster_url = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND history_revision = ?`,
			update.Title, update.Mode, update.CustomPattern, update.PosterURL,
			string(update.NewRevision), summaryJSON, factJSON,
			update.Key.ID, string(update.ExpectedRevision),
		)
	case domain.CategoryAnime:
		res, err = tx.ExecContext(ctx, `UPDATE anime SET
			title = ?, season = ?, mode = ?, custom_pattern = ?, poster_url = ?, target_path = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND history_revision = ?`,
			update.Title, update.Season, update.Mode, update.CustomPattern, update.PosterURL, update.TargetPath,
			string(update.NewRevision), summaryJSON, factJSON,
			update.Key.ID, string(update.ExpectedRevision),
		)
	default:
		return fmt.Errorf("unsupported content type %q", update.Key.ContentType)
	}
	if err != nil {
		return fmt.Errorf("failed to update completed %s post-actions: %w", update.Key.ContentType, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read updated post-action rows: %w", err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, update.Key)
	}
	return nil
}

func applyExternalArtifactDeltaTx(
	ctx context.Context,
	tx *sql.Tx,
	contentType domain.DownloadCategory,
	hash string,
	removePaths []string,
	upserts []domain.ExternalArtifact,
) error {
	for _, p := range removePaths {
		if p == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ? AND file_path = ?`,
			string(contentType), hash, p,
		); err != nil {
			return fmt.Errorf("failed to remove external artifact %q: %w", p, err)
		}
	}
	for i := range upserts {
		art := &upserts[i]
		if art.FilePath == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, upsertExternalArtifactQuery,
			string(contentType), hash, string(art.Kind), art.FilePath, art.SourcePath,
			nullUint64(art.Identity.DeviceID), nullUint64(art.Identity.Inode),
			art.Identity.Size, art.Identity.ModTimeUnixNano,
		); err != nil {
			return fmt.Errorf("failed to upsert external artifact %q: %w", art.FilePath, err)
		}
	}
	return nil
}

func replaceRemuxEpisodesTx(
	ctx context.Context,
	tx *sql.Tx,
	hash string,
	episodes []domain.AnimeCompletedEpisodeRecord,
) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM anime_remux_episodes WHERE torrent_hash = ?`, hash,
	); err != nil {
		return fmt.Errorf("failed to clear remux episodes: %w", err)
	}
	for i := range episodes {
		ep := &episodes[i]
		audioJSON, err := marshalStringSlice("audio_paths_json", ep.AudioPaths)
		if err != nil {
			return err
		}
		subtitleJSON, err := marshalStringSlice("subtitle_paths_json", ep.SubtitlePaths)
		if err != nil {
			return err
		}
		fontJSON, err := marshalStringSlice("font_paths_json", ep.FontPaths)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, upsertRemuxEpisodeQuery,
			hash, ep.EpisodeNumber, ep.TargetName, ep.TargetFilePath, ep.VideoPath,
			audioJSON, subtitleJSON, fontJSON, ep.BuildFingerprint, ep.FileSize,
		); err != nil {
			return fmt.Errorf("failed to insert remux episode %d: %w", ep.EpisodeNumber, err)
		}
	}
	return nil
}

// ListForeignExternalPaths возвращает карту file_path -> torrent_hash для всех записей
// external_files, принадлежащих другим раздачам (torrent_hash <> excludeHash).
// Если root не пуст, возвращаются только пути, находящиеся строго внутри root.
func (r *Repository) ListForeignExternalPaths(ctx context.Context, excludeHash, root string) (map[string]string, error) {
	rows, err := r.store.QueryContext(ctx,
		`SELECT file_path, torrent_hash FROM external_files WHERE torrent_hash <> ?`,
		excludeHash,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list foreign external paths: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cleanRoot := ""
	if root != "" {
		cleanRoot = filepath.Clean(root)
	}

	owners := make(map[string]string)
	for rows.Next() {
		var filePath, ownerHash string
		if scanErr := rows.Scan(&filePath, &ownerHash); scanErr != nil {
			return nil, fmt.Errorf("failed to scan foreign external path: %w", scanErr)
		}
		if filePath == "" || ownerHash == "" {
			continue
		}
		if cleanRoot != "" && !isPathWithinRoot(cleanRoot, filePath) {
			continue
		}
		owners[filePath] = ownerHash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate foreign external paths: %w", err)
	}
	return owners, nil
}

func isPathWithinRoot(cleanRoot, targetPath string) bool {
	rel, err := filepath.Rel(cleanRoot, filepath.Clean(targetPath))
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
