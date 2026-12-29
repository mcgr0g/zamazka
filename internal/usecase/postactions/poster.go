package postactions

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

// SavePoster загружает изображение по ссылке, атомарно сохраняет его рядом с контентом,
// удаляет прежний собственный файл постера при смене пути и обновляет запись истории.
func (s *Service) SavePoster(ctx context.Context, req *domain.PostActionPosterRequest) (*domain.PostActionPosterOutcome, error) {
	rawURL, err := s.validatePosterRequest(req)
	if err != nil {
		return nil, err
	}

	rec, release, err := s.loadRecordForMutation(ctx, req.Key, req.Revision)
	if err != nil {
		s.logAction(ctx, req.Key, actionPoster, "lock_revision", err)
		return nil, err
	}
	defer release()

	avail := s.inspectAvailability(ctx, rec)
	if !avail.available {
		s.logAction(ctx, req.Key, actionPoster, "availability", avail.err)
		return nil, avail.err
	}

	downloaded, err := s.fetchAndValidatePoster(ctx, req.Key, rawURL)
	if err != nil {
		return nil, err
	}

	root, targetPath, err := s.preparePosterDestination(ctx, rec, avail.torrentView, downloaded.Extension)
	if err != nil {
		return nil, err
	}

	if err = ctx.Err(); err != nil {
		s.logAction(context.WithoutCancel(ctx), req.Key, actionPoster, "pre_execute", err)
		return nil, err
	}
	mutCtx, cancelMut := s.mutationContext()
	defer cancelMut()

	existedBefore, _ := s.files.PathExists(mutCtx, root, targetPath)
	identity, err := s.files.WriteFileAtomic(mutCtx, root, targetPath, downloaded.Content)
	if err != nil {
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionFilesystemFailed, err)
		s.logAction(mutCtx, req.Key, actionPoster, "write", wrapped)
		return nil, wrapped
	}

	return s.commitPosterUpdate(mutCtx, req, rec, rawURL, root, targetPath, identity, existedBefore)
}

func (s *Service) validatePosterRequest(req *domain.PostActionPosterRequest) (string, error) {
	if req == nil || !req.Key.Valid() || req.Revision.Empty() {
		return "", fmt.Errorf("%w: invalid poster request", domain.ErrPostActionInvalidRequest)
	}
	if s.fetcher == nil {
		return "", fmt.Errorf("%w: poster fetcher unavailable", domain.ErrPostActionPosterFetchFailed)
	}
	rawURL := strings.TrimSpace(req.PosterURL)
	if rawURL == "" {
		return "", fmt.Errorf("%w: poster url is empty", domain.ErrPostActionInvalidPosterURL)
	}
	return rawURL, nil
}

func (s *Service) fetchAndValidatePoster(ctx context.Context, key domain.HistoryKey, rawURL string) (*domain.DownloadedPoster, error) {
	downloaded, err := s.fetcher.FetchPoster(ctx, rawURL)
	if err != nil {
		s.logAction(ctx, key, actionPoster, "fetch", err)
		return nil, err
	}
	if downloaded == nil || len(downloaded.Content) == 0 || strings.TrimSpace(downloaded.Extension) == "" {
		payloadErr := fmt.Errorf("%w: empty poster payload", domain.ErrPostActionPosterInvalidImage)
		s.logAction(ctx, key, actionPoster, "validate_payload", payloadErr)
		return nil, payloadErr
	}
	return downloaded, nil
}

func (s *Service) preparePosterDestination(
	ctx context.Context,
	rec *domain.PostActionRecord,
	view *domain.PostActionTorrentView,
	rawExt string,
) (root, targetPath string, err error) {
	key := rec.Completed.Summary.Key
	ext := strings.ToLower(strings.TrimSpace(rawExt))
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}

	root, targetPath, err = resolvePosterTargetPath(rec, view, ext)
	if err != nil {
		s.logAction(ctx, key, actionPoster, "resolve_path", err)
		return "", "", err
	}

	foreign, err := s.repo.ListForeignExternalPaths(ctx, rec.Completed.Summary.TorrentHash, root)
	if err != nil {
		s.logAction(ctx, key, actionPoster, "check_foreign", err)
		return "", "", err
	}
	if owner, ok := normalizeForeignMap(foreign)[normalizePathKey(targetPath)]; ok {
		conflictErr := fmt.Errorf("%w: poster target %q belongs to another download %s", domain.ErrPostActionTargetConflict, targetPath, owner)
		s.logAction(ctx, key, actionPoster, "check_foreign", conflictErr)
		return "", "", conflictErr
	}
	return root, targetPath, nil
}

func (s *Service) commitPosterUpdate(
	ctx context.Context,
	req *domain.PostActionPosterRequest,
	rec *domain.PostActionRecord,
	rawURL, root, targetPath string,
	identity domain.FileIdentity,
	existedBefore bool,
) (*domain.PostActionPosterOutcome, error) {
	oldPoster := findOwnPosterArtifact(rec)
	replacedPath := ""
	var removePaths []string
	if oldPoster != nil && !pathsEqual(oldPoster.FilePath, targetPath) {
		replacedPath = oldPoster.FilePath
		removePaths = append(removePaths, oldPoster.FilePath)
	}

	fact := rec.Completed.Fact
	newRev := domain.HistoryRevision(domain.NewUUIDv7())
	fact.Revision = newRev
	fact.Summary.HasPoster = true
	fact.Files = upsertFactFile(fact.Files, domain.ArtifactPosterFile, targetPath, identity, replacedPath)
	if !isRemuxRecord(rec) {
		fact.Scopes = ensureRootScope(fact.Scopes, root)
	}

	dbUpdate := &domain.PostActionDBUpdate{
		Key:              req.Key,
		ExpectedRevision: req.Revision,
		NewRevision:      newRev,
		Title:            rec.Title,
		Year:             rec.Year,
		Season:           rec.Season,
		Mode:             rec.Mode,
		CustomPattern:    rec.CustomPattern,
		PosterURL:        rawURL,
		TargetPath:       rec.TargetPath,
		Fact:             fact,
		UpsertArtifacts: []domain.ExternalArtifact{
			{
				ContentType: req.Key.ContentType,
				TorrentHash: rec.Completed.Summary.TorrentHash,
				Kind:        domain.ArtifactPosterFile,
				FilePath:    targetPath,
				Identity:    identity,
			},
		},
		RemoveArtifactPaths: removePaths,
	}

	if dbErr := s.repo.UpdateCompletedPostActions(ctx, dbUpdate); dbErr != nil {
		if !existedBefore {
			_, _ = s.files.RemoveFile(ctx, root, targetPath)
		}
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionHistorySaveFailed, dbErr)
		s.logAction(ctx, req.Key, actionPoster, "db_commit", wrapped)
		return nil, wrapped
	}

	if replacedPath != "" {
		if _, rmErr := s.files.RemoveFile(ctx, root, replacedPath); rmErr != nil {
			s.logAction(ctx, req.Key, actionPoster, "remove_old", rmErr)
		}
	}

	s.logAction(ctx, req.Key, actionPoster, "done", nil, "file_name", filepath.Base(targetPath))
	return &domain.PostActionPosterOutcome{
		Key:          req.Key,
		NewRevision:  newRev,
		PosterURL:    rawURL,
		FilePath:     targetPath,
		FileName:     filepath.Base(targetPath),
		ReplacedPath: replacedPath,
	}, nil
}

func resolvePosterTargetPath(rec *domain.PostActionRecord, view *domain.PostActionTorrentView, ext string) (root, targetPath string, err error) {
	if isRemuxRecord(rec) {
		mediaRoot := resolveRemuxMediaRoot(rec)
		if mediaRoot == "" || strings.TrimSpace(rec.TargetPath) == "" {
			return "", "", fmt.Errorf("%w: remux target directory missing", domain.ErrPostActionRemuxMissing)
		}
		return mediaRoot, filepath.Join(filepath.Clean(rec.TargetPath), "poster"+ext), nil
	}

	cleanSave := filepath.Clean(strings.TrimSpace(rec.SavePath))
	if cleanSave == "" {
		return "", "", fmt.Errorf("%w: torrent save path missing", domain.ErrPostActionInvalidInput)
	}

	if isSingleFileTorrent(view) {
		videoRel := ""
		if view != nil && len(view.Files) == 1 {
			videoRel = view.Files[0].Path
		} else if len(rec.Completed.Fact.Renames) > 0 {
			videoRel = rec.Completed.Fact.Renames[0].TargetName
		}
		base := path.Base(normalizeSlashPath(videoRel))
		stem := strings.TrimSuffix(base, path.Ext(base))
		if stem == "" || stem == "." {
			return "", "", fmt.Errorf("%w: cannot determine single-file video stem", domain.ErrPostActionInvalidInput)
		}
		return cleanSave, filepath.Join(cleanSave, stem+"-poster"+ext), nil
	}

	contentDir := resolveTorrentContentDir(rec, view)
	posterAbs := filepath.Join(contentDir, "poster"+ext)
	ownPoster := findOwnPosterArtifact(rec)
	ownPosterPath := ""
	if ownPoster != nil {
		ownPosterPath = ownPoster.FilePath
	}

	if !torrentPathCollidesWithFile(cleanSave, posterAbs, view, ownPosterPath) {
		return cleanSave, posterAbs, nil
	}

	folderAbs := filepath.Join(contentDir, "folder"+ext)
	if !torrentPathCollidesWithFile(cleanSave, folderAbs, view, ownPosterPath) {
		return cleanSave, folderAbs, nil
	}

	return "", "", fmt.Errorf("%w: both poster%s and folder%s collide with torrent files", domain.ErrPostActionTargetConflict, ext, ext)
}

func resolveTorrentContentDir(rec *domain.PostActionRecord, view *domain.PostActionTorrentView) string {
	cleanSave := filepath.Clean(rec.SavePath)
	if view != nil && strings.TrimSpace(view.ContentPath) != "" {
		cp := filepath.Clean(view.ContentPath)
		if isPathWithinRoot(cleanSave, cp) {
			return cp
		}
	}
	if len(rec.Completed.Fact.Renames) > 0 {
		if rootDir := computeCommonRoot(extractTargetNames(rec.Completed.Fact.Renames)); rootDir != "" {
			return filepath.Join(cleanSave, filepath.FromSlash(rootDir))
		}
	}
	return cleanSave
}

func extractTargetNames(renames []domain.HistoryRename) []string {
	out := make([]string, 0, len(renames))
	for i := range renames {
		out = append(out, renames[i].TargetName)
	}
	return out
}

func torrentPathCollidesWithFile(cleanSave, targetAbs string, view *domain.PostActionTorrentView, ownExternalPath string) bool {
	if view == nil {
		return false
	}
	if ownExternalPath != "" && pathsEqual(ownExternalPath, targetAbs) {
		return false
	}
	rel, err := filepath.Rel(cleanSave, filepath.Clean(targetAbs))
	if err != nil {
		return false
	}
	normTarget := domain.NormalizeSnapshotPath(rel)
	for i := range view.Files {
		if domain.NormalizeSnapshotPath(view.Files[i].Path) == normTarget {
			return true
		}
	}
	return false
}
