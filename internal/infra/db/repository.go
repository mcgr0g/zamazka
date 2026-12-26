package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"zamazka/internal/domain"
)

// Наш репозиторий пассивно удовлетворяет интерфейсу processor.MediaRepository
// благодаря механизму утиной типизации.
type Repository struct {
	store  *Store
	logger *slog.Logger
}

// NewRepository создает инстанс репозитория. Метод не возвращает error,
// так как вся критическая инициализация (открытие файла и миграции) уже успешно прошла внутри db.New.
func NewRepository(store *Store, logger *slog.Logger) *Repository {
	return &Repository{
		store:  store,
		logger: logger, // передавать logger.New("repository")
	}
}

// --- Реализация для Сериалов (Serial) ---

const serialSelectColumns = `id, torrent_hash, title, detected_base, custom_pattern,
	detected_parts, poster_url, mode, applied, orphaned, save_path,
	plan_json, plan_digest, created_at, updated_at`

func scanSerialRow(row rowScanner) (*domain.Serial, error) {
	var s domain.Serial
	var detectedBase, customPattern, partsJSON, posterURL, planJSON, planDigest sql.NullString

	if err := row.Scan(
		&s.ID, &s.TorrentHash, &s.Title, &detectedBase, &customPattern,
		&partsJSON, &posterURL, &s.Mode, &s.Applied, &s.Orphaned, &s.SavePath,
		&planJSON, &planDigest, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return nil, err
	}

	s.DetectedBase = detectedBase.String
	s.CustomPattern = customPattern.String
	s.PosterURL = posterURL.String
	s.PlanJSON = planJSON.String
	s.PlanDigest = planDigest.String

	if err := unmarshalOptionalStringSlice("detected_parts for serial", partsJSON, &s.DetectedParts); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *Repository) GetSerialByHash(ctx context.Context, hash string) (*domain.Serial, error) {
	query := `SELECT ` + serialSelectColumns + ` FROM serial WHERE torrent_hash = ?`
	s, err := scanSerialRow(r.store.QueryRowContext(ctx, query, hash))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("serial not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch serial by hash: %w", err)
	}
	return s, nil
}

func (r *Repository) FindSerialByPath(ctx context.Context, savePath string) (*domain.Serial, error) {
	query := `SELECT ` + serialSelectColumns + ` FROM serial WHERE save_path = ? AND orphaned = 0`
	s, err := scanSerialRow(r.store.QueryRowContext(ctx, query, savePath))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil // Перезагрузки нет, это чистый импорт
		}
		return nil, fmt.Errorf("failed to find serial by path: %w", err)
	}
	return s, nil
}

func (r *Repository) SaveSerial(ctx context.Context, s *domain.Serial) error {
	partsJSON, err := marshalStringSlice("detected_parts for serial", s.DetectedParts)
	if err != nil {
		return err
	}

	query := `INSERT INTO serial (
		id, torrent_hash, title, detected_base, custom_pattern,
		detected_parts, poster_url, mode, applied, orphaned, save_path,
		plan_json, plan_digest, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(torrent_hash) DO UPDATE SET
		title = excluded.title,
		detected_base = excluded.detected_base,
		custom_pattern = excluded.custom_pattern,
		detected_parts = excluded.detected_parts,
		poster_url = excluded.poster_url,
		mode = excluded.mode,
		applied = excluded.applied,
		orphaned = excluded.orphaned,
		save_path = excluded.save_path,
		plan_json = excluded.plan_json,
		plan_digest = excluded.plan_digest,
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		s.ID, s.TorrentHash, s.Title, s.DetectedBase, s.CustomPattern,
		partsJSON, s.PosterURL, s.Mode, s.Applied, s.Orphaned, s.SavePath,
		s.PlanJSON, s.PlanDigest,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert serial: %w", err)
	}

	return nil
}

// --- Реализация для Кино (Kino) ---

const kinoSelectColumns = `id, torrent_hash, title, year, detected_base, detected_parts,
	custom_pattern, poster_url, mode, applied, orphaned, save_path,
	plan_json, plan_digest, created_at, updated_at`

func scanKinoRow(row rowScanner) (*domain.Kino, error) {
	var k domain.Kino
	var year, detectedBase, partsJSON, customPattern, posterURL, planJSON, planDigest sql.NullString

	if err := row.Scan(
		&k.ID, &k.TorrentHash, &k.Title, &year, &detectedBase, &partsJSON,
		&customPattern, &posterURL, &k.Mode, &k.Applied, &k.Orphaned, &k.SavePath,
		&planJSON, &planDigest, &k.CreatedAt, &k.UpdatedAt,
	); err != nil {
		return nil, err
	}

	k.Year = year.String
	k.DetectedBase = detectedBase.String
	k.CustomPattern = customPattern.String
	k.PosterURL = posterURL.String
	k.PlanJSON = planJSON.String
	k.PlanDigest = planDigest.String

	if err := unmarshalOptionalStringSlice("detected_parts for kino", partsJSON, &k.DetectedParts); err != nil {
		return nil, err
	}
	return &k, nil
}

func (r *Repository) GetKinoByHash(ctx context.Context, hash string) (*domain.Kino, error) {
	query := `SELECT ` + kinoSelectColumns + ` FROM kino WHERE torrent_hash = ?`
	k, err := scanKinoRow(r.store.QueryRowContext(ctx, query, hash))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("kino not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch kino by hash: %w", err)
	}
	return k, nil
}

func (r *Repository) FindKinoByPath(ctx context.Context, savePath string) (*domain.Kino, error) {
	query := `SELECT ` + kinoSelectColumns + ` FROM kino WHERE save_path = ? AND orphaned = 0`
	k, err := scanKinoRow(r.store.QueryRowContext(ctx, query, savePath))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to find kino by path: %w", err)
	}
	return k, nil
}

func (r *Repository) SaveKino(ctx context.Context, k *domain.Kino) error {
	partsJSON, err := marshalStringSlice("detected_parts for kino", k.DetectedParts)
	if err != nil {
		return err
	}

	query := `INSERT INTO kino (
		id, torrent_hash, title, year, detected_base, detected_parts,
		custom_pattern, poster_url, mode, applied, orphaned, save_path,
		plan_json, plan_digest, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(torrent_hash) DO UPDATE SET
		title = excluded.title,
		year = excluded.year,
		detected_base = excluded.detected_base,
		detected_parts = excluded.detected_parts,
		custom_pattern = excluded.custom_pattern,
		poster_url = excluded.poster_url,
		mode = excluded.mode,
		applied = excluded.applied,
		orphaned = excluded.orphaned,
		save_path = excluded.save_path,
		plan_json = excluded.plan_json,
		plan_digest = excluded.plan_digest,
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		k.ID, k.TorrentHash, k.Title, k.Year, k.DetectedBase, partsJSON,
		k.CustomPattern, k.PosterURL, k.Mode, k.Applied, k.Orphaned, k.SavePath,
		k.PlanJSON, k.PlanDigest,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert kino: %w", err)
	}

	return nil
}

// --- Реализация для Аниме (Anime) ---

type rowScanner interface {
	Scan(dest ...any) error
}

const animeSelectColumns = `id, torrent_hash, title, season, detected_base, detected_parts,
	strategy, mode, processing_status, processing_error, applied, orphaned, save_path,
	target_path, voice_groups_json, subtitle_groups_json, custom_pattern, poster_url, plan_json, plan_digest, created_at, updated_at`

func scanAnimeRow(row rowScanner) (*domain.Anime, error) {
	var a domain.Anime
	var detectedBase, partsJSON, targetPath, voiceJSON, subtitleJSON, customPattern, posterURL, planJSON, planDigest sql.NullString

	if err := row.Scan(
		&a.ID, &a.TorrentHash, &a.Title, &a.Season, &detectedBase, &partsJSON,
		&a.Strategy, &a.Mode, &a.ProcessingStatus, &a.ProcessingError, &a.Applied, &a.Orphaned, &a.SavePath,
		&targetPath, &voiceJSON, &subtitleJSON, &customPattern, &posterURL, &planJSON, &planDigest, &a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		return nil, err
	}

	a.DetectedBase = detectedBase.String
	a.TargetPath = targetPath.String
	a.CustomPattern = customPattern.String
	a.PosterURL = posterURL.String
	a.PlanJSON = planJSON.String
	a.PlanDigest = planDigest.String

	if err := unmarshalOptionalStringSlice("detected_parts for anime", partsJSON, &a.DetectedParts); err != nil {
		return nil, err
	}
	if err := unmarshalOptionalStringSlice("voice_groups_json for anime", voiceJSON, &a.VoiceGroups); err != nil {
		return nil, err
	}
	if err := unmarshalOptionalStringSlice("subtitle_groups_json for anime", subtitleJSON, &a.SubtitleGroups); err != nil {
		return nil, err
	}
	return &a, nil
}

func unmarshalOptionalStringSlice(column string, raw sql.NullString, dest *[]string) error {
	if !raw.Valid || raw.String == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw.String), dest); err != nil {
		return fmt.Errorf("failed to unmarshal %s: %w", column, err)
	}
	return nil
}

func marshalStringSlice(name string, items []string) (string, error) {
	if items == nil {
		items = []string{}
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("failed to marshal %s: %w", name, err)
	}
	return string(encoded), nil
}

func (r *Repository) GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error) {
	query := `SELECT ` + animeSelectColumns + ` FROM anime WHERE torrent_hash = ?`
	a, err := scanAnimeRow(r.store.QueryRowContext(ctx, query, hash))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("anime not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch anime by hash: %w", err)
	}
	return a, nil
}

func (r *Repository) FindAnimeByPath(ctx context.Context, savePath string) (*domain.Anime, error) {
	query := `SELECT ` + animeSelectColumns + ` FROM anime WHERE save_path = ? AND orphaned = 0`
	a, err := scanAnimeRow(r.store.QueryRowContext(ctx, query, savePath))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to find anime by path: %w", err)
	}
	return a, nil
}

func (r *Repository) SaveAnime(ctx context.Context, a *domain.Anime) error {
	partsJSON, err := marshalStringSlice("detected_parts for anime", a.DetectedParts)
	if err != nil {
		return err
	}
	voiceJSON, err := marshalStringSlice("voice_groups_json for anime", a.VoiceGroups)
	if err != nil {
		return err
	}
	subtitleJSON, err := marshalStringSlice("subtitle_groups_json for anime", a.SubtitleGroups)
	if err != nil {
		return err
	}

	query := `INSERT INTO anime (
		id, torrent_hash, title, season, detected_base, detected_parts,
		strategy, mode, processing_status, processing_error, applied, orphaned, save_path,
		target_path, voice_groups_json, subtitle_groups_json, custom_pattern, poster_url, plan_json, plan_digest, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(torrent_hash) DO UPDATE SET
		title = excluded.title,
		season = excluded.season,
		detected_base = excluded.detected_base,
		detected_parts = excluded.detected_parts,
		strategy = excluded.strategy,
		mode = excluded.mode,
		processing_status = excluded.processing_status,
		processing_error = excluded.processing_error,
		applied = excluded.applied,
		orphaned = excluded.orphaned,
		save_path = excluded.save_path,
		target_path = excluded.target_path,
		voice_groups_json = excluded.voice_groups_json,
		subtitle_groups_json = excluded.subtitle_groups_json,
		custom_pattern = excluded.custom_pattern,
		poster_url = excluded.poster_url,
		plan_json = excluded.plan_json,
		plan_digest = excluded.plan_digest,
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		a.ID, a.TorrentHash, a.Title, a.Season, a.DetectedBase, partsJSON,
		a.Strategy, a.Mode, a.ProcessingStatus, a.ProcessingError, a.Applied, a.Orphaned, a.SavePath,
		a.TargetPath, voiceJSON, subtitleJSON, a.CustomPattern, a.PosterURL, a.PlanJSON, a.PlanDigest,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert anime: %w", err)
	}
	return nil
}

func (r *Repository) UpdateAnimeStatus(ctx context.Context, id, status string) error {
	query := `UPDATE anime SET processing_status = ?, updated_at = CURRENT_TIMESTAMP 
		WHERE id = ?`
	_, err := r.store.ExecContext(ctx, query, status, id)
	if err != nil {
		return fmt.Errorf("failed to update anime status: %w", err)
	}
	return nil
}

// UpdateAnimeProcessingStatus обновляет статус фоновой обработки аниме, текст ошибки или предупреждения и флаг применения.
func (r *Repository) UpdateAnimeProcessingStatus(ctx context.Context, hash, status, errText string, applied bool) error {
	query := `UPDATE anime
		SET processing_status = ?, processing_error = ?, applied = ?, updated_at = CURRENT_TIMESTAMP
		WHERE torrent_hash = ?`
	if _, err := r.store.ExecContext(ctx, query, status, errText, applied, hash); err != nil {
		return fmt.Errorf("failed to update anime processing status: %w", err)
	}
	return nil
}

const upsertRemuxEpisodeQuery = `INSERT INTO anime_remux_episodes (
	torrent_hash, episode_number, target_name, target_file_path, video_path,
	audio_paths_json, subtitle_paths_json, font_paths_json, build_fingerprint, file_size, completed_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(torrent_hash, episode_number) DO UPDATE SET
	target_name = excluded.target_name,
	target_file_path = excluded.target_file_path,
	video_path = excluded.video_path,
	audio_paths_json = excluded.audio_paths_json,
	subtitle_paths_json = excluded.subtitle_paths_json,
	font_paths_json = excluded.font_paths_json,
	build_fingerprint = excluded.build_fingerprint,
	file_size = excluded.file_size,
	completed_at = CURRENT_TIMESTAMP`

// UpsertRemuxEpisode сохраняет или обновляет контрольную точку завершённого эпизода переупаковки.
//
//nolint:gocritic // hugeParam: контракт HistoryStore принимает запись эпизода по значению
func (r *Repository) UpsertRemuxEpisode(ctx context.Context, hash string, rec domain.AnimeCompletedEpisodeRecord) error {
	audioJSON, err := marshalStringSlice("audio_paths_json", rec.AudioPaths)
	if err != nil {
		return err
	}
	subtitleJSON, err := marshalStringSlice("subtitle_paths_json", rec.SubtitlePaths)
	if err != nil {
		return err
	}
	fontJSON, err := marshalStringSlice("font_paths_json", rec.FontPaths)
	if err != nil {
		return err
	}

	if _, err := r.store.ExecContext(ctx, upsertRemuxEpisodeQuery,
		hash, rec.EpisodeNumber, rec.TargetName, rec.TargetFilePath, rec.VideoPath,
		audioJSON, subtitleJSON, fontJSON, rec.BuildFingerprint, rec.FileSize,
	); err != nil {
		return fmt.Errorf("failed to upsert remux episode %d: %w", rec.EpisodeNumber, err)
	}
	return nil
}

// DeleteRemuxEpisodes удаляет все контрольные точки переупаковки для указанного хеша.
func (r *Repository) DeleteRemuxEpisodes(ctx context.Context, hash string) error {
	if _, err := r.store.ExecContext(ctx, `DELETE FROM anime_remux_episodes WHERE torrent_hash = ?`, hash); err != nil {
		return fmt.Errorf("failed to delete remux episodes: %w", err)
	}
	return nil
}

const upsertExternalArtifactQuery = `INSERT INTO external_files (
	content_type, torrent_hash, artifact_kind, file_path, source_path,
	device_id, inode, file_size, mtime_unix_nano
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(content_type, torrent_hash, file_path) DO UPDATE SET
	artifact_kind = excluded.artifact_kind,
	source_path = excluded.source_path,
	device_id = excluded.device_id,
	inode = excluded.inode,
	file_size = excluded.file_size,
	mtime_unix_nano = excluded.mtime_unix_nano`

func validateContentType(contentType domain.DownloadCategory) error {
	switch contentType {
	case domain.CategorySerial, domain.CategoryKino, domain.CategoryAnime:
		return nil
	default:
		return fmt.Errorf("unsupported content type %q", contentType)
	}
}

// UpsertExternalArtifact сохраняет или обновляет запись о внешнем файле в реестре external_files.
//
//nolint:gocritic // hugeParam: контракт HistoryStore принимает запись артефакта по значению
func (r *Repository) UpsertExternalArtifact(ctx context.Context, artifact domain.ExternalArtifact) error {
	if err := validateContentType(artifact.ContentType); err != nil {
		return err
	}
	if _, err := r.store.ExecContext(ctx, upsertExternalArtifactQuery,
		string(artifact.ContentType), artifact.TorrentHash, string(artifact.Kind), artifact.FilePath, artifact.SourcePath,
		nullUint64(artifact.Identity.DeviceID), nullUint64(artifact.Identity.Inode),
		artifact.Identity.Size, artifact.Identity.ModTimeUnixNano,
	); err != nil {
		return fmt.Errorf("failed to upsert external artifact: %w", err)
	}
	return nil
}

// ReplaceExternalArtifacts транзакционно заменяет набор внешних артефактов для указанного типа контента и хеша.
func (r *Repository) ReplaceExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string, artifacts []domain.ExternalArtifact) error {
	if err := validateContentType(contentType); err != nil {
		return err
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replace external artifacts transaction: %w", err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	if _, execErr := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(contentType), hash,
	); execErr != nil {
		return fmt.Errorf("failed to clear external artifacts: %w", execErr)
	}

	for _, artifact := range artifacts {
		if _, execErr := tx.ExecContext(ctx, upsertExternalArtifactQuery,
			string(contentType), hash, string(artifact.Kind), artifact.FilePath, artifact.SourcePath,
			nullUint64(artifact.Identity.DeviceID), nullUint64(artifact.Identity.Inode),
			artifact.Identity.Size, artifact.Identity.ModTimeUnixNano,
		); execErr != nil {
			return fmt.Errorf("failed to insert external artifact %q: %w", artifact.FilePath, execErr)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replace external artifacts transaction: %w", err)
	}
	return nil
}

// RecoverStaleAnimeProcessing переводит зависшие на старте задачи переупаковки из processing в failed
// с сохранением чекпоинтов. Подготовленная финализация не считается прерванной сборкой.
func (r *Repository) RecoverStaleAnimeProcessing(ctx context.Context) (int64, error) {
	query := `UPDATE anime
		SET processing_status = ?,
		    processing_error = CASE WHEN processing_error = '' THEN ? ELSE processing_error END,
		    applied = 0,
		    updated_at = CURRENT_TIMESTAMP
		WHERE processing_status = ?
		  AND (remux_finalization_json IS NULL OR remux_finalization_json = '')`
	res, err := r.store.ExecContext(ctx, query,
		string(domain.StatusFailed),
		"processing interrupted before completion",
		string(domain.StatusProcessing),
	)
	if err != nil {
		return 0, fmt.Errorf("failed to recover stale anime processing: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to count recovered anime processing rows: %w", err)
	}
	return affected, nil
}

// ListAnimeStatesByHashes возвращает статусы фоновой переупаковки аниме для указанных хешей.
func (r *Repository) ListAnimeStatesByHashes(ctx context.Context, hashes []string) (map[string]domain.AnimeHistoryState, error) {
	states := make(map[string]domain.AnimeHistoryState)
	if len(hashes) == 0 {
		return states, nil
	}

	placeholders := make([]string, len(hashes))
	args := make([]any, len(hashes))
	for i, h := range hashes {
		placeholders[i] = "?"
		args[i] = h
	}

	query := fmt.Sprintf(
		`SELECT torrent_hash, processing_status, processing_error, applied,
		        remux_finalization_json IS NOT NULL AND remux_finalization_json <> ''
		 FROM anime WHERE torrent_hash IN (%s)`,
		strings.Join(placeholders, ", "),
	)

	rows, err := r.store.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list anime states by hashes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var st domain.AnimeHistoryState
		var status string
		if err := rows.Scan(&st.TorrentHash, &status, &st.ProcessingError, &st.Applied, &st.HasPreparedFinalization); err != nil {
			return nil, fmt.Errorf("failed to scan anime state: %w", err)
		}
		st.ProcessingStatus = domain.AnimeProcessingStatus(status)
		states[st.TorrentHash] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate anime states: %w", err)
	}

	return states, nil
}

// DeletePendingByHash транзакционно удаляет незавершённую (applied = 0) запись попытки
// вместе со связанными контрольными точками переупаковки и внешними артефактами.
func (r *Repository) DeletePendingByHash(ctx context.Context, contentType domain.DownloadCategory, hash string) error {
	var query string
	switch contentType {
	case domain.CategorySerial:
		query = `DELETE FROM serial WHERE torrent_hash = ? AND applied = 0`
	case domain.CategoryKino:
		query = `DELETE FROM kino WHERE torrent_hash = ? AND applied = 0`
	case domain.CategoryAnime:
		query = `DELETE FROM anime
			WHERE torrent_hash = ?
			  AND applied = 0
			  AND processing_status <> 'processing'
			  AND (remux_finalization_json IS NULL OR remux_finalization_json = '')`
	default:
		return fmt.Errorf("unsupported content type %q", contentType)
	}

	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete pending %s transaction: %w", contentType, err)
	}
	defer func() {
		_ = tx.Rollback()
	}()

	res, err := tx.ExecContext(ctx, query, hash)
	if err != nil {
		return fmt.Errorf("failed to delete pending %s record: %w", contentType, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read deleted %s rows: %w", contentType, err)
	}

	if affected > 0 {
		if _, execErr := tx.ExecContext(ctx,
			`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
			string(contentType), hash,
		); execErr != nil {
			return fmt.Errorf("failed to delete pending %s external artifacts: %w", contentType, execErr)
		}
		if contentType == domain.CategoryAnime {
			if _, execErr := tx.ExecContext(ctx,
				`DELETE FROM anime_remux_episodes WHERE torrent_hash = ?`,
				hash,
			); execErr != nil {
				return fmt.Errorf("failed to delete pending anime remux episodes: %w", execErr)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete pending %s transaction: %w", contentType, err)
	}
	return nil
}

// GetIncompleteRemux возвращает read-only контрольную точку незавершённой или сбойной переупаковки аниме.
func (r *Repository) GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error) {
	animeQuery := `SELECT processing_status, target_path
		FROM anime
		WHERE torrent_hash = ? AND strategy = 'remux' AND (processing_status IN ('failed', 'processing') OR applied = 0)`

	var status string
	var targetPath sql.NullString
	err := r.store.QueryRowContext(ctx, animeQuery, hash).Scan(&status, &targetPath)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to fetch incomplete remux anime: %w", err)
	}

	episodesQuery := `SELECT episode_number, target_name, target_file_path, video_path,
		audio_paths_json, subtitle_paths_json, font_paths_json, build_fingerprint, file_size
		FROM anime_remux_episodes
		WHERE torrent_hash = ?
		ORDER BY episode_number ASC`

	rows, err := r.store.QueryContext(ctx, episodesQuery, hash)
	if err != nil {
		return nil, fmt.Errorf("failed to list completed remux episodes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var episodes []domain.AnimeCompletedEpisodeRecord
	for rows.Next() {
		var ep domain.AnimeCompletedEpisodeRecord
		var audioJSON, subtitleJSON, fontJSON string
		if err := rows.Scan(
			&ep.EpisodeNumber,
			&ep.TargetName,
			&ep.TargetFilePath,
			&ep.VideoPath,
			&audioJSON,
			&subtitleJSON,
			&fontJSON,
			&ep.BuildFingerprint,
			&ep.FileSize,
		); err != nil {
			return nil, fmt.Errorf("failed to scan completed remux episode: %w", err)
		}
		if err := unmarshalRemuxEpisodePaths(ep.EpisodeNumber, audioJSON, subtitleJSON, fontJSON, &ep); err != nil {
			return nil, err
		}
		episodes = append(episodes, ep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate completed remux episodes: %w", err)
	}

	if len(episodes) == 0 {
		return nil, nil
	}

	return &domain.AnimeRemuxCheckpoint{
		TorrentHash:       hash,
		ProcessingStatus:  domain.AnimeProcessingStatus(status),
		TargetPath:        targetPath.String,
		CompletedEpisodes: episodes,
	}, nil
}

// ListAnimeTargetPathOwners возвращает карту занятых целевых путей аниме (file_path -> torrent_hash)
// для всех загрузок, кроме excludeHash, по таблицам external_files и anime_remux_episodes.
func (r *Repository) ListAnimeTargetPathOwners(ctx context.Context, excludeHash string) (map[string]string, error) {
	query := `SELECT file_path, torrent_hash
		FROM external_files
		WHERE content_type = ? AND torrent_hash <> ?
		UNION
		SELECT target_file_path, torrent_hash
		FROM anime_remux_episodes
		WHERE torrent_hash <> ?`

	rows, err := r.store.QueryContext(ctx, query, string(domain.CategoryAnime), excludeHash, excludeHash)
	if err != nil {
		return nil, fmt.Errorf("failed to list anime target path owners: %w", err)
	}
	defer func() { _ = rows.Close() }()

	owners := make(map[string]string)
	for rows.Next() {
		var filePath, ownerHash string
		if scanErr := rows.Scan(&filePath, &ownerHash); scanErr != nil {
			return nil, fmt.Errorf("failed to scan anime target path owner: %w", scanErr)
		}
		if filePath != "" && ownerHash != "" {
			owners[filePath] = ownerHash
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("failed to iterate anime target path owners: %w", rowsErr)
	}
	return owners, nil
}

func unmarshalRemuxEpisodePaths(episodeNumber int, audioJSON, subtitleJSON, fontJSON string, ep *domain.AnimeCompletedEpisodeRecord) error {
	targets := []struct {
		name string
		raw  string
		dest *[]string
	}{
		{name: "audio_paths_json", raw: audioJSON, dest: &ep.AudioPaths},
		{name: "subtitle_paths_json", raw: subtitleJSON, dest: &ep.SubtitlePaths},
		{name: "font_paths_json", raw: fontJSON, dest: &ep.FontPaths},
	}
	for _, target := range targets {
		if err := json.Unmarshal([]byte(target.raw), target.dest); err != nil {
			return fmt.Errorf("failed to unmarshal %s for episode %d: %w", target.name, episodeNumber, err)
		}
	}
	return nil
}
