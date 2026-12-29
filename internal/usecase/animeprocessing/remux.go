package animeprocessing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	opKindFont   = "font"
	mkvExtension = ".mkv"
	// Права для общих медиафайлов и каталогов задаются с учётом umask процесса и default ACL на NAS.
	remuxDirPerms         = 0o777
	remuxFilePerms        = 0o666
	remuxTempTokenBytes   = 16
	maxRemuxTempAttempts  = 8
	spaceMarginDivisor    = 20 // 5% запас поверх суммарного объёма сборки
	baseRemuxInodeReserve = 4  // каталоги <Title>, Season XX, extras и временный .tmp файл
	statusUpdateTimeout   = 5 * time.Second
	copyBufferSize        = 64 * 1024
)

type remuxPlannedEpisode struct {
	Plan           domain.AnimeEpisodePlan
	TargetName     string
	TargetFilePath string
	ReuseReady     bool
}

type remuxAssetPlan struct {
	sourceRel    string
	sourceAbs    string
	targetAbs    string
	ReuseReady   bool
	SkipCopy     bool
	SharedNotice string
}

type remuxBuildPlan struct {
	episodes         []remuxPlannedEpisode
	poster           *remuxAssetPlan
	extras           []remuxAssetPlan
	ops              []domain.AnimePlannedFileOp
	reusedCount      int
	buildCount       int
	supersededScopes []domain.HistoryScope
}

type remuxJob struct {
	hash              string
	title             string
	seasonCode        string
	sourceCategory    string
	sourceDir         string
	mediaRoot         string
	targetDir         string
	remuxTag          string
	requiredBytes     uint64
	requiredInodes    uint64
	episodes          []remuxPlannedEpisode
	fontFiles         []string
	poster            *remuxAssetPlan
	skippedPosterPath string
	extras            []remuxAssetPlan
	supersededScopes  []domain.HistoryScope
	replaceHistory    *domain.HistoryReplaceTarget
}

func (s *Service) startRemux(
	ctx context.Context,
	dl *TorrentDownload,
	plan *domain.AnimeEnrichmentPlan,
	dryRun bool,
	release func(),
) (domain.AnimeProcessResult, error) {
	hash := strings.TrimSpace(plan.TorrentHash)
	if !dryRun {
		if err := s.validateRemuxStartPreconditions(ctx, hash); err != nil {
			return domain.AnimeProcessResult{}, err
		}
	}

	mediaRoot, targetDir, err := s.resolveRemuxTargetDir(ctx, dl.SavePath, plan)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	builtPlan, err := buildRemuxPlan(dl.SavePath, targetDir, plan)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	if !dryRun {
		if mkvErr := s.checkMKVMergeAvailable(); mkvErr != nil {
			return domain.AnimeProcessResult{}, mkvErr
		}
	}

	checkpoint := s.evaluateRemuxReuse(ctx, hash, mediaRoot, plan, &builtPlan)
	assetWarnings, conflictErr := s.prepareRemuxOwnershipAndAssets(ctx, hash, replaceOldHash(plan.ReplaceHistory), targetDir, checkpoint, &builtPlan)
	if conflictErr != nil {
		return domain.AnimeProcessResult{}, conflictErr
	}

	result := domain.AnimeProcessResult{
		TorrentHash:         hash,
		Title:               plan.Title,
		SeasonCode:          plan.SeasonCode,
		Strategy:            domain.StrategyRemux,
		DryRun:              dryRun,
		SourcePath:          dl.SavePath,
		TargetPath:          targetDir,
		TargetCategory:      dl.Category,
		RemuxTag:            s.opts.RemuxTag,
		ReusedEpisodesCount: builtPlan.reusedCount,
		BuildEpisodesCount:  builtPlan.buildCount,
		Operations:          builtPlan.ops,
		Warnings:            assetWarnings,
	}

	if dryRun {
		result.State = domain.AnimeProcessStateDryRun
		return result, nil
	}

	reqBytes, reqInodes, err := s.checkRemuxDiskSpace(ctx, dl.SavePath, targetDir, plan, &builtPlan)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	return s.launchRemuxBackgroundJob(ctx, dl, plan, mediaRoot, targetDir, reqBytes, reqInodes, release, &builtPlan, &result)
}

func (s *Service) validateRemuxStartPreconditions(ctx context.Context, hash string) error {
	if s.isActive(hash) {
		return domain.ErrAnimeProcAlreadyActive
	}
	if err := s.validateRemuxDependencies(); err != nil {
		return err
	}
	return s.ensureNoPreparedRemuxStage(ctx, hash)
}

func (s *Service) launchRemuxBackgroundJob(
	ctx context.Context,
	dl *TorrentDownload,
	plan *domain.AnimeEnrichmentPlan,
	mediaRoot, targetDir string,
	requiredBytes, requiredInodes uint64,
	release func(),
	builtPlan *remuxBuildPlan,
	result *domain.AnimeProcessResult,
) (domain.AnimeProcessResult, error) {
	hash := strings.TrimSpace(plan.TorrentHash)
	jobCtx, cancel, dynPosterWarn, acqErr := s.tryAcquireRemuxJob(hash, builtPlan)
	if acqErr != nil {
		return domain.AnimeProcessResult{}, acqErr
	}
	if dynPosterWarn != "" {
		result.Warnings = append(result.Warnings, dynPosterWarn)
		result.Operations = builtPlan.ops
	}

	if stagedErr := s.ensureNoPreparedRemuxStage(ctx, hash); stagedErr != nil {
		s.releaseActive(hash)
		cancel()
		return domain.AnimeProcessResult{}, stagedErr
	}

	if err := s.saveRemuxStartHistory(ctx, hash, dl.SavePath, targetDir, plan); err != nil {
		s.releaseActive(hash)
		cancel()
		return domain.AnimeProcessResult{}, err
	}

	job := newRemuxJob(hash, dl.Category, dl.SavePath, mediaRoot, targetDir, s.opts.RemuxTag, requiredBytes, requiredInodes, plan, builtPlan)
	s.wg.Add(1)
	go s.runRemuxJob(jobCtx, cancel, release, job)

	result.State = domain.AnimeProcessStateStarted
	return *result, nil
}

func (s *Service) ensureNoPreparedRemuxStage(ctx context.Context, hash string) error {
	if s.history == nil {
		return nil
	}
	staged, err := s.history.GetRemuxFinalization(ctx, hash)
	if err != nil {
		return fmt.Errorf("check existing remux finalization: %w", err)
	}
	if staged != nil {
		return fmt.Errorf("%w: anime %s has prepared finalization", domain.ErrHistoryRemuxStageConflict, hash)
	}
	return nil
}

func (s *Service) validateRemuxDependencies() error {
	if s.history == nil {
		return errors.New("history store is required")
	}
	if s.remuxer == nil {
		return errors.New("remux runner is required")
	}
	if s.disk == nil {
		return errors.New("disk space checker is required")
	}
	return nil
}

func (s *Service) resolveRemuxTargetDir(ctx context.Context, sourceDir string, plan *domain.AnimeEnrichmentPlan) (mediaRoot, targetDir string, err error) {
	if s.opts.EnrichedCategory == "" {
		return "", "", domain.ErrAnimeProcTargetCategoryNotSet
	}
	catSavePath, err := s.torrents.GetCategorySavePath(ctx, s.opts.EnrichedCategory)
	if err != nil {
		return "", "", err
	}
	targetDir, err = domain.BuildAnimeRemuxTargetDir(catSavePath, plan.Title, plan.SeasonCode)
	if err != nil {
		return "", "", err
	}
	if err := validateDistinctTargetDir(sourceDir, catSavePath, targetDir); err != nil {
		return "", "", err
	}
	return filepath.Clean(strings.TrimSpace(catSavePath)), targetDir, nil
}

func (s *Service) checkMKVMergeAvailable() error {
	if err := s.remuxer.CheckAvailable(); err != nil {
		if errors.Is(err, domain.ErrAnimeProcMKVMergeUnavailable) {
			return err
		}
		return fmt.Errorf("%w: %w", domain.ErrAnimeProcMKVMergeUnavailable, err)
	}
	return nil
}

func (s *Service) checkRemuxDiskSpace(
	ctx context.Context,
	sourceDir, targetDir string,
	plan *domain.AnimeEnrichmentPlan,
	built *remuxBuildPlan,
) (reqBytes, reqInodes uint64, err error) {
	reqBytes, reqInodes = computeRemuxSpaceRequirement(sourceDir, built.episodes, plan.FontFiles, built.poster, built.extras)
	if spaceErr := s.disk.CheckTargetSpace(ctx, targetDir, reqBytes, reqInodes); spaceErr != nil {
		return 0, 0, spaceErr
	}
	return reqBytes, reqInodes, nil
}

func (s *Service) evaluateRemuxReuse(
	ctx context.Context,
	hash, mediaRoot string,
	plan *domain.AnimeEnrichmentPlan,
	built *remuxBuildPlan,
) *domain.AnimeRemuxCheckpoint {
	if s.history == nil {
		return nil
	}
	checkpoint, err := s.history.GetIncompleteRemux(ctx, hash)
	if err != nil {
		s.log.WarnContext(ctx, "failed to load incomplete remux checkpoint; rebuilding all episodes", "hash", hash, "error", err)
	}
	if s.checker == nil {
		return checkpoint
	}
	hasCheckpoint := checkpoint != nil && len(checkpoint.CompletedEpisodes) > 0
	oldHash := replaceOldHash(plan.ReplaceHistory)
	if !hasCheckpoint && oldHash == "" {
		return checkpoint
	}
	if dirErr := s.checker.CheckDir(ctx, mediaRoot); dirErr != nil {
		s.log.WarnContext(ctx, "target anime category directory is unavailable for remux reuse check", "hash", hash, "path", mediaRoot, "error", dirErr)
		return checkpoint
	}

	if hasCheckpoint {
		completedByEp := make(map[int]domain.AnimeCompletedEpisodeRecord, len(checkpoint.CompletedEpisodes))
		for i := range checkpoint.CompletedEpisodes {
			rec := checkpoint.CompletedEpisodes[i]
			completedByEp[rec.EpisodeNumber] = rec
		}
		for i := range built.episodes {
			ep := &built.episodes[i]
			prev, ok := completedByEp[ep.Plan.EpisodeNumber]
			ep.ReuseReady = ok && s.isRemuxEpisodeReusable(ctx, ep, &prev)
		}
	}
	if oldHash != "" {
		s.applyRedownloadRemuxReuse(ctx, oldHash, mediaRoot, plan, built)
	}

	syncRemuxReuseCounts(built)
	return checkpoint
}

func (s *Service) applyRedownloadRemuxReuse(
	ctx context.Context,
	oldHash, mediaRoot string,
	plan *domain.AnimeEnrichmentPlan,
	built *remuxBuildPlan,
) {
	oldAnime, err := s.history.GetAnimeByHash(ctx, oldHash)
	if err != nil || oldAnime == nil || strings.TrimSpace(oldAnime.PlanJSON) == "" {
		if err != nil {
			s.log.WarnContext(ctx, "failed to load old anime plan for remux redownload reuse", "old_hash", oldHash, "error", err)
		}
		return
	}
	var oldPlan domain.AnimeEnrichmentPlan
	if unmarshalErr := json.Unmarshal([]byte(oldAnime.PlanJSON), &oldPlan); unmarshalErr != nil {
		s.log.WarnContext(ctx, "failed to decode old anime plan for remux redownload reuse", "old_hash", oldHash, "error", unmarshalErr)
		return
	}
	oldArts, artErr := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, oldHash)
	if artErr != nil {
		s.log.WarnContext(ctx, "failed to list old anime artifacts for remux redownload reuse", "old_hash", oldHash, "error", artErr)
		return
	}

	decisions := domain.EvaluateRemuxRedownloadReuse(&domain.RemuxRedownloadReuseInput{
		TargetCategorySavePath: mediaRoot,
		OldPlan:                &oldPlan,
		NewPlan:                plan,
		OldArtifacts:           oldArts,
	})
	for i := range built.episodes {
		ep := &built.episodes[i]
		if ep.ReuseReady {
			continue
		}
		dec, ok := decisions[ep.Plan.EpisodeNumber]
		if !ok || !dec.FingerprintAndSizesOK || !pathsEqual(dec.TargetFilePath, ep.TargetFilePath) {
			continue
		}
		status, chkErr := s.checker.CheckMKV(ctx, ep.TargetFilePath, dec.ExpectedMKVSize)
		if chkErr == nil && status == domain.RemuxFileIntact {
			ep.ReuseReady = true
		}
	}
}

func syncRemuxReuseCounts(built *remuxBuildPlan) {
	reusableTargets := make(map[string]bool, len(built.episodes))
	reusedCount := 0
	buildCount := 0
	for i := range built.episodes {
		if built.episodes[i].ReuseReady {
			reusableTargets[built.episodes[i].TargetFilePath] = true
			reusedCount++
		} else {
			buildCount++
		}
	}
	built.reusedCount = reusedCount
	built.buildCount = buildCount
	for i := range built.ops {
		op := &built.ops[i]
		if op.Kind == opKindEpisode || op.Kind == opKindTrack {
			op.ReuseReady = reusableTargets[op.TargetPath]
		}
	}
}

func (s *Service) isRemuxEpisodeReusable(
	ctx context.Context,
	ep *remuxPlannedEpisode,
	prev *domain.AnimeCompletedEpisodeRecord,
) bool {
	if strings.TrimSpace(prev.TargetFilePath) == "" {
		return false
	}
	if !pathsEqual(prev.TargetFilePath, ep.TargetFilePath) {
		return false
	}
	if prev.BuildFingerprint == "" || prev.BuildFingerprint != ep.Plan.BuildFingerprint {
		return false
	}

	status, err := s.checker.CheckMKV(ctx, ep.TargetFilePath, prev.FileSize)
	if err != nil {
		s.log.WarnContext(ctx, "failed to check completed remux episode mkv", "episode", ep.Plan.EpisodeNumber, "path", ep.TargetFilePath, "error", err)
		return false
	}
	return status == domain.RemuxFileIntact
}

func buildRemuxPlan(sourceDir, targetDir string, plan *domain.AnimeEnrichmentPlan) (remuxBuildPlan, error) {
	built := remuxBuildPlan{
		episodes: make([]remuxPlannedEpisode, 0, len(plan.Episodes)),
		ops:      make([]domain.AnimePlannedFileOp, 0, len(plan.Episodes)+len(plan.FontFiles)+len(plan.ExtraFiles)+1),
	}

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		targetName, err := domain.ResolveAnimeRemuxEpisodeTargetName(ep)
		if err != nil {
			return remuxBuildPlan{}, err
		}
		targetFilePath := filepath.Join(targetDir, targetName)
		epCopy := *ep
		epCopy.Tracks = append([]domain.AnimeEpisodeTrackPlan(nil), ep.Tracks...)
		if strings.TrimSpace(epCopy.BuildFingerprint) == "" {
			epCopy.BuildFingerprint = domain.BuildEpisodeFingerprint(targetName, epCopy.VideoSourcePath, epCopy.Tracks, plan.FontFiles)
		}

		plannedEp := remuxPlannedEpisode{
			Plan:           epCopy,
			TargetName:     targetName,
			TargetFilePath: targetFilePath,
			ReuseReady:     false,
		}
		built.episodes = append(built.episodes, plannedEp)
		built.buildCount++

		built.ops = append(built.ops, domain.AnimePlannedFileOp{
			Kind:       opKindEpisode,
			SourcePath: normalizeSlashPath(ep.VideoSourcePath),
			TargetPath: targetFilePath,
			ReuseReady: plannedEp.ReuseReady,
		})
	}

	for i := range built.episodes {
		ep := &built.episodes[i]
		for j := range ep.Plan.Tracks {
			tr := &ep.Plan.Tracks[j]
			src := normalizeSlashPath(tr.SourcePath)
			if src == "" {
				return remuxBuildPlan{}, fmt.Errorf("episode %d track source path is required", ep.Plan.EpisodeNumber)
			}
			built.ops = append(built.ops, domain.AnimePlannedFileOp{
				Kind:       opKindTrack,
				SourcePath: src,
				TargetPath: ep.TargetFilePath,
				Language:   tr.Language,
				Group:      tr.Group,
				ReuseReady: ep.ReuseReady,
			})
		}
	}

	for _, rawFont := range plan.FontFiles {
		fontSrc := normalizeSlashPath(rawFont)
		if fontSrc == "" {
			continue
		}
		built.ops = append(built.ops, domain.AnimePlannedFileOp{
			Kind:       opKindFont,
			SourcePath: fontSrc,
			TargetPath: targetDir,
		})
	}

	if posterSrc := normalizeSlashPath(plan.PosterFile); posterSrc != "" {
		ext := normalizedSourceExt(posterSrc)
		if ext == "" {
			ext = defaultPosterExt
		}
		posterTarget := filepath.Join(targetDir, "poster"+ext)
		built.poster = &remuxAssetPlan{
			sourceRel: posterSrc,
			sourceAbs: resolvePlanSourcePath(sourceDir, posterSrc),
			targetAbs: posterTarget,
		}
		built.ops = append(built.ops, domain.AnimePlannedFileOp{
			Kind:       opKindPoster,
			SourcePath: posterSrc,
			TargetPath: posterTarget,
		})
	}

	extrasDir := filepath.Join(targetDir, extrasDirName)
	usedExtras := make(map[string]struct{})
	for _, rawExtra := range plan.ExtraFiles {
		extraSrc := normalizeSlashPath(rawExtra)
		if extraSrc == "" {
			continue
		}
		baseName := domain.SanitizePathComponent(path.Base(extraSrc))
		if baseName == "" {
			baseName = "extra" + normalizedSourceExt(extraSrc)
		}
		dedupName := uniqueTargetRelPath("", baseName, usedExtras)
		extraTarget := filepath.Join(extrasDir, dedupName)
		built.extras = append(built.extras, remuxAssetPlan{
			sourceRel: extraSrc,
			sourceAbs: resolvePlanSourcePath(sourceDir, extraSrc),
			targetAbs: extraTarget,
		})
		built.ops = append(built.ops, domain.AnimePlannedFileOp{
			Kind:       opKindExtra,
			SourcePath: extraSrc,
			TargetPath: extraTarget,
		})
	}

	return built, nil
}

func computeRemuxSpaceRequirement(
	sourceDir string,
	episodes []remuxPlannedEpisode,
	fontFiles []string,
	poster *remuxAssetPlan,
	extras []remuxAssetPlan,
) (requiredBytes, requiredInodes uint64) {
	var fontsSize uint64
	for _, fontPath := range fontFiles {
		fontsSize += statSourceFileSize(resolvePlanSourcePath(sourceDir, fontPath))
	}

	var totalBuildBytes uint64
	var maxEpisodeBytes uint64
	requiredInodes = baseRemuxInodeReserve

	for i := range episodes {
		ep := &episodes[i]
		if ep.ReuseReady {
			continue
		}
		epBytes := statSourceFileSize(resolvePlanSourcePath(sourceDir, ep.Plan.VideoSourcePath)) + fontsSize
		for j := range ep.Plan.Tracks {
			epBytes += statSourceFileSize(resolvePlanSourcePath(sourceDir, ep.Plan.Tracks[j].SourcePath))
		}
		totalBuildBytes += epBytes
		if epBytes > maxEpisodeBytes {
			maxEpisodeBytes = epBytes
		}
		requiredInodes++
	}

	var assetsBytes uint64
	if poster != nil && !poster.ReuseReady && !poster.SkipCopy {
		assetsBytes += statSourceFileSize(poster.sourceAbs)
		requiredInodes++
	}
	for i := range extras {
		if extras[i].ReuseReady {
			continue
		}
		assetsBytes += statSourceFileSize(extras[i].sourceAbs)
		requiredInodes++
	}

	marginBytes := totalBuildBytes / spaceMarginDivisor
	requiredBytes = totalBuildBytes + maxEpisodeBytes + marginBytes + assetsBytes
	return requiredBytes, requiredInodes
}

func statSourceFileSize(filePath string) uint64 {
	if strings.TrimSpace(filePath) == "" {
		return 0
	}
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		return 0
	}
	return uint64(max(info.Size(), 0))
}

func (s *Service) saveRemuxStartHistory(
	ctx context.Context,
	hash, sourceDir, targetDir string,
	plan *domain.AnimeEnrichmentPlan,
) error {
	planBytes, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("marshal anime enrichment plan: %w", err)
	}

	detectedParts := make([]string, 0, len(plan.Episodes))
	for i := range plan.Episodes {
		detectedParts = append(detectedParts, plan.Episodes[i].EpisodeCode)
	}

	record := &domain.Anime{
		ID:               newUUIDv7(),
		TorrentHash:      hash,
		Title:            plan.Title,
		Season:           parseSeasonNumber(plan.SeasonCode),
		DetectedBase:     plan.Title,
		DetectedParts:    detectedParts,
		Strategy:         string(domain.StrategyRemux),
		Mode:             normalizeProcessMode(plan.Mode),
		ProcessingStatus: string(domain.StatusProcessing),
		ProcessingError:  "",
		Applied:          false,
		Orphaned:         false,
		SavePath:         sourceDir,
		TargetPath:       targetDir,
		VoiceGroups:      append([]string(nil), plan.SelectedVoiceGroups...),
		SubtitleGroups:   append([]string(nil), plan.SelectedSubtitleGroups...),
		CustomPattern:    plan.MatchedPattern,
		PlanJSON:         string(planBytes),
		PlanDigest:       domain.ComputePlanDigest(planBytes),
	}

	if err := s.history.SaveAnime(ctx, record); err != nil {
		return fmt.Errorf("save remux start history: %w", err)
	}
	return nil
}

func newRemuxJob(
	hash, sourceCategory, sourceDir, mediaRoot, targetDir, remuxTag string,
	requiredBytes, requiredInodes uint64,
	plan *domain.AnimeEnrichmentPlan,
	built *remuxBuildPlan,
) *remuxJob {
	job := &remuxJob{
		hash:             hash,
		title:            plan.Title,
		seasonCode:       plan.SeasonCode,
		sourceCategory:   sourceCategory,
		sourceDir:        sourceDir,
		mediaRoot:        mediaRoot,
		targetDir:        targetDir,
		remuxTag:         remuxTag,
		requiredBytes:    requiredBytes,
		requiredInodes:   requiredInodes,
		episodes:         append([]remuxPlannedEpisode(nil), built.episodes...),
		fontFiles:        append([]string(nil), plan.FontFiles...),
		extras:           append([]remuxAssetPlan(nil), built.extras...),
		supersededScopes: append([]domain.HistoryScope(nil), built.supersededScopes...),
		replaceHistory:   plan.ReplaceHistory,
	}
	if built.poster != nil {
		if built.poster.SkipCopy {
			job.skippedPosterPath = built.poster.targetAbs
		} else {
			posterCopy := *built.poster
			job.poster = &posterCopy
		}
	}
	return job
}
