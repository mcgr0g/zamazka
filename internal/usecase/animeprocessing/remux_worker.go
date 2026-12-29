package animeprocessing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zamazka/internal/domain"
)

func (s *Service) runRemuxJob(ctx context.Context, cancel context.CancelFunc, release func(), job *remuxJob) {
	defer s.wg.Done()
	defer cancel()

	// LIFO-порядок: сначала освобождаем active/reservedPaths и MutationGuard,
	// затем слот семафора, чтобы следующая задача из очереди не увидела устаревшее состояние.
	slotAcquired := false
	defer func() {
		if slotAcquired {
			s.releaseRemuxSlot()
		}
	}()
	if release != nil {
		defer release()
	}
	defer s.releaseActive(job.hash)

	if slotErr := s.acquireRemuxSlot(ctx, job.hash); slotErr != nil {
		s.failRemuxJob(ctx, job.hash, fmt.Errorf("remux interrupted while waiting in queue: %w", slotErr))
		return
	}
	slotAcquired = true

	// Повторная проверка свободного места внутри слота исключает гонку оценок между разными хешами.
	if s.disk != nil {
		if diskErr := s.disk.CheckTargetSpace(ctx, job.targetDir, job.requiredBytes, job.requiredInodes); diskErr != nil {
			s.failRemuxJob(ctx, job.hash, diskErr)
			return
		}
	}

	s.log.InfoContext(ctx, "starting background remux", "hash", job.hash, "target_path", job.targetDir, "episodes", len(job.episodes))

	tempSubDir, err := os.MkdirTemp("", "zamazka-remux-subs-*")
	if err != nil {
		s.failRemuxJob(ctx, job.hash, fmt.Errorf("create temp subtitle directory: %w", err))
		return
	}
	defer func() {
		_ = os.RemoveAll(tempSubDir)
	}()

	artifacts, err := s.executeRemuxEpisodes(ctx, tempSubDir, job)
	if err != nil {
		s.failRemuxJob(ctx, job.hash, err)
		return
	}

	assetArtifacts, err := s.copyRemuxAssets(ctx, job)
	if err != nil {
		s.failRemuxJob(ctx, job.hash, err)
		return
	}
	artifacts = append(artifacts, assetArtifacts...)

	completion, stageErr := s.stageRemuxCompletion(ctx, job, artifacts)
	if stageErr != nil {
		s.failRemuxJob(ctx, job.hash, stageErr)
		return
	}

	if _, _, finErr := s.finalizeRemuxCompletion(ctx, completion); finErr != nil {
		s.recordRecoveryFailure(ctx, job.hash, finErr.Error())
		s.log.WarnContext(ctx, "failed to finalize staged remux completion",
			"hash", job.hash, "stage_id", completion.ID, "error", finErr)
	}
}

func (s *Service) executeRemuxEpisodes(ctx context.Context, tempSubDir string, job *remuxJob) ([]domain.ExternalArtifact, error) {
	artifacts := make([]domain.ExternalArtifact, 0, len(job.episodes)+len(job.extras)+1)

	for i := range job.episodes {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("remux interrupted: %w", err)
		}

		ep := &job.episodes[i]
		if ep.ReuseReady {
			artifacts = append(artifacts, domain.ExternalArtifact{
				ContentType: domain.CategoryAnime,
				TorrentHash: job.hash,
				Kind:        domain.ArtifactRemuxEpisode,
				FilePath:    ep.TargetFilePath,
				SourcePath:  ep.Plan.VideoSourcePath,
			})
			continue
		}

		out, err := s.remuxer.RemuxEpisode(ctx, RemuxEpisodeInput{
			SourceDir:  job.sourceDir,
			TargetDir:  job.targetDir,
			TargetName: ep.TargetName,
			VideoPath:  ep.Plan.VideoSourcePath,
			Tracks:     ep.Plan.Tracks,
			FontPaths:  job.fontFiles,
			TempSubDir: tempSubDir,
		})
		if err != nil {
			return nil, fmt.Errorf("remux episode %d: %w", ep.Plan.EpisodeNumber, err)
		}

		finalPath := strings.TrimSpace(out.FinalPath)
		if finalPath == "" {
			finalPath = ep.TargetFilePath
		}

		rec := buildCompletedEpisodeRecord(ep, finalPath, job.fontFiles, out.FileSize)
		if err := s.history.UpsertRemuxEpisode(ctx, job.hash, rec); err != nil {
			return nil, fmt.Errorf("save remux episode %d checkpoint: %w", ep.Plan.EpisodeNumber, err)
		}

		art := domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: job.hash,
			Kind:        domain.ArtifactRemuxEpisode,
			FilePath:    finalPath,
			SourcePath:  ep.Plan.VideoSourcePath,
		}
		if info, statErr := os.Lstat(finalPath); statErr == nil {
			art.Identity = fileIdentityFromInfo(info)
		}
		if err := s.history.UpsertExternalArtifact(ctx, art); err != nil {
			return nil, fmt.Errorf("save remux episode %d artifact: %w", ep.Plan.EpisodeNumber, err)
		}
		artifacts = append(artifacts, art)
	}

	return artifacts, nil
}

func buildCompletedEpisodeRecord(
	ep *remuxPlannedEpisode,
	finalPath string,
	fontFiles []string,
	fileSize int64,
) domain.AnimeCompletedEpisodeRecord {
	var audioPaths []string
	var subtitlePaths []string
	for i := range ep.Plan.Tracks {
		tr := &ep.Plan.Tracks[i]
		switch tr.Kind {
		case domain.AnimeTrackKindAudio:
			audioPaths = append(audioPaths, tr.SourcePath)
		case domain.AnimeTrackKindSubtitles:
			subtitlePaths = append(subtitlePaths, tr.SourcePath)
		}
	}

	return domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    ep.Plan.EpisodeNumber,
		TargetName:       ep.TargetName,
		TargetFilePath:   finalPath,
		VideoPath:        ep.Plan.VideoSourcePath,
		AudioPaths:       audioPaths,
		SubtitlePaths:    subtitlePaths,
		FontPaths:        append([]string(nil), fontFiles...),
		BuildFingerprint: ep.Plan.BuildFingerprint,
		FileSize:         fileSize,
	}
}

func (s *Service) copyRemuxAssets(ctx context.Context, job *remuxJob) ([]domain.ExternalArtifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("remux interrupted before copying assets: %w", err)
	}

	var artifacts []domain.ExternalArtifact
	if needsRemuxTargetDir(job) {
		if err := os.MkdirAll(job.targetDir, remuxDirPerms); err != nil {
			return nil, fmt.Errorf("create remux target directory %q: %w", job.targetDir, err)
		}
	}

	if job.poster != nil && !job.poster.SkipCopy {
		art, err := s.copyOrReuseRemuxAsset(ctx, job.hash, domain.ArtifactRemuxPoster, "poster", job.poster)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, art)
	}

	if hasCopyableExtras(job.extras) {
		extrasDir := filepath.Join(job.targetDir, extrasDirName)
		if err := os.MkdirAll(extrasDir, remuxDirPerms); err != nil {
			return nil, fmt.Errorf("create remux extras directory %q: %w", extrasDir, err)
		}
	}
	for i := range job.extras {
		art, err := s.copyOrReuseRemuxAsset(ctx, job.hash, domain.ArtifactRemuxExtra, "extra", &job.extras[i])
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, art)
	}

	return artifacts, nil
}

func needsRemuxTargetDir(job *remuxJob) bool {
	if job.poster != nil && !job.poster.SkipCopy && !job.poster.ReuseReady {
		return true
	}
	return hasCopyableExtras(job.extras)
}

func hasCopyableExtras(extras []remuxAssetPlan) bool {
	for i := range extras {
		if !extras[i].ReuseReady {
			return true
		}
	}
	return false
}

func (s *Service) copyOrReuseRemuxAsset(
	ctx context.Context,
	hash string,
	kind domain.ExternalArtifactKind,
	label string,
	asset *remuxAssetPlan,
) (domain.ExternalArtifact, error) {
	art := domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: hash,
		Kind:        kind,
		FilePath:    asset.targetAbs,
		SourcePath:  asset.sourceRel,
	}
	if asset.ReuseReady {
		return art, nil
	}

	if err := copyFileAtomic(ctx, asset.sourceAbs, asset.targetAbs); err != nil {
		return domain.ExternalArtifact{}, fmt.Errorf("copy remux %s %q: %w", label, asset.sourceRel, err)
	}
	if info, err := os.Lstat(asset.targetAbs); err == nil {
		art.Identity = fileIdentityFromInfo(info)
	}
	if err := s.history.UpsertExternalArtifact(ctx, art); err != nil {
		return domain.ExternalArtifact{}, fmt.Errorf("save remux %s artifact: %w", label, err)
	}
	return art, nil
}

func (s *Service) stageRemuxCompletion(
	ctx context.Context,
	job *remuxJob,
	artifacts []domain.ExternalArtifact,
) (*domain.RemuxCompletion, error) {
	factFiles, scopes, err := s.captureRemuxFactScopes(ctx, job, artifacts)
	if err != nil {
		return nil, err
	}

	fact := buildRemuxEnrichmentFact(job, factFiles, scopes)
	completion := &domain.RemuxCompletion{
		ID:               domain.RemuxFinalizationID(newUUIDv7()),
		TorrentHash:      job.hash,
		Tag:              job.remuxTag,
		Fact:             fact,
		SupersededScopes: append([]domain.HistoryScope(nil), job.supersededScopes...),
		ReplaceHistory:   job.replaceHistory,
	}

	statusCtx, statusCancel := context.WithTimeout(context.WithoutCancel(ctx), statusUpdateTimeout)
	defer statusCancel()

	id, stageErr := s.history.StageRemuxCompletion(statusCtx, completion)
	if stageErr != nil {
		return nil, fmt.Errorf("stage remux completion: %w", stageErr)
	}
	if !id.Empty() {
		completion.ID = id
	}
	return completion, nil
}

func (s *Service) captureRemuxFactScopes(
	ctx context.Context,
	job *remuxJob,
	artifacts []domain.ExternalArtifact,
) ([]domain.HistoryFactFile, []domain.HistoryScope, error) {
	if len(artifacts) == 0 {
		return nil, nil, nil
	}
	if s.capturer == nil {
		return nil, nil, errors.New("scope capturer is required to record remux artifacts")
	}

	cleanMediaRoot := filepath.Clean(job.mediaRoot)
	scope := domain.HistoryScope{
		Root:        cleanMediaRoot,
		MediaRoot:   cleanMediaRoot,
		PrivateDirs: collectRemuxPrivateDirs(cleanMediaRoot, job.targetDir, len(job.extras) > 0),
		Paths:       make([]domain.HistoryPath, 0, len(artifacts)),
	}
	for i := range artifacts {
		art := &artifacts[i]
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path: art.FilePath,
			Kind: art.Kind,
		})
	}

	evidence, err := s.capturer.Capture(ctx, &scope)
	if err != nil {
		return nil, nil, fmt.Errorf("capture remux artifacts: %w", err)
	}

	identities := make(map[string]domain.FileIdentity, len(evidence.Items))
	for i := range evidence.Items {
		item := &evidence.Items[i]
		if item.State != domain.HistoryPathPresent {
			return nil, nil, fmt.Errorf("capture remux artifact %q: unexpected state %s", item.Path, item.State)
		}
		identities[item.Path] = item.Identity
	}

	factFiles := make([]domain.HistoryFactFile, 0, len(artifacts))
	for i := range artifacts {
		art := &artifacts[i]
		identity, ok := identities[art.FilePath]
		if !ok {
			return nil, nil, fmt.Errorf("capture remux artifact %q: missing evidence", art.FilePath)
		}
		factFiles = append(factFiles, domain.HistoryFactFile{
			Kind:       art.Kind,
			Path:       art.FilePath,
			SourcePath: art.SourcePath,
			Identity:   identity,
		})
	}

	// Пути очистки читаются из external_files; не дублируем их в fact.Scopes.
	scope.Paths = nil
	return factFiles, []domain.HistoryScope{scope}, nil
}

// collectRemuxPrivateDirs собирает уникальные частные каталоги строго внутри mediaRoot.
func collectRemuxPrivateDirs(cleanMediaRoot, targetDir string, hasExtras bool) []string {
	seen := make(map[string]struct{})
	var dirs []string
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if clean == "" || clean == cleanMediaRoot {
			return
		}
		rel, err := filepath.Rel(cleanMediaRoot, clean)
		if err != nil || rel == "." || rel == parentDirSegment || filepath.IsAbs(rel) || strings.HasPrefix(rel, parentDirSegment+string(filepath.Separator)) {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		dirs = append(dirs, clean)
	}

	add(filepath.Dir(targetDir))
	add(targetDir)
	if hasExtras {
		add(filepath.Join(targetDir, extrasDirName))
	}
	sort.Strings(dirs)
	return dirs
}

func buildRemuxEnrichmentFact(
	job *remuxJob,
	factFiles []domain.HistoryFactFile,
	scopes []domain.HistoryScope,
) domain.EnrichmentFact {
	var firstEp, lastEp string
	renames := make([]domain.HistoryRename, 0, len(job.episodes)+len(job.extras)+1)
	for i := range job.episodes {
		ep := &job.episodes[i]
		if firstEp == "" {
			firstEp = ep.TargetName
		}
		lastEp = ep.TargetName
		renames = append(renames, domain.HistoryRename{
			SourceName: ep.Plan.VideoSourcePath,
			TargetName: ep.TargetFilePath,
		})
	}
	if job.poster != nil {
		renames = append(renames, domain.HistoryRename{
			SourceName: job.poster.sourceRel,
			TargetName: job.poster.targetAbs,
		})
	}
	for i := range job.extras {
		renames = append(renames, domain.HistoryRename{
			SourceName: job.extras[i].sourceRel,
			TargetName: job.extras[i].targetAbs,
		})
	}

	steps := make([]string, 0, len(job.episodes)+2)
	for i := range job.episodes {
		ep := &job.episodes[i]
		if ep.ReuseReady {
			steps = append(steps, fmt.Sprintf("reused episode %s", ep.TargetName))
		} else {
			steps = append(steps, fmt.Sprintf("remuxed episode %s", ep.TargetName))
		}
	}
	if job.poster != nil && !job.poster.SkipCopy {
		if job.poster.ReuseReady {
			steps = append(steps, fmt.Sprintf("reused poster %s", job.poster.targetAbs))
		} else {
			steps = append(steps, fmt.Sprintf("copied poster %s", job.poster.targetAbs))
		}
	} else if job.skippedPosterPath != "" {
		steps = append(steps, fmt.Sprintf("skipped shared poster %s", job.skippedPosterPath))
	}
	for i := range job.extras {
		if job.extras[i].ReuseReady {
			steps = append(steps, fmt.Sprintf("reused extra %s", job.extras[i].targetAbs))
		} else {
			steps = append(steps, fmt.Sprintf("copied extra %s", job.extras[i].targetAbs))
		}
	}

	return domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      domain.HistoryRevision(domain.NewUUIDv7()),
		Category:      job.sourceCategory,
		Tag:           job.remuxTag,
		Steps:         steps,
		SourcePath:    job.sourceDir,
		TargetPath:    job.targetDir,
		Summary: domain.HistorySummaryData{
			Title:           job.title,
			Subtitle:        job.seasonCode,
			Strategy:        domain.StrategyRemux,
			Category:        job.sourceCategory,
			RemuxTag:        job.remuxTag,
			BasePath:        job.targetDir,
			EpisodeCount:    len(job.episodes),
			FirstTargetName: firstEp,
			LastTargetName:  lastEp,
			HasPoster:       job.poster != nil && !job.poster.SkipCopy,
			HasExtra:        len(job.extras) > 0,
		},
		Renames: renames,
		Files:   factFiles,
		Scopes:  scopes,
	}
}

func (s *Service) finalizeRemuxCompletion(
	ctx context.Context,
	completion *domain.RemuxCompletion,
) (key domain.HistoryKey, tagWarn string, err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.HistoryKey{}, "", fmt.Errorf("finalize remux completion interrupted: %w", ctxErr)
	}

	tagOutcome, warn, tagErr := s.resolveAndAssignRemuxTag(ctx, completion.TorrentHash, completion.Tag)
	if tagErr != nil {
		return domain.HistoryKey{}, "", fmt.Errorf("finalize remux completion interrupted: %w", tagErr)
	}

	statusCtx, statusCancel := context.WithTimeout(context.WithoutCancel(ctx), statusUpdateTimeout)
	defer statusCancel()

	key, pubErr := s.history.PublishRemuxCompletion(statusCtx, completion.ID, tagOutcome)
	if pubErr != nil {
		s.log.ErrorContext(statusCtx, "failed to publish remux completion; keeping staged result",
			"hash", completion.TorrentHash, "stage_id", completion.ID, "tag_outcome", tagOutcome, "error", pubErr)
		return domain.HistoryKey{}, warn, fmt.Errorf("publish remux completion: %w", pubErr)
	}

	cleanupWarn := s.cleanupSupersededScopes(statusCtx, completion.TorrentHash, completion.SupersededScopes)
	warn = joinNonEmptyWarnings(warn, cleanupWarn)

	if warn != "" {
		s.log.WarnContext(statusCtx, "remux published with warnings",
			"hash", completion.TorrentHash, "stage_id", completion.ID, "tag", completion.Tag, "tag_outcome", tagOutcome, "warning", warn)
	} else {
		s.log.InfoContext(statusCtx, "background remux completed",
			"hash", completion.TorrentHash, "stage_id", completion.ID, "target_path", completion.Fact.TargetPath, "tag", completion.Tag)
	}
	return key, warn, nil
}

func (s *Service) resolveAndAssignRemuxTag(ctx context.Context, hash, tag string) (outcome domain.RemuxTagOutcome, warning string, err error) {
	trimmedTag := strings.TrimSpace(tag)
	if trimmedTag == "" {
		return domain.RemuxTagNotAssigned, "", nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", "", ctxErr
	}
	if s.torrents == nil {
		return domain.RemuxTagUnknown, fmt.Sprintf("warning: verify remux tag %q: qbittorrent unavailable", trimmedTag), nil
	}

	dl, getErr := s.torrents.GetDownload(ctx, hash)
	if getErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", ctxErr
		}
		if errors.Is(getErr, context.Canceled) {
			return "", "", getErr
		}
		if errors.Is(getErr, domain.ErrAnimeProcDownloadNotFound) {
			return domain.RemuxTagNotAssigned, fmt.Sprintf("warning: verify remux tag %q: download not found", trimmedTag), nil
		}
		return domain.RemuxTagUnknown, fmt.Sprintf("warning: verify remux tag %q: %v", trimmedTag, getErr), nil
	}
	if domain.HasRemuxTag(dl.Tags, trimmedTag) {
		return domain.RemuxTagAssigned, "", nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", "", ctxErr
	}
	if tagErr := s.torrents.EnsureTagAndAssign(ctx, hash, trimmedTag); tagErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", ctxErr
		}
		if errors.Is(tagErr, context.Canceled) {
			return "", "", tagErr
		}
		if errors.Is(tagErr, context.DeadlineExceeded) || errors.Is(tagErr, domain.ErrHistoryTorrentOutcomeUnknown) {
			return domain.RemuxTagUnknown, fmt.Sprintf("warning: assign remux tag %q: %v", trimmedTag, tagErr), nil
		}
		return domain.RemuxTagNotAssigned, fmt.Sprintf("warning: assign remux tag %q: %v", trimmedTag, tagErr), nil
	}
	return domain.RemuxTagAssigned, "", nil
}

func (s *Service) retryStagedRemux(
	ctx context.Context,
	hash string,
	expected *domain.RemuxCompletion,
) (domain.AnimeProcessResult, error) {
	cancel, ok := s.tryAcquireActive(hash)
	if !ok {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
	}
	defer func() {
		cancel()
		s.releaseActive(hash)
	}()

	staged, loadErr := s.history.GetRemuxFinalization(ctx, hash)
	if loadErr != nil {
		return domain.AnimeProcessResult{}, fmt.Errorf("reload remux finalization: %w", loadErr)
	}
	if staged == nil || staged.ID != expected.ID {
		return domain.AnimeProcessResult{}, fmt.Errorf("%w: staged remux %s changed concurrently", domain.ErrHistoryRemuxStageConflict, expected.ID)
	}

	if s.stageChecker == nil {
		return domain.AnimeProcessResult{}, errors.New("remux stage checker is required to finalize staged completion")
	}

	outcome, reason, checkErr := s.stageChecker.CheckStagedArtifacts(ctx, staged)
	if checkErr != nil {
		if reason != "" {
			return domain.AnimeProcessResult{}, fmt.Errorf("check staged remux artifacts: %s: %w", reason, checkErr)
		}
		return domain.AnimeProcessResult{}, fmt.Errorf("check staged remux artifacts: %w", checkErr)
	}

	switch outcome {
	case RemuxStageCheckTransientError:
		if reason == "" {
			reason = "temporary filesystem access error"
		}
		return domain.AnimeProcessResult{}, fmt.Errorf("staged remux artifacts unavailable: %s", reason)

	case RemuxStageCheckMissingOrCorrupted:
		return s.resetStagedRemuxResult(ctx, hash, staged, reason)

	case RemuxStageCheckOK:
		return s.finalizeStagedRemuxResult(ctx, hash, staged)

	default:
		return domain.AnimeProcessResult{}, fmt.Errorf("unexpected remux stage check outcome %q", outcome)
	}
}

func (s *Service) resetStagedRemuxResult(
	ctx context.Context,
	hash string,
	staged *domain.RemuxCompletion,
	reason string,
) (domain.AnimeProcessResult, error) {
	resetRes, resetErr := s.history.ResetRemuxCompletion(ctx, staged.ID)
	if resetErr != nil {
		return domain.AnimeProcessResult{}, fmt.Errorf("reset remux finalization: %w", resetErr)
	}
	if resetRes.Outcome != domain.RemuxResetCompleted {
		return domain.AnimeProcessResult{}, fmt.Errorf("%w: reset remux stage %s outcome %s", domain.ErrHistoryRemuxStageConflict, staged.ID, resetRes.Outcome)
	}
	var warnings []string
	if reason != "" {
		warnings = append(warnings, reason)
	}
	return domain.AnimeProcessResult{
		TorrentHash: hash,
		Title:       staged.Fact.Summary.Title,
		SeasonCode:  staged.Fact.Summary.Subtitle,
		Strategy:    domain.StrategyRemux,
		State:       domain.AnimeProcessStateRemuxStageReset,
		SourcePath:  staged.Fact.SourcePath,
		TargetPath:  staged.Fact.TargetPath,
		RemuxTag:    staged.Tag,
		Warnings:    warnings,
	}, nil
}

func (s *Service) finalizeStagedRemuxResult(
	ctx context.Context,
	hash string,
	staged *domain.RemuxCompletion,
) (domain.AnimeProcessResult, error) {
	key, tagWarn, finErr := s.finalizeRemuxCompletion(ctx, staged)
	if finErr != nil {
		return domain.AnimeProcessResult{}, finErr
	}
	var warnings []string
	if tagWarn != "" {
		warnings = append(warnings, tagWarn)
	}
	return domain.AnimeProcessResult{
		TorrentHash:    hash,
		Title:          staged.Fact.Summary.Title,
		SeasonCode:     staged.Fact.Summary.Subtitle,
		Strategy:       domain.StrategyRemux,
		State:          domain.AnimeProcessStateCompleted,
		SourcePath:     staged.Fact.SourcePath,
		TargetPath:     staged.Fact.TargetPath,
		TargetCategory: staged.Fact.Category,
		RemuxTag:       staged.Tag,
		HistoryID:      key.ID,
		Warnings:       warnings,
	}, nil
}

func (s *Service) failRemuxJob(ctx context.Context, hash string, cause error) {
	statusCtx, statusCancel := context.WithTimeout(context.WithoutCancel(ctx), statusUpdateTimeout)
	defer statusCancel()

	errText := cause.Error()
	if updateErr := s.history.UpdateAnimeProcessingStatus(statusCtx, hash, string(domain.StatusFailed), errText, false); updateErr != nil {
		s.log.ErrorContext(statusCtx, "failed to update remux failed status", "hash", hash, "cause", errText, "error", updateErr)
		return
	}
	s.log.WarnContext(statusCtx, "background remux failed", "hash", hash, "reason", errText)
}

func copyFileAtomic(ctx context.Context, srcPath, dstPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	//nolint:gosec // G304: путь к исходному файлу раздачи поступает из подтверждённого плана обработки
	srcFile, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source file %q: %w", srcPath, err)
	}
	defer func() {
		_ = srcFile.Close()
	}()

	dstDir := filepath.Dir(dstPath)
	if mkErr := os.MkdirAll(dstDir, remuxDirPerms); mkErr != nil {
		return fmt.Errorf("create destination directory %q: %w", dstDir, mkErr)
	}

	tmpFile, err := createAtomicTempFile(dstDir, filepath.Base(dstPath))
	if err != nil {
		return fmt.Errorf("create temporary file in %q: %w", dstDir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := copyWithContext(ctx, tmpFile, srcFile); err != nil {
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync temporary file %q: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temporary file %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("rename temporary file %q to %q: %w", tmpPath, dstPath, err)
	}

	cleanupTmp = false
	return nil
}

func createAtomicTempFile(dstDir, baseName string) (*os.File, error) {
	var tokenBytes [remuxTempTokenBytes]byte
	for range maxRemuxTempAttempts {
		if _, err := rand.Read(tokenBytes[:]); err != nil {
			return nil, fmt.Errorf("generate temporary file name: %w", err)
		}
		tmpPath := filepath.Join(dstDir, baseName+"."+hex.EncodeToString(tokenBytes[:])+".tmp")
		//nolint:gosec // G304: временный файл создаётся с O_EXCL в целевом каталоге переупаковки с учётом umask/ACL
		file, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, remuxFilePerms)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return nil, errors.New("could not allocate unique temporary file name")
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, copyBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return fmt.Errorf("write temporary copy: %w", writeErr)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return fmt.Errorf("read source copy: %w", readErr)
		}
	}
}
