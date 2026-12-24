package animeprocessing

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	opKindFont            = "font"
	mkvExtension          = ".mkv"
	remuxDirPerms         = 0o750
	remuxFilePerms        = 0o640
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
	sourceRel string
	sourceAbs string
	targetAbs string
}

type remuxBuildPlan struct {
	episodes    []remuxPlannedEpisode
	poster      *remuxAssetPlan
	extras      []remuxAssetPlan
	ops         []domain.AnimePlannedFileOp
	reusedCount int
	buildCount  int
}

type remuxJob struct {
	hash           string
	title          string
	seasonCode     string
	sourceCategory string
	sourceDir      string
	mediaRoot      string
	targetDir      string
	remuxTag       string
	episodes       []remuxPlannedEpisode
	fontFiles      []string
	poster         *remuxAssetPlan
	extras         []remuxAssetPlan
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
		if s.isActive(hash) {
			return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
		}
		if err := s.validateRemuxDependencies(); err != nil {
			return domain.AnimeProcessResult{}, err
		}
		staged, stageErr := s.history.GetRemuxFinalization(ctx, hash)
		if stageErr != nil {
			return domain.AnimeProcessResult{}, fmt.Errorf("check existing remux finalization: %w", stageErr)
		}
		if staged != nil {
			return domain.AnimeProcessResult{}, fmt.Errorf("%w: anime %s has prepared finalization", domain.ErrHistoryRemuxStageConflict, hash)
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
		if err := s.checkMKVMergeAvailable(); err != nil {
			return domain.AnimeProcessResult{}, err
		}
	}

	s.evaluateRemuxReuse(ctx, hash, &builtPlan)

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
	}

	if dryRun {
		result.State = domain.AnimeProcessStateDryRun
		return result, nil
	}

	if err := s.checkRemuxDiskSpace(ctx, dl.SavePath, targetDir, plan, &builtPlan); err != nil {
		return domain.AnimeProcessResult{}, err
	}

	jobCtx, cancel, ok := s.tryAcquireActive(hash)
	if !ok {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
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

	job := newRemuxJob(hash, dl.Category, dl.SavePath, mediaRoot, targetDir, s.opts.RemuxTag, plan, &builtPlan)
	s.wg.Add(1)
	go s.runRemuxJob(jobCtx, cancel, release, job)

	result.State = domain.AnimeProcessStateStarted
	return result, nil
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
	targetDir, err = buildRemuxTargetDir(catSavePath, plan.Title, plan.SeasonCode)
	if err != nil {
		return "", "", err
	}
	if err := validateDistinctTargetDir(sourceDir, targetDir); err != nil {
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
) error {
	reqBytes, reqInodes := computeRemuxSpaceRequirement(sourceDir, built.episodes, plan.FontFiles, built.poster, built.extras)
	if err := s.disk.CheckTargetSpace(ctx, targetDir, reqBytes, reqInodes); err != nil {
		return err
	}
	return nil
}

func (s *Service) evaluateRemuxReuse(ctx context.Context, hash string, built *remuxBuildPlan) {
	if s.history == nil || s.checker == nil {
		return
	}
	checkpoint, err := s.history.GetIncompleteRemux(ctx, hash)
	if err != nil {
		s.log.WarnContext(ctx, "failed to load incomplete remux checkpoint; rebuilding all episodes", "hash", hash, "error", err)
		return
	}
	if checkpoint == nil || len(checkpoint.CompletedEpisodes) == 0 {
		return
	}

	completedByEp := make(map[int]domain.AnimeCompletedEpisodeRecord, len(checkpoint.CompletedEpisodes))
	for i := range checkpoint.CompletedEpisodes {
		rec := checkpoint.CompletedEpisodes[i]
		completedByEp[rec.EpisodeNumber] = rec
	}

	reusableTargets := make(map[string]bool, len(built.episodes))
	reusedCount := 0
	buildCount := 0
	for i := range built.episodes {
		ep := &built.episodes[i]
		prev, ok := completedByEp[ep.Plan.EpisodeNumber]
		if ok && s.isRemuxEpisodeReusable(ctx, ep, &prev) {
			ep.ReuseReady = true
			reusableTargets[ep.TargetFilePath] = true
			reusedCount++
		} else {
			ep.ReuseReady = false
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
	if filepath.Clean(prev.TargetFilePath) != filepath.Clean(ep.TargetFilePath) {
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
		targetName, err := remuxEpisodeTargetName(ep)
		if err != nil {
			return remuxBuildPlan{}, err
		}
		targetFilePath := filepath.Join(targetDir, targetName)
		epCopy := *ep
		epCopy.Tracks = append([]domain.AnimeEpisodeTrackPlan(nil), ep.Tracks...)
		if strings.TrimSpace(epCopy.BuildFingerprint) == "" {
			audioPaths, subPaths := splitTrackPaths(epCopy.Tracks)
			epCopy.BuildFingerprint = buildEpisodeFingerprint(targetName, epCopy.VideoSourcePath, audioPaths, subPaths, plan.FontFiles)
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
		baseName := sanitizePathComponent(path.Base(extraSrc))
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

func splitTrackPaths(tracks []domain.AnimeEpisodeTrackPlan) (audioPaths, subPaths []string) {
	for i := range tracks {
		switch tracks[i].Kind {
		case domain.AnimeTrackKindAudio:
			audioPaths = append(audioPaths, tracks[i].SourcePath)
		case domain.AnimeTrackKindSubtitles:
			subPaths = append(subPaths, tracks[i].SourcePath)
		}
	}
	return audioPaths, subPaths
}

func buildEpisodeFingerprint(targetName, videoPath string, audioPaths, subtitlePaths, fontPaths []string) string {
	sortedFonts := append([]string(nil), fontPaths...)
	sort.Strings(sortedFonts)

	h := sha256.New()
	writeFingerprintString(h, targetName)
	writeFingerprintString(h, videoPath)
	writeFingerprintSlice(h, audioPaths)
	writeFingerprintSlice(h, subtitlePaths)
	writeFingerprintSlice(h, sortedFonts)
	return hex.EncodeToString(h.Sum(nil))
}

func writeFingerprintString(h interface{ Write([]byte) (int, error) }, s string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s))) //nolint:gosec // длина пути/имени не превышает uint32
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(s))
}

func writeFingerprintSlice(h interface{ Write([]byte) (int, error) }, items []string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(items))) //nolint:gosec // количество дорожек/шрифтов не превышает uint32
	_, _ = h.Write(lenBuf[:])
	for _, item := range items {
		writeFingerprintString(h, item)
	}
}

func remuxEpisodeTargetName(ep *domain.AnimeEpisodePlan) (string, error) {
	name := strings.TrimSpace(ep.RemuxTargetName)
	if name == "" && strings.TrimSpace(ep.BaseTargetName) != "" {
		name = strings.TrimSpace(ep.BaseTargetName) + mkvExtension
	}
	if name == "" {
		return "", fmt.Errorf("episode %d remux target filename is required", ep.EpisodeNumber)
	}
	clean := sanitizePathComponent(filepath.Base(name))
	if clean == "" {
		return "", fmt.Errorf("episode %d remux target filename %q is invalid", ep.EpisodeNumber, name)
	}
	if !strings.EqualFold(filepath.Ext(clean), mkvExtension) {
		clean += mkvExtension
	}
	return clean, nil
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
	if poster != nil {
		assetsBytes += statSourceFileSize(poster.sourceAbs)
		requiredInodes++
	}
	for i := range extras {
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
	plan *domain.AnimeEnrichmentPlan,
	built *remuxBuildPlan,
) *remuxJob {
	job := &remuxJob{
		hash:           hash,
		title:          plan.Title,
		seasonCode:     plan.SeasonCode,
		sourceCategory: sourceCategory,
		sourceDir:      sourceDir,
		mediaRoot:      mediaRoot,
		targetDir:      targetDir,
		remuxTag:       remuxTag,
		episodes:       append([]remuxPlannedEpisode(nil), built.episodes...),
		fontFiles:      append([]string(nil), plan.FontFiles...),
		extras:         append([]remuxAssetPlan(nil), built.extras...),
	}
	if built.poster != nil {
		posterCopy := *built.poster
		job.poster = &posterCopy
	}
	return job
}

func (s *Service) runRemuxJob(ctx context.Context, cancel context.CancelFunc, release func(), job *remuxJob) {
	defer s.wg.Done()
	defer cancel()
	if release != nil {
		defer release()
	}
	defer s.releaseActive(job.hash)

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
	if job.poster != nil || len(job.extras) > 0 {
		if err := os.MkdirAll(job.targetDir, remuxDirPerms); err != nil {
			return nil, fmt.Errorf("create remux target directory %q: %w", job.targetDir, err)
		}
	}

	if job.poster != nil {
		if err := copyFileAtomic(ctx, job.poster.sourceAbs, job.poster.targetAbs); err != nil {
			return nil, fmt.Errorf("copy remux poster %q: %w", job.poster.sourceRel, err)
		}
		art := domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: job.hash,
			Kind:        domain.ArtifactRemuxPoster,
			FilePath:    job.poster.targetAbs,
			SourcePath:  job.poster.sourceRel,
		}
		if err := s.history.UpsertExternalArtifact(ctx, art); err != nil {
			return nil, fmt.Errorf("save remux poster artifact: %w", err)
		}
		artifacts = append(artifacts, art)
	}

	if len(job.extras) > 0 {
		extrasDir := filepath.Join(job.targetDir, extrasDirName)
		if err := os.MkdirAll(extrasDir, remuxDirPerms); err != nil {
			return nil, fmt.Errorf("create remux extras directory %q: %w", extrasDir, err)
		}
		for i := range job.extras {
			extra := &job.extras[i]
			if err := copyFileAtomic(ctx, extra.sourceAbs, extra.targetAbs); err != nil {
				return nil, fmt.Errorf("copy remux extra %q: %w", extra.sourceRel, err)
			}
			art := domain.ExternalArtifact{
				ContentType: domain.CategoryAnime,
				TorrentHash: job.hash,
				Kind:        domain.ArtifactRemuxExtra,
				FilePath:    extra.targetAbs,
				SourcePath:  extra.sourceRel,
			}
			if err := s.history.UpsertExternalArtifact(ctx, art); err != nil {
				return nil, fmt.Errorf("save remux extra artifact: %w", err)
			}
			artifacts = append(artifacts, art)
		}
	}

	return artifacts, nil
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
		ID:          domain.RemuxFinalizationID(newUUIDv7()),
		TorrentHash: job.hash,
		Tag:         job.remuxTag,
		Fact:        fact,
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
	if job.poster != nil {
		steps = append(steps, fmt.Sprintf("copied poster %s", job.poster.targetAbs))
	}
	for i := range job.extras {
		steps = append(steps, fmt.Sprintf("copied extra %s", job.extras[i].targetAbs))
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
			HasPoster:       job.poster != nil,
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

	if warn != "" {
		s.log.WarnContext(statusCtx, "remux published with qbittorrent tag warning",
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
	_, cancel, ok := s.tryAcquireActive(hash)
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

	tmpFile, err := os.CreateTemp(dstDir, filepath.Base(dstPath)+".*.tmp")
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
	if err := os.Chmod(tmpPath, remuxFilePerms); err != nil {
		return fmt.Errorf("chmod temporary file %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("rename temporary file %q to %q: %w", tmpPath, dstPath, err)
	}

	cleanupTmp = false
	return nil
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
