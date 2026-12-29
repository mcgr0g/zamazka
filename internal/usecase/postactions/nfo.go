package postactions

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

const (
	nfoActionCreated = "created"
	nfoActionUpdated = "updated"

	nfoReasonOnlySeriesAnime = "NFO-файл доступен только для сериалов и аниме с одной серией."
	nfoReasonNoEpisodes      = "В записи нет распознанных эпизодов для создания NFO-файла."
	nfoReasonNoVideoPath     = "Не удалось определить путь видеофайла серии для создания NFO-файла."
	nfoReasonMultipleFmt     = "NFO-файл доступен только для загрузок с одной серией (сейчас серий: %d)."
)

type nfoEpisodeInfo struct {
	videoAbsPath string
	seasonNum    int
	episodeNum   int
}

// SaveNFO создаёт или перезаписывает nfo-файл рядом с видеофайлом единственной серии.
func (s *Service) SaveNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	if req == nil || !req.Key.Valid() || req.Revision.Empty() {
		return nil, fmt.Errorf("%w: invalid nfo request", domain.ErrPostActionInvalidRequest)
	}

	rec, release, err := s.loadRecordForMutation(ctx, req.Key, req.Revision)
	if err != nil {
		s.logAction(ctx, req.Key, actionNFOSave, "lock_revision", err)
		return nil, err
	}
	defer release()

	eligible, reason, epInfo := evaluateNFOEligibility(rec)
	if !eligible {
		eligErr := fmt.Errorf("%w: %s", domain.ErrPostActionNFONotEligible, reason)
		s.logAction(ctx, req.Key, actionNFOSave, "eligibility", eligErr)
		return nil, eligErr
	}

	avail := s.inspectAvailability(ctx, rec)
	if !avail.available {
		s.logAction(ctx, req.Key, actionNFOSave, "availability", avail.err)
		return nil, avail.err
	}

	root, nfoPath, oldNFOPath, err := s.validateNFOTarget(ctx, rec, avail.torrentView, epInfo.videoAbsPath)
	if err != nil {
		return nil, err
	}

	if err = ctx.Err(); err != nil {
		s.logAction(context.WithoutCancel(ctx), req.Key, actionNFOSave, "pre_execute", err)
		return nil, err
	}
	mutCtx, cancelMut := s.mutationContext()
	defer cancelMut()

	existedBefore, _ := s.files.PathExists(mutCtx, root, nfoPath)
	nfo := buildEpisodeNFO(rec.Title, epInfo.seasonNum, epInfo.episodeNum)
	identity, err := s.files.WriteEpisodeNFO(mutCtx, root, nfoPath, nfo)
	if err != nil {
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionFilesystemFailed, err)
		s.logAction(mutCtx, req.Key, actionNFOSave, "write", wrapped)
		return nil, wrapped
	}

	return s.commitNFOUpdate(mutCtx, req, rec, root, nfoPath, oldNFOPath, identity, existedBefore)
}

func (s *Service) validateNFOTarget(
	ctx context.Context,
	rec *domain.PostActionRecord,
	view *domain.PostActionTorrentView,
	videoAbsPath string,
) (root, nfoPath, oldNFOPath string, err error) {
	key := rec.Completed.Summary.Key
	root = filepath.Clean(rec.SavePath)
	if isRemuxRecord(rec) {
		root = resolveRemuxMediaRoot(rec)
	}
	nfoPath = replaceExtWithNFO(videoAbsPath)
	if oldNFO := findOwnNFOArtifact(rec); oldNFO != nil {
		oldNFOPath = oldNFO.FilePath
	}

	if !isRemuxRecord(rec) && torrentPathCollidesWithFile(root, nfoPath, view, oldNFOPath) {
		conflictErr := fmt.Errorf("%w: nfo target collides with torrent file", domain.ErrPostActionTargetConflict)
		s.logAction(ctx, key, actionNFOSave, "collision", conflictErr)
		return "", "", "", conflictErr
	}

	foreign, err := s.repo.ListForeignExternalPaths(ctx, rec.Completed.Summary.TorrentHash, root)
	if err != nil {
		s.logAction(ctx, key, actionNFOSave, "check_foreign", err)
		return "", "", "", err
	}
	if owner, ok := normalizeForeignMap(foreign)[normalizePathKey(nfoPath)]; ok {
		conflictErr := fmt.Errorf("%w: nfo target %q belongs to another download %s", domain.ErrPostActionTargetConflict, nfoPath, owner)
		s.logAction(ctx, key, actionNFOSave, "check_foreign", conflictErr)
		return "", "", "", conflictErr
	}
	return root, nfoPath, oldNFOPath, nil
}

func (s *Service) commitNFOUpdate(
	ctx context.Context,
	req *domain.PostActionNFORequest,
	rec *domain.PostActionRecord,
	root, nfoPath, oldNFOPath string,
	identity domain.FileIdentity,
	existedBefore bool,
) (*domain.PostActionNFOOutcome, error) {
	replacedPath := ""
	var removePaths []string
	if oldNFOPath != "" && !pathsEqual(oldNFOPath, nfoPath) {
		replacedPath = oldNFOPath
		removePaths = append(removePaths, oldNFOPath)
	}

	fact := rec.Completed.Fact
	newRev := domain.HistoryRevision(domain.NewUUIDv7())
	fact.Revision = newRev
	fact.Summary.HasNFO = true
	fact.Files = upsertFactFile(fact.Files, domain.ArtifactNFOFile, nfoPath, identity, replacedPath)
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
		PosterURL:        rec.PosterURL,
		TargetPath:       rec.TargetPath,
		Fact:             fact,
		UpsertArtifacts: []domain.ExternalArtifact{
			{
				ContentType: req.Key.ContentType,
				TorrentHash: rec.Completed.Summary.TorrentHash,
				Kind:        domain.ArtifactNFOFile,
				FilePath:    nfoPath,
				Identity:    identity,
			},
		},
		RemoveArtifactPaths: removePaths,
	}

	if dbErr := s.repo.UpdateCompletedPostActions(ctx, dbUpdate); dbErr != nil {
		if !existedBefore {
			_, _ = s.files.RemoveFile(ctx, root, nfoPath)
		}
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionHistorySaveFailed, dbErr)
		s.logAction(ctx, req.Key, actionNFOSave, "db_commit", wrapped)
		return nil, wrapped
	}

	if replacedPath != "" {
		if _, rmErr := s.files.RemoveFile(ctx, root, replacedPath); rmErr != nil {
			s.logAction(ctx, req.Key, actionNFOSave, "remove_old", rmErr)
		}
	}

	action := nfoActionCreated
	if oldNFOPath != "" {
		action = nfoActionUpdated
	}
	s.logAction(ctx, req.Key, actionNFOSave, "done", nil, "file_name", filepath.Base(nfoPath))
	return &domain.PostActionNFOOutcome{
		Key:         req.Key,
		NewRevision: newRev,
		Action:      action,
		FilePath:    nfoPath,
		FileName:    filepath.Base(nfoPath),
	}, nil
}

// DeleteNFO удаляет зарегистрированный nfo-файл с диска и снимает его из истории.
func (s *Service) DeleteNFO(ctx context.Context, req *domain.PostActionNFORequest) (*domain.PostActionNFOOutcome, error) {
	if req == nil || !req.Key.Valid() || req.Revision.Empty() {
		return nil, fmt.Errorf("%w: invalid nfo delete request", domain.ErrPostActionInvalidRequest)
	}

	rec, release, err := s.loadRecordForMutation(ctx, req.Key, req.Revision)
	if err != nil {
		s.logAction(ctx, req.Key, actionNFODelete, "lock_revision", err)
		return nil, err
	}
	defer release()

	oldNFO := findOwnNFOArtifact(rec)
	if oldNFO == nil {
		notFoundErr := fmt.Errorf("%w: record has no registered nfo file", domain.ErrPostActionInvalidRequest)
		s.logAction(ctx, req.Key, actionNFODelete, "find_nfo", notFoundErr)
		return nil, notFoundErr
	}

	root := filepath.Clean(rec.SavePath)
	if isRemuxRecord(rec) {
		root = resolveRemuxMediaRoot(rec)
	}

	if err = ctx.Err(); err != nil {
		s.logAction(context.WithoutCancel(ctx), req.Key, actionNFODelete, "pre_execute", err)
		return nil, err
	}
	mutCtx, cancelMut := s.mutationContext()
	defer cancelMut()

	alreadyAbsent, err := s.files.RemoveFile(mutCtx, root, oldNFO.FilePath)
	if err != nil {
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionFilesystemFailed, err)
		s.logAction(mutCtx, req.Key, actionNFODelete, "remove", wrapped)
		return nil, wrapped
	}

	fact := rec.Completed.Fact
	newRev := domain.HistoryRevision(domain.NewUUIDv7())
	fact.Revision = newRev
	fact.Summary.HasNFO = false
	fact.Files = removeFactFile(fact.Files, oldNFO.FilePath)

	dbUpdate := &domain.PostActionDBUpdate{
		Key:                 req.Key,
		ExpectedRevision:    req.Revision,
		NewRevision:         newRev,
		Title:               rec.Title,
		Year:                rec.Year,
		Season:              rec.Season,
		Mode:                rec.Mode,
		CustomPattern:       rec.CustomPattern,
		PosterURL:           rec.PosterURL,
		TargetPath:          rec.TargetPath,
		Fact:                fact,
		RemoveArtifactPaths: []string{oldNFO.FilePath},
	}

	if dbErr := s.repo.UpdateCompletedPostActions(mutCtx, dbUpdate); dbErr != nil {
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionHistorySaveFailed, dbErr)
		s.logAction(mutCtx, req.Key, actionNFODelete, "db_commit", wrapped)
		return nil, wrapped
	}

	s.logAction(mutCtx, req.Key, actionNFODelete, "done", nil, "already_absent", alreadyAbsent)
	return &domain.PostActionNFOOutcome{
		Key:           req.Key,
		NewRevision:   newRev,
		Action:        "deleted",
		FilePath:      oldNFO.FilePath,
		FileName:      filepath.Base(oldNFO.FilePath),
		AlreadyAbsent: alreadyAbsent,
	}, nil
}

func evaluateNFOEligibility(rec *domain.PostActionRecord) (eligible bool, reason string, info nfoEpisodeInfo) {
	ct := rec.Completed.Summary.Key.ContentType
	if ct != domain.CategorySerial && ct != domain.CategoryAnime {
		return false, nfoReasonOnlySeriesAnime, nfoEpisodeInfo{}
	}
	if isRemuxRecord(rec) {
		return evaluateRemuxNFOEligibility(rec)
	}
	if ct == domain.CategorySerial {
		return evaluateSerialNFOEligibility(rec)
	}
	return evaluateAnimeFlatNFOEligibility(rec)
}

func evaluateRemuxNFOEligibility(rec *domain.PostActionRecord) (eligible bool, reason string, info nfoEpisodeInfo) {
	episodes := resolveRemuxEpisodes(rec)
	count := len(episodes)
	if count == 0 {
		return false, nfoReasonNoEpisodes, nfoEpisodeInfo{}
	}
	if count != 1 {
		return false, fmt.Sprintf(nfoReasonMultipleFmt, count), nfoEpisodeInfo{}
	}
	ep := episodes[0]
	if ep.currentPath == "" {
		return false, nfoReasonNoVideoPath, nfoEpisodeInfo{}
	}
	seasonNum, _, err := resolveSeason(strconv.Itoa(rec.Season), rec.Completed.Fact.Summary.Subtitle)
	if err != nil {
		seasonNum = rec.Season
	}
	epNum := ep.episodeNum
	if !ep.hasEpisodeNum {
		epNum = 1
	}
	return true, "", nfoEpisodeInfo{
		videoAbsPath: ep.currentPath,
		seasonNum:    seasonNum,
		episodeNum:   epNum,
	}
}

func evaluateSerialNFOEligibility(rec *domain.PostActionRecord) (eligible bool, reason string, info nfoEpisodeInfo) {
	cleanSave := filepath.Clean(strings.TrimSpace(rec.SavePath))
	count := len(rec.Completed.Fact.Renames)
	if count == 0 {
		return false, nfoReasonNoEpisodes, nfoEpisodeInfo{}
	}
	if count != 1 {
		return false, fmt.Sprintf(nfoReasonMultipleFmt, count), nfoEpisodeInfo{}
	}
	targetRel := strings.TrimSpace(rec.Completed.Fact.Renames[0].TargetName)
	if targetRel == "" || cleanSave == "" {
		return false, nfoReasonNoVideoPath, nfoEpisodeInfo{}
	}
	seasonNum, _, err := resolveSeason("", extractSerialSeasonLabel(rec))
	if err != nil {
		seasonNum = 1
	}
	epNum, ok := extractEpisodeNumberFromName(targetRel)
	if !ok {
		epNum = 1
	}
	return true, "", nfoEpisodeInfo{
		videoAbsPath: filepath.Join(cleanSave, filepath.FromSlash(normalizeSlashPath(targetRel))),
		seasonNum:    seasonNum,
		episodeNum:   epNum,
	}
}

func evaluateAnimeFlatNFOEligibility(rec *domain.PostActionRecord) (eligible bool, reason string, info nfoEpisodeInfo) {
	cleanSave := filepath.Clean(strings.TrimSpace(rec.SavePath))
	var ap domain.AnimeEnrichmentPlan
	hasPlan := strings.TrimSpace(rec.PlanJSON) != "" && json.Unmarshal([]byte(rec.PlanJSON), &ap) == nil
	epCount := rec.Completed.Fact.Summary.EpisodeCount
	if hasPlan && len(ap.Episodes) > 0 {
		epCount = len(ap.Episodes)
	}
	if epCount == 0 {
		return false, nfoReasonNoEpisodes, nfoEpisodeInfo{}
	}
	if epCount != 1 {
		return false, fmt.Sprintf(nfoReasonMultipleFmt, epCount), nfoEpisodeInfo{}
	}
	if !hasPlan || len(ap.Episodes) != 1 || cleanSave == "" {
		return false, nfoReasonNoVideoPath, nfoEpisodeInfo{}
	}

	videoRel := findRenamedTargetBySource(rec.Completed.Fact.Renames, ap.Episodes[0].VideoSourcePath)
	if videoRel == "" {
		return false, nfoReasonNoVideoPath, nfoEpisodeInfo{}
	}
	seasonNum, _, err := resolveSeason(strconv.Itoa(rec.Season), firstNonEmpty(ap.SeasonCode, rec.Completed.Fact.Summary.Subtitle))
	if err != nil {
		seasonNum = rec.Season
	}
	epNum := ap.Episodes[0].EpisodeNumber
	if parsed, ok := extractEpisodeNumberFromName(videoRel); ok {
		epNum = parsed
	}
	return true, "", nfoEpisodeInfo{
		videoAbsPath: filepath.Join(cleanSave, filepath.FromSlash(normalizeSlashPath(videoRel))),
		seasonNum:    seasonNum,
		episodeNum:   epNum,
	}
}

func findRenamedTargetBySource(renames []domain.HistoryRename, sourcePath string) string {
	srcKey := domain.NormalizeSnapshotPath(sourcePath)
	for i := range renames {
		if domain.NormalizeSnapshotPath(renames[i].SourceName) == srcKey {
			return renames[i].TargetName
		}
	}
	return ""
}

func replaceExtWithNFO(videoAbsPath string) string {
	clean := filepath.Clean(videoAbsPath)
	ext := filepath.Ext(clean)
	return strings.TrimSuffix(clean, ext) + ".nfo"
}

func buildEpisodeNFO(showTitle string, seasonNum, episodeNum int) *domain.EpisodeNFO {
	cleanShow := domain.SanitizePathComponent(showTitle)
	if cleanShow == "" {
		cleanShow = strings.TrimSpace(showTitle)
	}
	return &domain.EpisodeNFO{
		Title:     fmt.Sprintf("%s - S%02dE%02d", cleanShow, seasonNum, episodeNum),
		ShowTitle: strings.TrimSpace(showTitle),
		Season:    seasonNum,
		Episode:   episodeNum,
	}
}
