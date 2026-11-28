package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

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

func (r *Repository) GetSerialByHash(ctx context.Context, hash string) (*domain.Serial, error) {
	query := `SELECT id, torrent_hash, title, detected_base, custom_pattern, 
	                 detected_parts, poster_url, mode, applied, orphaned, save_path, 
	                 created_at, updated_at 
	          FROM serial WHERE torrent_hash = ?`

	var s domain.Serial
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, hash).Scan(
		&s.ID, &s.TorrentHash, &s.Title, &s.DetectedBase, &s.CustomPattern,
		&partsJSON, &s.PosterURL, &s.Mode, &s.Applied, &s.Orphaned, &s.SavePath,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("serial not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch serial by hash: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &s.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal detected_parts for serial: %w", err)
	}

	return &s, nil
}

func (r *Repository) FindSerialByPath(ctx context.Context, savePath string) (*domain.Serial, error) {
	query := `SELECT id, torrent_hash, title, detected_base, custom_pattern, 
	                 detected_parts, poster_url, mode, applied, orphaned, save_path, 
	                 created_at, updated_at 
	          FROM serial WHERE save_path = ? AND orphaned = 0`

	var s domain.Serial
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, savePath).Scan(
		&s.ID, &s.TorrentHash, &s.Title, &s.DetectedBase, &s.CustomPattern,
		&partsJSON, &s.PosterURL, &s.Mode, &s.Applied, &s.Orphaned, &s.SavePath,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil // Перезагрузки нет, это чистый импорт
		}
		return nil, fmt.Errorf("failed to find serial by path: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &s.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal parts on find serial: %w", err)
	}

	return &s, nil
}

func (r *Repository) SaveSerial(ctx context.Context, s *domain.Serial) error {
	partsBytes, err := json.Marshal(s.DetectedParts)
	if err != nil {
		return fmt.Errorf("failed to marshal detected_parts for serial: %w", err)
	}

	query := `INSERT INTO serial (
		id, torrent_hash, title, detected_base, custom_pattern, 
		detected_parts, poster_url, mode, applied, orphaned, save_path, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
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
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		s.ID, s.TorrentHash, s.Title, s.DetectedBase, s.CustomPattern,
		string(partsBytes), s.PosterURL, s.Mode, s.Applied, s.Orphaned, s.SavePath,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert serial: %w", err)
	}

	return nil
}

// --- Реализация для Кино (Kino) ---

func (r *Repository) GetKinoByHash(ctx context.Context, hash string) (*domain.Kino, error) {
	query := `SELECT id, torrent_hash, title, year, detected_base, detected_parts, 
	                 poster_url, mode, applied, orphaned, save_path, created_at, updated_at 
	          FROM kino WHERE torrent_hash = ?`

	var k domain.Kino
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, hash).Scan(
		&k.ID, &k.TorrentHash, &k.Title, &k.Year, &k.DetectedBase, &partsJSON,
		&k.PosterURL, &k.Mode, &k.Applied, &k.Orphaned, &k.SavePath,
		&k.CreatedAt, &k.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("kino not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch kino by hash: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &k.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal detected_parts for kino: %w", err)
	}

	return &k, nil
}

func (r *Repository) FindKinoByPath(ctx context.Context, savePath string) (*domain.Kino, error) {
	query := `SELECT id, torrent_hash, title, year, detected_base, detected_parts, 
	                 poster_url, mode, applied, orphaned, save_path, created_at, updated_at 
	          FROM kino WHERE save_path = ? AND orphaned = 0`

	var k domain.Kino
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, savePath).Scan(
		&k.ID, &k.TorrentHash, &k.Title, &k.Year, &k.DetectedBase, &partsJSON,
		&k.PosterURL, &k.Mode, &k.Applied, &k.Orphaned, &k.SavePath,
		&k.CreatedAt, &k.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to find kino by path: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &k.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal parts on find kino: %w", err)
	}

	return &k, nil
}

func (r *Repository) SaveKino(ctx context.Context, k *domain.Kino) error {
	partsBytes, err := json.Marshal(k.DetectedParts)
	if err != nil {
		return fmt.Errorf("failed to marshal detected_parts for kino: %w", err)
	}

	query := `INSERT INTO kino (
		id, torrent_hash, title, year, detected_base, detected_parts, 
		poster_url, mode, applied, orphaned, save_path, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(torrent_hash) DO UPDATE SET
		title = excluded.title,
		year = excluded.year,
		detected_base = excluded.detected_base,
		detected_parts = excluded.detected_parts,
		poster_url = excluded.poster_url,
		mode = excluded.mode,
		applied = excluded.applied,
		orphaned = excluded.orphaned,
		save_path = excluded.save_path,
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		k.ID, k.TorrentHash, k.Title, k.Year, k.DetectedBase, string(partsBytes),
		k.PosterURL, k.Mode, k.Applied, k.Orphaned, k.SavePath,
	)
	if err != nil {
		return fmt.Errorf("failed to upsert kino: %w", err)
	}

	return nil
}

// --- Реализация для Аниме (Anime) ---

func (r *Repository) GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error) {
	query := `SELECT id, torrent_hash, title, season, detected_base, detected_parts, 
	                 strategy, mode, processing_status, applied, orphaned, save_path, 
	                 target_path, voice_preference, subs_preference, created_at, updated_at 
	          FROM anime WHERE torrent_hash = ?`

	var a domain.Anime
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, hash).Scan(
		&a.ID, &a.TorrentHash, &a.Title, &a.Season, &a.DetectedBase, &partsJSON,
		&a.Strategy, &a.Mode, &a.ProcessingStatus, &a.Applied, &a.Orphaned, &a.SavePath,
		&a.TargetPath, &a.VoicePreference, &a.SubsPreference, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("anime not found for hash %s: %w", hash, err)
		}
		return nil, fmt.Errorf("failed to fetch anime by hash: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &a.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal detected_parts for anime: %w", err)
	}

	return &a, nil
}

func (r *Repository) FindAnimeByPath(ctx context.Context, savePath string) (*domain.Anime, error) {
	query := `SELECT id, torrent_hash, title, season, detected_base, detected_parts, 
	                 strategy, mode, processing_status, applied, orphaned, save_path, 
	                 target_path, voice_preference, subs_preference, created_at, updated_at 
	          FROM anime WHERE save_path = ? AND orphaned = 0`

	var a domain.Anime
	var partsJSON string

	err := r.store.QueryRowContext(ctx, query, savePath).Scan(
		&a.ID, &a.TorrentHash, &a.Title, &a.Season, &a.DetectedBase, &partsJSON,
		&a.Strategy, &a.Mode, &a.ProcessingStatus, &a.Applied, &a.Orphaned, &a.SavePath,
		&a.TargetPath, &a.VoicePreference, &a.SubsPreference, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to find anime by path: %w", err)
	}

	if err := json.Unmarshal([]byte(partsJSON), &a.DetectedParts); err != nil {
		return nil, fmt.Errorf("failed to unmarshal parts on find anime: %w", err)
	}

	return &a, nil
}

func (r *Repository) SaveAnime(ctx context.Context, a *domain.Anime) error {
	partsBytes, err := json.Marshal(a.DetectedParts)
	if err != nil {
		return fmt.Errorf("failed to marshal detected_parts for anime: %w", err)
	}

	query := `INSERT INTO anime (
		id, torrent_hash, title, season, detected_base, detected_parts, 
		strategy, mode, processing_status, applied, orphaned, save_path, 
		target_path, voice_preference, subs_preference, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
	ON CONFLICT(torrent_hash) DO UPDATE SET
		title = excluded.title,
		season = excluded.season,
		detected_base = excluded.detected_base,
		detected_parts = excluded.detected_parts,
		strategy = excluded.strategy,
		mode = excluded.mode,
		processing_status = excluded.processing_status,
		applied = excluded.applied,
		orphaned = excluded.orphaned,
		save_path = excluded.save_path,
		target_path = excluded.target_path,
		voice_preference = excluded.voice_preference,
		subs_preference = excluded.subs_preference,
		updated_at = CURRENT_TIMESTAMP`

	_, err = r.store.ExecContext(ctx, query,
		a.ID, a.TorrentHash, a.Title, a.Season, a.DetectedBase, string(partsBytes),
		a.Strategy, a.Mode, a.ProcessingStatus, a.Applied, a.Orphaned, a.SavePath,
		a.TargetPath, a.VoicePreference, a.SubsPreference,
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
