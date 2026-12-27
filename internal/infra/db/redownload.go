package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"zamazka/internal/domain"
)

const completedHashesUnionQuery = `
	SELECT torrent_hash FROM kino WHERE ` + kinoCompletedPredicate + `
	UNION
	SELECT torrent_hash FROM serial WHERE ` + serialCompletedPredicate + `
	UNION
	SELECT torrent_hash FROM anime WHERE ` + animeCompletedPredicate

const completedHashExistsQuery = `SELECT EXISTS(
	SELECT 1 FROM kino WHERE torrent_hash = ? AND ` + kinoCompletedPredicate + `
	UNION ALL
	SELECT 1 FROM serial WHERE torrent_hash = ? AND ` + serialCompletedPredicate + `
	UNION ALL
	SELECT 1 FROM anime WHERE torrent_hash = ? AND ` + animeCompletedPredicate + `
)`

// ListCompletedHashes возвращает множество всех torrent_hash из завершённой истории
// по всем трём типам контента (kino ∪ serial ∪ anime).
func (r *Repository) ListCompletedHashes(ctx context.Context) (map[string]struct{}, error) {
	rows, err := r.store.QueryContext(ctx, completedHashesUnionQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to list completed history hashes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	hashes := make(map[string]struct{})
	for rows.Next() {
		var hash string
		if scanErr := rows.Scan(&hash); scanErr != nil {
			return nil, fmt.Errorf("failed to scan completed history hash: %w", scanErr)
		}
		if trimmed := strings.TrimSpace(hash); trimmed != "" {
			hashes[trimmed] = struct{}{}
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("failed to iterate completed history hashes: %w", rowsErr)
	}
	return hashes, nil
}

// IsCompletedHash сообщает, присутствует ли хеш в завершённой истории любого типа контента.
func (r *Repository) IsCompletedHash(ctx context.Context, hash string) (bool, error) {
	trimmed := strings.TrimSpace(hash)
	if trimmed == "" {
		return false, nil
	}
	var exists int
	if err := r.store.QueryRowContext(ctx, completedHashExistsQuery, trimmed, trimmed, trimmed).Scan(&exists); err != nil {
		return false, fmt.Errorf("failed to check completed history hash: %w", err)
	}
	return exists == 1, nil
}

// ListCompletedForRedownload возвращает все опубликованные завершённые записи указанного типа
// (включая orphaned = 1) с постоянными данными для сопоставления и сборки плана перезагрузки.
func (r *Repository) ListCompletedForRedownload(
	ctx context.Context,
	contentType domain.DownloadCategory,
) ([]domain.RedownloadHistoryCandidate, error) {
	switch contentType {
	case domain.CategoryKino:
		return r.listKinoCandidates(ctx)
	case domain.CategorySerial:
		return r.listSerialCandidates(ctx)
	case domain.CategoryAnime:
		return r.listAnimeCandidates(ctx)
	default:
		return nil, fmt.Errorf("unsupported content type %q", contentType)
	}
}

func (r *Repository) listKinoCandidates(ctx context.Context) ([]domain.RedownloadHistoryCandidate, error) {
	query := `SELECT id, torrent_hash, title, year, custom_pattern, poster_url, orphaned, save_path,
		plan_json, history_revision, history_result_json
		FROM kino WHERE ` + kinoCompletedPredicate + ` ORDER BY completed_at DESC, id DESC`
	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list kino redownload candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	candidates := make([]domain.RedownloadHistoryCandidate, 0)
	for rows.Next() {
		var (
			id, hash, title, revision, factJSON, savePath string
			year, customPattern, posterURL, planJSON      sql.NullString
			orphaned                                      bool
		)
		if scanErr := rows.Scan(
			&id, &hash, &title, &year, &customPattern, &posterURL, &orphaned, &savePath,
			&planJSON, &revision, &factJSON,
		); scanErr != nil {
			return nil, fmt.Errorf("failed to scan kino redownload candidate: %w", scanErr)
		}
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: id}
		fact, decErr := decodeHistoryFact(factJSON, key)
		if decErr != nil {
			return nil, decErr
		}
		candidates = append(candidates, domain.RedownloadHistoryCandidate{
			Key:           key,
			TorrentHash:   hash,
			Revision:      domain.HistoryRevision(revision),
			Orphaned:      orphaned,
			Title:         title,
			Year:          year.String,
			CustomPattern: customPattern.String,
			PosterURL:     posterURL.String,
			SavePath:      savePath,
			PlanJSON:      planJSON.String,
			Snapshot:      decodeSnapshotFromPlanJSON(domain.CategoryKino, planJSON.String),
			Fact:          fact,
		})
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("failed to iterate kino redownload candidates: %w", rowsErr)
	}
	return r.attachCandidateArtifacts(ctx, domain.CategoryKino, candidates)
}

func (r *Repository) listSerialCandidates(ctx context.Context) ([]domain.RedownloadHistoryCandidate, error) {
	query := `SELECT id, torrent_hash, title, custom_pattern, poster_url, orphaned, save_path,
		plan_json, history_revision, history_result_json
		FROM serial WHERE ` + serialCompletedPredicate + ` ORDER BY completed_at DESC, id DESC`
	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list serial redownload candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	candidates := make([]domain.RedownloadHistoryCandidate, 0)
	for rows.Next() {
		var (
			id, hash, title, revision, factJSON, savePath string
			customPattern, posterURL, planJSON            sql.NullString
			orphaned                                      bool
		)
		if scanErr := rows.Scan(
			&id, &hash, &title, &customPattern, &posterURL, &orphaned, &savePath,
			&planJSON, &revision, &factJSON,
		); scanErr != nil {
			return nil, fmt.Errorf("failed to scan serial redownload candidate: %w", scanErr)
		}
		key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: id}
		fact, decErr := decodeHistoryFact(factJSON, key)
		if decErr != nil {
			return nil, decErr
		}
		candidates = append(candidates, domain.RedownloadHistoryCandidate{
			Key:           key,
			TorrentHash:   hash,
			Revision:      domain.HistoryRevision(revision),
			Orphaned:      orphaned,
			Title:         title,
			CustomPattern: customPattern.String,
			PosterURL:     posterURL.String,
			SavePath:      savePath,
			PlanJSON:      planJSON.String,
			Snapshot:      decodeSnapshotFromPlanJSON(domain.CategorySerial, planJSON.String),
			Fact:          fact,
		})
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("failed to iterate serial redownload candidates: %w", rowsErr)
	}
	return r.attachCandidateArtifacts(ctx, domain.CategorySerial, candidates)
}

func (r *Repository) listAnimeCandidates(ctx context.Context) ([]domain.RedownloadHistoryCandidate, error) {
	query := `SELECT id, torrent_hash, title, season, strategy, orphaned, save_path, target_path,
		voice_groups_json, subtitle_groups_json, custom_pattern, poster_url,
		plan_json, history_revision, history_result_json
		FROM anime WHERE ` + animeCompletedPredicate + ` ORDER BY completed_at DESC, id DESC`
	rows, err := r.store.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list anime redownload candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	candidates := make([]domain.RedownloadHistoryCandidate, 0)
	for rows.Next() {
		cand, scanErr := scanAnimeCandidate(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		candidates = append(candidates, cand)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("failed to iterate anime redownload candidates: %w", rowsErr)
	}
	return r.attachCandidateArtifacts(ctx, domain.CategoryAnime, candidates)
}

func scanAnimeCandidate(row rowScanner) (domain.RedownloadHistoryCandidate, error) {
	var (
		id, hash, title, strategy, savePath, revision, factJSON  string
		targetPath, voiceJSON, subJSON, customPattern, posterURL sql.NullString
		planJSON                                                 sql.NullString
		season                                                   int
		orphaned                                                 bool
	)
	if err := row.Scan(
		&id, &hash, &title, &season, &strategy, &orphaned, &savePath, &targetPath,
		&voiceJSON, &subJSON, &customPattern, &posterURL,
		&planJSON, &revision, &factJSON,
	); err != nil {
		return domain.RedownloadHistoryCandidate{}, fmt.Errorf("failed to scan anime redownload candidate: %w", err)
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: id}
	fact, err := decodeHistoryFact(factJSON, key)
	if err != nil {
		return domain.RedownloadHistoryCandidate{}, err
	}
	var voiceGroups, subGroups []string
	if err := unmarshalOptionalStringSlice("voice_groups_json for anime", voiceJSON, &voiceGroups); err != nil {
		return domain.RedownloadHistoryCandidate{}, err
	}
	if err := unmarshalOptionalStringSlice("subtitle_groups_json for anime", subJSON, &subGroups); err != nil {
		return domain.RedownloadHistoryCandidate{}, err
	}
	return domain.RedownloadHistoryCandidate{
		Key:            key,
		TorrentHash:    hash,
		Revision:       domain.HistoryRevision(revision),
		Orphaned:       orphaned,
		Title:          title,
		Season:         season,
		CustomPattern:  customPattern.String,
		PosterURL:      posterURL.String,
		SavePath:       savePath,
		TargetPath:     targetPath.String,
		Strategy:       domain.AnimeStrategy(strategy),
		VoiceGroups:    voiceGroups,
		SubtitleGroups: subGroups,
		PlanJSON:       planJSON.String,
		Snapshot:       decodeSnapshotFromPlanJSON(domain.CategoryAnime, planJSON.String),
		Fact:           fact,
	}, nil
}

func (r *Repository) attachCandidateArtifacts(
	ctx context.Context,
	contentType domain.DownloadCategory,
	candidates []domain.RedownloadHistoryCandidate,
) ([]domain.RedownloadHistoryCandidate, error) {
	for i := range candidates {
		arts, err := r.ListExternalArtifacts(ctx, contentType, candidates[i].TorrentHash)
		if err != nil {
			return nil, err
		}
		candidates[i].Artifacts = arts
	}
	return candidates, nil
}

func decodeSnapshotFromPlanJSON(contentType domain.DownloadCategory, planJSON string) domain.InputSnapshot {
	trimmed := strings.TrimSpace(planJSON)
	if trimmed == "" {
		return domain.InputSnapshot{}
	}
	switch contentType {
	case domain.CategoryKino:
		var plan domain.MovieRenamePlan
		if json.Unmarshal([]byte(trimmed), &plan) == nil {
			return plan.Snapshot
		}
	case domain.CategorySerial:
		var plan domain.SeriesRenamePlan
		if json.Unmarshal([]byte(trimmed), &plan) == nil {
			return plan.Snapshot
		}
	case domain.CategoryAnime:
		var plan domain.AnimeEnrichmentPlan
		if json.Unmarshal([]byte(trimmed), &plan) == nil {
			return plan.Snapshot
		}
	}
	return domain.InputSnapshot{}
}

type replaceRowState struct {
	oldPosterURL string
	oldFact      domain.EnrichmentFact
	oldArtifacts []domain.ExternalArtifact
}

func readReplaceTargetTx(
	ctx context.Context,
	tx *sql.Tx,
	table, predicate string,
	target *domain.HistoryReplaceTarget,
) (replaceRowState, error) {
	var (
		storedHash     string
		storedRevision string
		posterURL      sql.NullString
		factJSON       string
	)
	query := `SELECT torrent_hash, history_revision, poster_url, history_result_json FROM ` + table +
		` WHERE id = ? AND ` + predicate
	if err := tx.QueryRowContext(ctx, query, target.Key.ID).Scan(
		&storedHash, &storedRevision, &posterURL, &factJSON,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return replaceRowState{}, fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, target.Key)
		}
		return replaceRowState{}, fmt.Errorf("failed to read replace target %s: %w", target.Key, err)
	}
	if storedHash != strings.TrimSpace(target.OldHash) || domain.HistoryRevision(storedRevision) != target.ExpectedRevision {
		return replaceRowState{}, fmt.Errorf("%w: %w: %s", domain.ErrRedownloadRevisionConflict, domain.ErrHistoryRevisionConflict, target.Key)
	}
	oldFact, err := decodeHistoryFact(factJSON, target.Key)
	if err != nil {
		return replaceRowState{}, err
	}
	oldArtifacts, err := listExternalArtifacts(ctx, tx, target.Key.ContentType, storedHash)
	if err != nil {
		return replaceRowState{}, err
	}
	return replaceRowState{
		oldPosterURL: posterURL.String,
		oldFact:      oldFact,
		oldArtifacts: oldArtifacts,
	}, nil
}

// ReplaceCompletedKinoHash атомарно обновляет существующую завершённую запись фильма
// новым хешем (снимая orphaned = 0), перепривязывает актуальные external_files и возвращает
// области устаревших собственных артефактов для безопасной очистки.
func (r *Repository) ReplaceCompletedKinoHash(
	ctx context.Context,
	target *domain.HistoryReplaceTarget,
	row *domain.Kino,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	if err := validateReplaceInputs(domain.CategoryKino, target, row == nil, fact == nil, rowHashKino(row)); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	partsJSON, err := marshalStringSlice("detected_parts for kino", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("begin replace kino hash: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	state, err := readReplaceTargetTx(ctx, tx, "kino", kinoCompletedPredicate, target)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	newHash := strings.TrimSpace(row.TorrentHash)
	posterURL := firstNonEmptyString(row.PosterURL, state.oldPosterURL)
	normalized := normalizeFact(fact)
	newContentDir := resolveContentDir(row.SavePath, domain.CategoryKino, row.PlanJSON)
	finalArts, supersededScopes := reconcileReplacedArtifacts(domain.CategoryKino, newHash, newContentDir, &state, &normalized, nil)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE kino SET
			torrent_hash = ?, title = ?, year = ?, detected_base = ?, detected_parts = ?,
			custom_pattern = ?, poster_url = ?, mode = ?, applied = 1, orphaned = 0,
			save_path = ?, plan_json = ?, plan_digest = ?, completed_at = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND torrent_hash = ? AND history_revision = ?`,
		newHash, row.Title, row.Year, row.DetectedBase, partsJSON,
		row.CustomPattern, posterURL, row.Mode,
		row.SavePath, row.PlanJSON, row.PlanDigest, normalized.CompletedAt,
		string(normalized.Revision), summaryJSON, factJSON,
		target.Key.ID, strings.TrimSpace(target.OldHash), string(target.ExpectedRevision),
	)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("failed to replace kino hash: %w", err)
	}
	if err := requireSingleAffected(res, target.Key); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := writeReplacedExternalFilesTx(ctx, tx, domain.CategoryKino, target.OldHash, newHash, finalArts, false); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("commit replace kino hash: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategoryKino, ID: target.Key.ID}, supersededScopes, nil
}

// ReplaceCompletedSerialHash атомарно обновляет существующую завершённую запись сериала
// новым хешем (снимая orphaned = 0), перепривязывает актуальные external_files и возвращает
// области устаревших собственных артефактов для безопасной очистки.
func (r *Repository) ReplaceCompletedSerialHash(
	ctx context.Context,
	target *domain.HistoryReplaceTarget,
	row *domain.Serial,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	if err := validateReplaceInputs(domain.CategorySerial, target, row == nil, fact == nil, rowHashSerial(row)); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	partsJSON, err := marshalStringSlice("detected_parts for serial", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("begin replace serial hash: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	state, err := readReplaceTargetTx(ctx, tx, "serial", serialCompletedPredicate, target)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	newHash := strings.TrimSpace(row.TorrentHash)
	posterURL := firstNonEmptyString(row.PosterURL, state.oldPosterURL)
	normalized := normalizeFact(fact)
	newContentDir := resolveContentDir(row.SavePath, domain.CategorySerial, row.PlanJSON)
	finalArts, supersededScopes := reconcileReplacedArtifacts(domain.CategorySerial, newHash, newContentDir, &state, &normalized, nil)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE serial SET
			torrent_hash = ?, title = ?, detected_base = ?, custom_pattern = ?, detected_parts = ?,
			poster_url = ?, mode = ?, applied = 1, orphaned = 0,
			save_path = ?, plan_json = ?, plan_digest = ?, completed_at = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND torrent_hash = ? AND history_revision = ?`,
		newHash, row.Title, row.DetectedBase, row.CustomPattern, partsJSON,
		posterURL, row.Mode,
		row.SavePath, row.PlanJSON, row.PlanDigest, normalized.CompletedAt,
		string(normalized.Revision), summaryJSON, factJSON,
		target.Key.ID, strings.TrimSpace(target.OldHash), string(target.ExpectedRevision),
	)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("failed to replace serial hash: %w", err)
	}
	if err := requireSingleAffected(res, target.Key); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := writeReplacedExternalFilesTx(ctx, tx, domain.CategorySerial, target.OldHash, newHash, finalArts, false); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("commit replace serial hash: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategorySerial, ID: target.Key.ID}, supersededScopes, nil
}

// ReplaceCompletedFlatRenameHash атомарно обновляет существующую завершённую запись anime flat_rename
// новым хешем (снимая orphaned = 0), заменяет .ignore, перепривязывает актуальные poster_file/nfo_file
// и возвращает области устаревших собственных артефактов для безопасной очистки.
func (r *Repository) ReplaceCompletedFlatRenameHash(
	ctx context.Context,
	target *domain.HistoryReplaceTarget,
	row *domain.Anime,
	fact *domain.EnrichmentFact,
	newArtifacts []domain.ExternalArtifact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	if err := validateReplaceInputs(domain.CategoryAnime, target, row == nil, fact == nil, rowHashAnime(row)); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	partsJSON, err := marshalStringSlice("detected_parts for anime", row.DetectedParts)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	voiceJSON, err := marshalStringSlice("voice_groups_json for anime", row.VoiceGroups)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	subJSON, err := marshalStringSlice("subtitle_groups_json for anime", row.SubtitleGroups)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	tx, err := r.store.BeginTx(ctx, nil)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("begin replace flat-rename hash: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	state, err := readReplaceTargetTx(ctx, tx, "anime", animeCompletedPredicate, target)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}
	newHash := strings.TrimSpace(row.TorrentHash)
	posterURL := firstNonEmptyString(row.PosterURL, state.oldPosterURL)
	normalized := normalizeFact(fact)
	newContentDir := resolveContentDir(row.SavePath, domain.CategoryAnime, row.PlanJSON)
	finalArts, supersededScopes := reconcileReplacedArtifacts(domain.CategoryAnime, newHash, newContentDir, &state, &normalized, newArtifacts)
	summaryJSON, factJSON, err := encodeFact(&normalized)
	if err != nil {
		return domain.HistoryKey{}, nil, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE anime SET
			torrent_hash = ?, title = ?, season = ?, detected_base = ?, detected_parts = ?,
			strategy = ?, mode = ?, processing_status = 'completed', processing_error = ?,
			applied = 1, orphaned = 0, save_path = ?, target_path = ?,
			voice_groups_json = ?, subtitle_groups_json = ?, custom_pattern = ?, poster_url = ?,
			plan_json = ?, plan_digest = ?, completed_at = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			remux_finalization_json = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND torrent_hash = ? AND history_revision = ?`,
		newHash, row.Title, row.Season, row.DetectedBase, partsJSON,
		row.Strategy, row.Mode, row.ProcessingError,
		row.SavePath, row.TargetPath,
		voiceJSON, subJSON, row.CustomPattern, posterURL,
		row.PlanJSON, row.PlanDigest, normalized.CompletedAt,
		string(normalized.Revision), summaryJSON, factJSON,
		target.Key.ID, strings.TrimSpace(target.OldHash), string(target.ExpectedRevision),
	)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("failed to replace flat-rename hash: %w", err)
	}
	if err := requireSingleAffected(res, target.Key); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := writeReplacedExternalFilesTx(ctx, tx, domain.CategoryAnime, target.OldHash, newHash, finalArts, true); err != nil {
		return domain.HistoryKey{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("commit replace flat-rename hash: %w", err)
	}
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: target.Key.ID}, supersededScopes, nil
}

func publishRemuxReplaceTx(
	ctx context.Context,
	tx *sql.Tx,
	tempRowID, rawStage string,
	stage *remuxFinalizationStage,
	fact *domain.EnrichmentFact,
	summaryJSON, factJSON, warning string,
) (string, error) {
	target := stage.ReplaceHistory
	if !target.Valid() || target.Key.ContentType != domain.CategoryAnime {
		return "", fmt.Errorf("%w: invalid replace target %v", domain.ErrHistoryRemuxStageConflict, target)
	}
	if tempRowID == target.Key.ID {
		return "", fmt.Errorf("%w: staging row matches replace target %s", domain.ErrHistoryRemuxStageConflict, target.Key)
	}

	var (
		newHash, title, strategy, mode, savePath                    string
		detectedBase, detectedParts, targetPath, voiceJSON, subJSON sql.NullString
		customPattern, tempPosterURL, planJSON, planDigest          sql.NullString
		season                                                      int
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT torrent_hash, title, season, detected_base, detected_parts, strategy, mode,
			save_path, target_path, voice_groups_json, subtitle_groups_json, custom_pattern,
			poster_url, plan_json, plan_digest
		 FROM anime WHERE id = ? AND remux_finalization_json = ?`,
		tempRowID, rawStage,
	).Scan(
		&newHash, &title, &season, &detectedBase, &detectedParts, &strategy, &mode,
		&savePath, &targetPath, &voiceJSON, &subJSON, &customPattern,
		&tempPosterURL, &planJSON, &planDigest,
	); err != nil {
		return "", fmt.Errorf("failed to read staged remux row: %w", err)
	}

	targetState, err := readReplaceTargetTx(ctx, tx, "anime", animeCompletedPredicate, target)
	if err != nil {
		return "", err
	}
	posterURL := firstNonEmptyString(tempPosterURL.String, targetState.oldPosterURL)

	delRes, err := tx.ExecContext(ctx,
		`DELETE FROM anime WHERE id = ? AND remux_finalization_json = ?`, tempRowID, rawStage,
	)
	if err != nil {
		return "", fmt.Errorf("failed to remove staged remux temp row: %w", err)
	}
	if affErr := requireSingleAffected(delRes, domain.HistoryKey{ContentType: domain.CategoryAnime, ID: tempRowID}); affErr != nil {
		return "", fmt.Errorf("%w: %s changed concurrently", domain.ErrHistoryRemuxStageConflict, stage.ID)
	}

	updRes, err := tx.ExecContext(ctx,
		`UPDATE anime SET
			torrent_hash = ?, title = ?, season = ?, detected_base = ?, detected_parts = ?,
			strategy = ?, mode = ?, processing_status = 'completed', processing_error = ?,
			applied = 1, orphaned = 0, save_path = ?, target_path = ?,
			voice_groups_json = ?, subtitle_groups_json = ?, custom_pattern = ?, poster_url = ?,
			plan_json = ?, plan_digest = ?, completed_at = ?,
			history_revision = ?, history_summary_json = ?, history_result_json = ?,
			remux_finalization_json = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND torrent_hash = ? AND history_revision = ?`,
		newHash, title, season, detectedBase.String, detectedParts.String,
		strategy, mode, warning,
		savePath, targetPath.String,
		voiceJSON.String, subJSON.String, customPattern.String, posterURL,
		planJSON.String, planDigest.String, fact.CompletedAt,
		string(fact.Revision), summaryJSON, factJSON,
		target.Key.ID, strings.TrimSpace(target.OldHash), string(target.ExpectedRevision),
	)
	if err != nil {
		return "", fmt.Errorf("failed to publish remux replacement: %w", err)
	}
	if affErr := requireSingleAffected(updRes, target.Key); affErr != nil {
		return "", affErr
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(domain.CategoryAnime), strings.TrimSpace(target.OldHash),
	); err != nil {
		return "", fmt.Errorf("failed to delete replaced remux external files: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM anime_remux_episodes WHERE torrent_hash IN (?, ?)`,
		newHash, strings.TrimSpace(target.OldHash),
	); err != nil {
		return "", fmt.Errorf("failed to clear replaced remux checkpoints: %w", err)
	}
	return target.Key.ID, nil
}

func validateReplaceInputs(
	expectedType domain.DownloadCategory,
	target *domain.HistoryReplaceTarget,
	rowNil, factNil bool,
	newHash string,
) error {
	if !target.Valid() || target.Key.ContentType != expectedType {
		return fmt.Errorf("%w: invalid replace target %v", domain.ErrHistoryPublishFailed, target)
	}
	if rowNil || factNil || strings.TrimSpace(newHash) == "" {
		return fmt.Errorf("%w: replacement requires row, fact and new hash", domain.ErrHistoryPublishFailed)
	}
	return nil
}

func requireSingleAffected(res sql.Result, key domain.HistoryKey) error {
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read affected rows for %s: %w", key, err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: %w: %s", domain.ErrRedownloadRevisionConflict, domain.ErrHistoryRevisionConflict, key)
	}
	return nil
}

func writeReplacedExternalFilesTx(
	ctx context.Context,
	tx *sql.Tx,
	contentType domain.DownloadCategory,
	oldHash, newHash string,
	artifacts []domain.ExternalArtifact,
	clearRemuxEpisodes bool,
) error {
	oldTrim := strings.TrimSpace(oldHash)
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
		string(contentType), oldTrim,
	); err != nil {
		return fmt.Errorf("failed to clear old external files: %w", err)
	}
	if newHash != oldTrim {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM external_files WHERE content_type = ? AND torrent_hash = ?`,
			string(contentType), newHash,
		); err != nil {
			return fmt.Errorf("failed to clear new external files: %w", err)
		}
	}
	for i := range artifacts {
		art := &artifacts[i]
		if art.FilePath == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, upsertExternalArtifactQuery,
			string(contentType), newHash, string(art.Kind), art.FilePath, art.SourcePath,
			nullUint64(art.Identity.DeviceID), nullUint64(art.Identity.Inode),
			art.Identity.Size, art.Identity.ModTimeUnixNano,
		); err != nil {
			return fmt.Errorf("failed to register replaced external file %q: %w", art.FilePath, err)
		}
	}
	if clearRemuxEpisodes {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM anime_remux_episodes WHERE torrent_hash IN (?, ?)`,
			oldTrim, newHash,
		); err != nil {
			return fmt.Errorf("failed to clear remux episode checkpoints: %w", err)
		}
	}
	return nil
}

func reconcileReplacedArtifacts(
	contentType domain.DownloadCategory,
	newHash, newContentDir string,
	state *replaceRowState,
	fact *domain.EnrichmentFact,
	newArtifacts []domain.ExternalArtifact,
) (finalArts []domain.ExternalArtifact, supersededScopes []domain.HistoryScope) {
	newArtPaths := make(map[string]struct{}, len(newArtifacts))
	finalArts = make([]domain.ExternalArtifact, 0, len(newArtifacts)+len(state.oldArtifacts))
	for i := range newArtifacts {
		art := newArtifacts[i]
		art.ContentType = contentType
		art.TorrentHash = newHash
		newArtPaths[cleanComparablePathKey(art.FilePath)] = struct{}{}
		finalArts = append(finalArts, art)
	}

	var retained []domain.ExternalArtifact
	var superseded []domain.ExternalArtifact
	for i := range state.oldArtifacts {
		art := state.oldArtifacts[i]
		if art.Kind == domain.ArtifactPosterFile || art.Kind == domain.ArtifactNFOFile {
			if pathWithinOrEqualDir(newContentDir, art.FilePath) {
				art.TorrentHash = newHash
				retained = append(retained, art)
			} else {
				superseded = append(superseded, art)
			}
			continue
		}
		if contentType == domain.CategoryAnime && art.Kind == domain.ArtifactIgnoreFile {
			if _, replacedByNew := newArtPaths[cleanComparablePathKey(art.FilePath)]; !replacedByNew {
				superseded = append(superseded, art)
			}
			continue
		}
		superseded = append(superseded, art)
	}

	mergeRetainedIntoFact(retained, fact, newContentDir)
	finalArts = append(finalArts, retained...)
	supersededScopes = buildSupersededScopes(state.oldFact.Scopes, superseded, newContentDir)
	return finalArts, supersededScopes
}

func mergeRetainedIntoFact(retained []domain.ExternalArtifact, fact *domain.EnrichmentFact, newContentDir string) {
	if len(retained) == 0 {
		return
	}
	seenFiles := make(map[string]struct{}, len(fact.Files))
	for i := range fact.Files {
		seenFiles[cleanComparablePathKey(fact.Files[i].Path)] = struct{}{}
	}
	for i := range retained {
		art := &retained[i]
		key := cleanComparablePathKey(art.FilePath)
		if _, exists := seenFiles[key]; !exists {
			fact.Files = append(fact.Files, domain.HistoryFactFile{
				Kind:       art.Kind,
				Path:       art.FilePath,
				SourcePath: art.SourcePath,
				Identity:   art.Identity,
			})
			seenFiles[key] = struct{}{}
		}
		switch art.Kind {
		case domain.ArtifactPosterFile:
			fact.Summary.HasPoster = true
		case domain.ArtifactNFOFile:
			fact.Summary.HasNFO = true
		}
	}
	ensureScopeCoversRetained(fact, newContentDir, retained)
}

func ensureScopeCoversRetained(fact *domain.EnrichmentFact, newContentDir string, retained []domain.ExternalArtifact) {
	if newContentDir == "" || len(retained) == 0 {
		return
	}
	for i := range fact.Scopes {
		covered := true
		for j := range retained {
			if !pathWithinOrEqualDir(fact.Scopes[i].Root, retained[j].FilePath) {
				covered = false
				break
			}
		}
		if covered {
			return
		}
	}
	fact.Scopes = append(fact.Scopes, domain.HistoryScope{Root: newContentDir})
}

func buildSupersededScopes(oldScopes []domain.HistoryScope, superseded []domain.ExternalArtifact, newContentDir string) []domain.HistoryScope {
	if len(superseded) == 0 || len(oldScopes) == 0 {
		return nil
	}
	grouped := make(map[int][]domain.HistoryPath)
	for i := range superseded {
		art := &superseded[i]
		idx := findContainingScope(oldScopes, art.FilePath)
		if idx < 0 {
			continue
		}
		grouped[idx] = append(grouped[idx], domain.HistoryPath{
			Path:     art.FilePath,
			Kind:     art.Kind,
			Identity: art.Identity,
		})
	}
	var result []domain.HistoryScope
	for idx := range oldScopes {
		paths := grouped[idx]
		if len(paths) == 0 {
			continue
		}
		scope := domain.HistoryScope{
			Root:        oldScopes[idx].Root,
			MediaRoot:   oldScopes[idx].MediaRoot,
			Paths:       paths,
			SharedPaths: oldScopes[idx].SharedPaths,
		}
		for _, dir := range oldScopes[idx].PrivateDirs {
			if !pathWithinOrEqualDir(dir, newContentDir) && !pathWithinOrEqualDir(newContentDir, dir) {
				scope.PrivateDirs = append(scope.PrivateDirs, dir)
			}
		}
		result = append(result, scope)
	}
	return result
}

func findContainingScope(scopes []domain.HistoryScope, filePath string) int {
	best := -1
	bestLen := 0
	for i := range scopes {
		if pathWithinOrEqualDir(scopes[i].Root, filePath) && len(scopes[i].Root) > bestLen {
			best = i
			bestLen = len(scopes[i].Root)
		}
	}
	return best
}

func resolveContentDir(savePath string, contentType domain.DownloadCategory, planJSON string) string {
	cleanSave := filepath.Clean(strings.TrimSpace(savePath))
	if cleanSave == "." || cleanSave == "" {
		return ""
	}
	snap := decodeSnapshotFromPlanJSON(contentType, planJSON)
	root := snapshotCommonRoot(snap.Files)
	if root != "" {
		return filepath.Join(cleanSave, root)
	}
	return cleanSave
}

func snapshotCommonRoot(files []domain.InputSnapshotFile) string {
	var common string
	for i := range files {
		norm := domain.NormalizeSnapshotPath(files[i].Path)
		if norm == "" {
			continue
		}
		slash := strings.IndexByte(norm, '/')
		if slash <= 0 {
			return ""
		}
		seg := norm[:slash]
		if common == "" {
			common = seg
			continue
		}
		if seg != common {
			return ""
		}
	}
	return common
}

const (
	dbOSDarwin  = "darwin"
	dbOSWindows = "windows"
)

func pathWithinOrEqualDir(dir, target string) bool {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	cleanDir := cleanComparablePathKey(dir)
	cleanTarget := cleanComparablePathKey(target)
	rel, err := filepath.Rel(cleanDir, cleanTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func cleanComparablePathKey(raw string) string {
	clean := filepath.Clean(strings.TrimSpace(raw))
	if runtime.GOOS == dbOSDarwin || runtime.GOOS == dbOSWindows {
		return strings.ToLower(clean)
	}
	return clean
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func rowHashKino(row *domain.Kino) string {
	if row == nil {
		return ""
	}
	return row.TorrentHash
}

func rowHashSerial(row *domain.Serial) string {
	if row == nil {
		return ""
	}
	return row.TorrentHash
}

func rowHashAnime(row *domain.Anime) string {
	if row == nil {
		return ""
	}
	return row.TorrentHash
}
