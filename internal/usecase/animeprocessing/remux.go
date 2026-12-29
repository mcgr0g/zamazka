package animeprocessing

import (
	"context"
	"crypto/rand"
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

type remuxOwnershipContext struct {
	ownEpKeys      map[string]struct{}
	ownPosterByKey map[string]domain.ExternalArtifact
	ownExtraByKey  map[string]domain.ExternalArtifact
	ownRemuxArts   []domain.ExternalArtifact
	foreignByKey   map[string]string
}

func (s *Service) prepareRemuxOwnershipAndAssets(
	ctx context.Context,
	hash, oldHash, targetDir string,
	checkpoint *domain.AnimeRemuxCheckpoint,
	built *remuxBuildPlan,
) ([]string, error) {
	ownCtx, err := s.loadRemuxOwnershipContext(ctx, hash, oldHash, checkpoint)
	if err != nil {
		return nil, err
	}
	if epErr := s.checkEpisodeTargetConflicts(hash, built, ownCtx.ownEpKeys, ownCtx.foreignByKey); epErr != nil {
		return nil, epErr
	}
	if extraErr := s.evaluateAndCheckExtras(hash, built, ownCtx.ownExtraByKey, ownCtx.foreignByKey); extraErr != nil {
		return nil, extraErr
	}
	posterWarning, err := s.evaluateAndCheckPoster(hash, targetDir, built, ownCtx.ownPosterByKey, ownCtx.foreignByKey)
	if err != nil {
		return nil, err
	}

	supersededNames, supersededScopes := s.collectSupersededRemuxArtifacts(
		hash, ownCtx.ownRemuxArts, ownCtx.foreignByKey, buildRemuxKeepKeys(built),
	)
	built.supersededScopes = supersededScopes

	var warnings []string
	if posterWarning != "" {
		warnings = append(warnings, posterWarning)
	}
	if warn := formatSupersededArtifactsWarning(supersededNames); warn != "" {
		warnings = append(warnings, warn)
	}
	return warnings, nil
}

func (s *Service) loadRemuxOwnershipContext(
	ctx context.Context,
	hash, oldHash string,
	checkpoint *domain.AnimeRemuxCheckpoint,
) (remuxOwnershipContext, error) {
	res := remuxOwnershipContext{
		ownEpKeys:      make(map[string]struct{}),
		ownPosterByKey: make(map[string]domain.ExternalArtifact),
		ownExtraByKey:  make(map[string]domain.ExternalArtifact),
		foreignByKey:   make(map[string]string),
	}
	if checkpoint != nil {
		for i := range checkpoint.CompletedEpisodes {
			p := strings.TrimSpace(checkpoint.CompletedEpisodes[i].TargetFilePath)
			if p != "" {
				res.ownEpKeys[normalizeTargetPathKey(p)] = struct{}{}
			}
		}
	}
	if s.history == nil {
		return res, nil
	}

	ownArts, err := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, hash)
	if err != nil {
		return res, fmt.Errorf("list own external artifacts: %w", err)
	}
	addOwnedRemuxArtifacts(&res, ownArts, true)

	trimmedOld := strings.TrimSpace(oldHash)
	if trimmedOld != "" && !strings.EqualFold(trimmedOld, hash) {
		oldArts, oldErr := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, trimmedOld)
		if oldErr != nil {
			return res, fmt.Errorf("list old external artifacts: %w", oldErr)
		}
		addOwnedRemuxArtifacts(&res, oldArts, false)
	}

	rawOwners, err := s.history.ListAnimeTargetPathOwners(ctx, hash)
	if err != nil {
		return res, fmt.Errorf("list anime target path owners: %w", err)
	}
	for rawPath, ownerHash := range rawOwners {
		if ownerHash == "" || ownerHash == hash {
			continue
		}
		if trimmedOld != "" && strings.EqualFold(ownerHash, trimmedOld) {
			continue
		}
		res.foreignByKey[normalizeTargetPathKey(rawPath)] = ownerHash
	}
	return res, nil
}

func addOwnedRemuxArtifacts(res *remuxOwnershipContext, arts []domain.ExternalArtifact, overwrite bool) {
	for i := range arts {
		art := arts[i]
		key := normalizeTargetPathKey(art.FilePath)
		switch art.Kind {
		case domain.ArtifactRemuxEpisode:
			res.ownEpKeys[key] = struct{}{}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		case domain.ArtifactRemuxPoster:
			if overwrite {
				res.ownPosterByKey[key] = art
			} else if _, exists := res.ownPosterByKey[key]; !exists {
				res.ownPosterByKey[key] = art
			}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		case domain.ArtifactRemuxExtra:
			if overwrite {
				res.ownExtraByKey[key] = art
			} else if _, exists := res.ownExtraByKey[key]; !exists {
				res.ownExtraByKey[key] = art
			}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		}
	}
}

func (s *Service) checkEpisodeTargetConflicts(
	hash string,
	built *remuxBuildPlan,
	ownEpKeys map[string]struct{},
	foreignByKey map[string]string,
) error {
	for i := range built.episodes {
		ep := &built.episodes[i]
		key := normalizeTargetPathKey(ep.TargetFilePath)
		if owner := s.reservedOwner(ep.TargetFilePath, hash); owner != "" {
			return fmt.Errorf("%w: episode target %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, ep.TargetFilePath, owner)
		}
		if owner := foreignByKey[key]; owner != "" {
			return fmt.Errorf("%w: episode target %q belongs to download %s", domain.ErrAnimeProcTargetPathConflict, ep.TargetFilePath, owner)
		}
		if ep.ReuseReady {
			continue
		}
		_, owned := ownEpKeys[key]
		if err := ensurePathFreeOrOwned(ep.TargetFilePath, owned, "episode"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) evaluateAndCheckExtras(
	hash string,
	built *remuxBuildPlan,
	ownExtraByKey map[string]domain.ExternalArtifact,
	foreignByKey map[string]string,
) error {
	reusableExtras := make(map[string]bool)
	for i := range built.extras {
		extra := &built.extras[i]
		key := normalizeTargetPathKey(extra.targetAbs)
		if owner := s.reservedOwner(extra.targetAbs, hash); owner != "" {
			return fmt.Errorf("%w: extra target %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, extra.targetAbs, owner)
		}
		if owner := foreignByKey[key]; owner != "" {
			return fmt.Errorf("%w: extra target %q belongs to download %s", domain.ErrAnimeProcTargetPathConflict, extra.targetAbs, owner)
		}
		ownArt, owned := ownExtraByKey[key]
		if owned && isRemuxAssetReusable(extra, &ownArt) {
			extra.ReuseReady = true
			reusableExtras[key] = true
			continue
		}
		if err := ensurePathFreeOrOwned(extra.targetAbs, owned, "extra"); err != nil {
			return err
		}
	}

	if len(reusableExtras) > 0 {
		for i := range built.ops {
			op := &built.ops[i]
			if op.Kind == opKindExtra && reusableExtras[normalizeTargetPathKey(op.TargetPath)] {
				op.ReuseReady = true
			}
		}
	}
	return nil
}

func (s *Service) evaluateAndCheckPoster(
	hash, targetDir string,
	built *remuxBuildPlan,
	ownPosterByKey map[string]domain.ExternalArtifact,
	foreignByKey map[string]string,
) (string, error) {
	if built.poster == nil {
		return "", nil
	}
	poster := built.poster
	key := normalizeTargetPathKey(poster.targetAbs)

	if s.reservedPosterInDir(targetDir, hash) != "" || findForeignPosterOwner(poster.targetAbs, targetDir, foreignByKey) != "" {
		return markSharedPosterSkipped(poster, &built.ops), nil
	}

	if ownArt, owned := ownPosterByKey[key]; owned {
		if isRemuxAssetReusable(poster, &ownArt) {
			poster.ReuseReady = true
			markOpReuseReady(built.ops, opKindPoster, poster.targetAbs)
		}
		return "", nil
	}

	existsOnDisk, err := posterExistsOnDisk(poster.targetAbs, targetDir, ownPosterByKey)
	if err != nil {
		return "", err
	}
	if existsOnDisk {
		return markSharedPosterSkipped(poster, &built.ops), nil
	}
	return "", nil
}

func markSharedPosterSkipped(poster *remuxAssetPlan, ops *[]domain.AnimePlannedFileOp) string {
	poster.SkipCopy = true
	poster.ReuseReady = false
	poster.SharedNotice = fmt.Sprintf(
		"Постер сезона %q уже существует или занят другой загрузкой — копирование постера пропущено.",
		poster.targetAbs,
	)
	removeOpKind(ops, opKindPoster)
	return poster.SharedNotice
}

func markOpReuseReady(ops []domain.AnimePlannedFileOp, kind, targetPath string) {
	targetKey := normalizeTargetPathKey(targetPath)
	for i := range ops {
		if ops[i].Kind == kind && normalizeTargetPathKey(ops[i].TargetPath) == targetKey {
			ops[i].ReuseReady = true
		}
	}
}

func removeOpKind(ops *[]domain.AnimePlannedFileOp, kind string) {
	filtered := (*ops)[:0]
	for i := range *ops {
		if (*ops)[i].Kind != kind {
			filtered = append(filtered, (*ops)[i])
		}
	}
	*ops = filtered
}

func ensurePathFreeOrOwned(targetPath string, owned bool, label string) error {
	_, err := os.Lstat(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect %s target %q: %w", label, targetPath, err)
	}
	if owned {
		return nil
	}
	return fmt.Errorf("%w: %s target %q already exists and does not belong to current download", domain.ErrAnimeProcTargetPathConflict, label, targetPath)
}

func isRemuxAssetReusable(asset *remuxAssetPlan, ownArt *domain.ExternalArtifact) bool {
	if asset == nil || ownArt == nil {
		return false
	}
	if normalizeSlashPath(ownArt.SourcePath) != normalizeSlashPath(asset.sourceRel) {
		return false
	}
	srcInfo, err := os.Stat(asset.sourceAbs)
	if err != nil || !srcInfo.Mode().IsRegular() {
		return false
	}
	dstInfo, err := os.Lstat(asset.targetAbs)
	if err != nil || dstInfo.Mode()&os.ModeSymlink != 0 || !dstInfo.Mode().IsRegular() {
		return false
	}
	if dstInfo.Size() != srcInfo.Size() {
		return false
	}
	return matchesRecordedAssetIdentity(ownArt.Identity, dstInfo)
}

func matchesRecordedAssetIdentity(recorded domain.FileIdentity, dstInfo os.FileInfo) bool {
	if recorded.IsZero() {
		return true
	}
	if recorded.HasNodeIdentity() {
		return recorded.Matches(fileIdentityFromInfo(dstInfo))
	}
	if recorded.Size > 0 && recorded.Size != dstInfo.Size() {
		return false
	}
	if recorded.ModTimeUnixNano != 0 && recorded.ModTimeUnixNano != dstInfo.ModTime().UnixNano() {
		return false
	}
	return true
}

func isSeasonPosterFileName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp":
	default:
		return false
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	return strings.EqualFold(stem, "poster")
}

func findForeignPosterOwner(posterPath, targetDir string, foreignByKey map[string]string) string {
	if owner := foreignByKey[normalizeTargetPathKey(posterPath)]; owner != "" {
		return owner
	}
	dirKey := normalizeTargetPathKey(targetDir)
	for pathKey, owner := range foreignByKey {
		if filepath.Dir(pathKey) == dirKey && isSeasonPosterFileName(filepath.Base(pathKey)) {
			return owner
		}
	}
	return ""
}

func posterExistsOnDisk(posterPath, targetDir string, ownPosterByKey map[string]domain.ExternalArtifact) (bool, error) {
	if _, err := os.Lstat(posterPath); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect poster target %q: %w", posterPath, err)
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read target directory %q for poster check: %w", targetDir, err)
	}
	for _, entry := range entries {
		if !isSeasonPosterFileName(entry.Name()) {
			continue
		}
		candidateKey := normalizeTargetPathKey(filepath.Join(targetDir, entry.Name()))
		if _, owned := ownPosterByKey[candidateKey]; !owned {
			return true, nil
		}
	}
	return false, nil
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

type supersededCandidate struct {
	kind     domain.ExternalArtifactKind
	path     string
	identity domain.FileIdentity
}

func buildRemuxKeepKeys(built *remuxBuildPlan) map[string]struct{} {
	keep := make(map[string]struct{}, len(built.episodes)+len(built.extras)+1)
	for i := range built.episodes {
		keep[normalizeTargetPathKey(built.episodes[i].TargetFilePath)] = struct{}{}
	}
	if built.poster != nil && !built.poster.SkipCopy {
		keep[normalizeTargetPathKey(built.poster.targetAbs)] = struct{}{}
	}
	for i := range built.extras {
		keep[normalizeTargetPathKey(built.extras[i].targetAbs)] = struct{}{}
	}
	return keep
}

func (s *Service) collectSupersededRemuxArtifacts(
	hash string,
	ownRemuxArts []domain.ExternalArtifact,
	foreignByKey map[string]string,
	keepKeys map[string]struct{},
) (supersededNames []string, scopes []domain.HistoryScope) {
	candidates := collectRemuxArtifactCandidates(ownRemuxArts)
	if len(candidates) == 0 {
		return nil, nil
	}

	keys := make([]string, 0, len(candidates))
	for k := range candidates {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	scopesByRoot := make(map[string]*domain.HistoryScope)
	privateDirsByRoot := make(map[string]map[string]struct{})
	for _, key := range keys {
		cand := candidates[key]
		if !s.isSupersededRemuxCandidate(hash, key, &cand, foreignByKey, keepKeys) {
			continue
		}

		root, seasonDir, hasExtras, ok := inferRemuxScopeRoot(cand.path, cand.kind)
		if !ok {
			continue
		}
		scope := scopesByRoot[root]
		if scope == nil {
			scope = &domain.HistoryScope{
				Root:      root,
				MediaRoot: root,
			}
			scopesByRoot[root] = scope
			privateDirsByRoot[root] = make(map[string]struct{})
		}
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path:     cand.path,
			Kind:     cand.kind,
			Identity: cand.identity,
		})
		for _, dir := range collectRemuxPrivateDirs(root, seasonDir, hasExtras) {
			privateDirsByRoot[root][dir] = struct{}{}
		}
		supersededNames = append(supersededNames, filepath.Base(cand.path))
	}

	return finalizeSupersededScopes(scopesByRoot, privateDirsByRoot, supersededNames)
}

func (s *Service) isSupersededRemuxCandidate(
	hash, key string,
	cand *supersededCandidate,
	foreignByKey map[string]string,
	keepKeys map[string]struct{},
) bool {
	if _, kept := keepKeys[key]; kept {
		return false
	}
	if !cand.identity.IsComplete() {
		return false
	}
	if foreignByKey[key] != "" || s.reservedOwner(cand.path, hash) != "" {
		return false
	}
	_, err := os.Lstat(cand.path)
	return !errors.Is(err, os.ErrNotExist)
}

func finalizeSupersededScopes(
	scopesByRoot map[string]*domain.HistoryScope,
	privateDirsByRoot map[string]map[string]struct{},
	supersededNames []string,
) ([]string, []domain.HistoryScope) {
	if len(scopesByRoot) == 0 {
		return nil, nil
	}
	roots := make([]string, 0, len(scopesByRoot))
	for root := range scopesByRoot {
		roots = append(roots, root)
	}
	sort.Strings(roots)

	scopes := make([]domain.HistoryScope, 0, len(roots))
	for _, root := range roots {
		scope := scopesByRoot[root]
		dirs := make([]string, 0, len(privateDirsByRoot[root]))
		for dir := range privateDirsByRoot[root] {
			dirs = append(dirs, dir)
		}
		sort.Strings(dirs)
		scope.PrivateDirs = dirs
		scopes = append(scopes, *scope)
	}
	return supersededNames, scopes
}

func collectRemuxArtifactCandidates(
	ownRemuxArts []domain.ExternalArtifact,
) map[string]supersededCandidate {
	out := make(map[string]supersededCandidate)
	addOwnRemuxArtifactCandidates(out, ownRemuxArts)
	return out
}

func addOwnRemuxArtifactCandidates(out map[string]supersededCandidate, ownRemuxArts []domain.ExternalArtifact) {
	for i := range ownRemuxArts {
		art := &ownRemuxArts[i]
		if !isRemuxArtifactKind(art.Kind) || !art.Identity.IsComplete() {
			continue
		}
		clean := filepath.Clean(strings.TrimSpace(art.FilePath))
		if clean == "" || clean == "." {
			continue
		}
		out[normalizeTargetPathKey(clean)] = supersededCandidate{
			kind:     art.Kind,
			path:     clean,
			identity: art.Identity,
		}
	}
}

func isRemuxArtifactKind(kind domain.ExternalArtifactKind) bool {
	return kind == domain.ArtifactRemuxEpisode || kind == domain.ArtifactRemuxPoster || kind == domain.ArtifactRemuxExtra
}

func inferRemuxScopeRoot(filePath string, kind domain.ExternalArtifactKind) (root, seasonDir string, hasExtras, ok bool) {
	cleanPath := filepath.Clean(filePath)
	if kind == domain.ArtifactRemuxExtra {
		extrasDir := filepath.Dir(cleanPath)
		seasonDir = filepath.Dir(extrasDir)
		hasExtras = true
	} else {
		seasonDir = filepath.Dir(cleanPath)
	}
	titleDir := filepath.Dir(seasonDir)
	root = filepath.Dir(titleDir)
	if root == "" || root == "." || titleDir == root || seasonDir == titleDir {
		return "", "", false, false
	}
	return root, seasonDir, hasExtras, true
}

func formatSupersededArtifactsWarning(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf(
		"Прежние файлы прошлой незавершённой переупаковки (%s) не входят в текущий план и будут удалены после успешного завершения новой обработки.",
		strings.Join(names, ", "),
	)
}

func (s *Service) cleanupSupersededScopes(ctx context.Context, hash string, scopes []domain.HistoryScope) string {
	if len(scopes) == 0 || s.cleaner == nil {
		return ""
	}
	var errs []string
	for i := range scopes {
		if _, err := s.cleaner.Cleanup(ctx, &scopes[i]); err != nil {
			s.log.WarnContext(ctx, "failed to clean superseded remux artifacts", "hash", hash, "root", scopes[i].Root, "error", err)
			errs = append(errs, err.Error())
		}
	}
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("warning: failed to clean superseded remux artifacts: %s", strings.Join(errs, "; "))
}

func joinNonEmptyWarnings(parts ...string) string {
	var nonEmpty []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, "; ")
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
