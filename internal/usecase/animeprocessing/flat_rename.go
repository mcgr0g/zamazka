package animeprocessing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	opKindEpisode = "episode"
	opKindTrack   = "track"
	opKindPoster  = "poster"
	opKindExtra   = "extra"
	opKindIgnore  = "ignore"

	defaultPosterExt = ".jpg"
	ignoreDirPerms   = 0o750
	ignoreFilePerms  = 0o600
	qbitMovingState  = "moving"
	parentDirSegment = ".."
)

func (s *Service) executeFlatRename(ctx context.Context, dl *TorrentDownload, req *domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	if !req.DryRun && s.opts.EnrichedCategory == "" {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcTargetCategoryNotSet
	}
	if !req.DryRun && s.history == nil {
		return domain.AnimeProcessResult{}, errors.New("history store is required")
	}

	finalSavePath, err := s.resolveFlatFinalSavePath(ctx, dl)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	commonRoot, ops, ignorePaths, err := buildFlatRenameOperations(&req.Plan, finalSavePath)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	targetDisplayPath := filepath.Join(finalSavePath, filepath.FromSlash(commonRoot))
	result := domain.AnimeProcessResult{
		TorrentHash:        strings.TrimSpace(req.Plan.TorrentHash),
		Title:              req.Plan.Title,
		SeasonCode:         req.Plan.SeasonCode,
		Strategy:           domain.StrategyFlatRename,
		DryRun:             req.DryRun,
		SourcePath:         dl.SavePath,
		TargetPath:         targetDisplayPath,
		TargetCategory:     s.opts.EnrichedCategory,
		BuildEpisodesCount: len(req.Plan.Episodes),
		Operations:         ops,
	}

	if req.DryRun {
		result.State = domain.AnimeProcessStateDryRun
		return result, nil
	}

	hash := result.TorrentHash
	if err := s.applyFlatRenameChanges(ctx, hash, dl, finalSavePath, ops, ignorePaths); err != nil {
		return domain.AnimeProcessResult{}, err
	}

	if err := s.saveFlatRenameHistory(ctx, hash, finalSavePath, &req.Plan, ignorePaths); err != nil {
		return domain.AnimeProcessResult{}, err
	}

	result.State = domain.AnimeProcessStateCompleted
	return result, nil
}

func (s *Service) resolveFlatFinalSavePath(ctx context.Context, dl *TorrentDownload) (string, error) {
	finalSavePath := filepath.Clean(dl.SavePath)
	if s.opts.EnrichedCategory == "" {
		return finalSavePath, nil
	}

	catSavePath, err := s.torrents.GetCategorySavePath(ctx, s.opts.EnrichedCategory)
	if err != nil {
		if errors.Is(err, domain.ErrAnimeProcTargetCategoryNotSet) {
			return finalSavePath, nil
		}
		return "", err
	}
	if dl.AutoTMM && strings.TrimSpace(catSavePath) != "" {
		return filepath.Clean(strings.TrimSpace(catSavePath)), nil
	}
	return finalSavePath, nil
}

func (s *Service) applyFlatRenameChanges(
	ctx context.Context,
	hash string,
	dl *TorrentDownload,
	finalSavePath string,
	ops []domain.AnimePlannedFileOp,
	ignorePaths []string,
) error {
	for i := range ops {
		op := &ops[i]
		if op.Kind == opKindIgnore || op.SourcePath == op.TargetPath {
			continue
		}
		if err := s.torrents.RenameFile(ctx, hash, op.SourcePath, op.TargetPath); err != nil {
			return fmt.Errorf("rename torrent file %q to %q: %w", op.SourcePath, op.TargetPath, err)
		}
	}

	if err := s.torrents.SetCategory(ctx, hash, s.opts.EnrichedCategory); err != nil {
		return fmt.Errorf("set category %q: %w", s.opts.EnrichedCategory, err)
	}

	if dl.AutoTMM && !pathsEqual(finalSavePath, dl.SavePath) {
		if err := s.waitForTorrentMove(ctx, hash, dl.SavePath, finalSavePath); err != nil {
			return err
		}
	}

	for _, ignorePath := range ignorePaths {
		if err := os.MkdirAll(filepath.Dir(ignorePath), ignoreDirPerms); err != nil {
			return fmt.Errorf("create directory for ignore file %q: %w", ignorePath, err)
		}
		if err := os.WriteFile(ignorePath, nil, ignoreFilePerms); err != nil {
			return fmt.Errorf("write ignore file %q: %w", ignorePath, err)
		}
	}

	return nil
}

func (s *Service) waitForTorrentMove(ctx context.Context, hash, sourceSavePath, finalSavePath string) error {
	waitCtx := ctx
	var cancel context.CancelFunc
	if s.moveWaitTimeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, s.moveWaitTimeout)
		defer cancel()
	}

	pollInterval := s.movePollInterval
	if pollInterval <= 0 {
		pollInterval = defaultMovePollInterval
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		cur, err := s.torrents.GetDownload(waitCtx, hash)
		if err != nil {
			return fmt.Errorf("poll download move status: %w", err)
		}
		if !strings.EqualFold(strings.TrimSpace(cur.State), qbitMovingState) && pathsEqual(cur.SavePath, finalSavePath) {
			return nil
		}

		select {
		case <-waitCtx.Done():
			return fmt.Errorf("wait for qbittorrent move from %q to %q: %w", sourceSavePath, finalSavePath, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (s *Service) saveFlatRenameHistory(
	ctx context.Context,
	hash, finalSavePath string,
	plan *domain.AnimeEnrichmentPlan,
	ignorePaths []string,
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
		Strategy:         string(domain.StrategyFlatRename),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusCompleted),
		ProcessingError:  "",
		Applied:          true,
		Orphaned:         false,
		SavePath:         finalSavePath,
		TargetPath:       "",
		VoiceGroups:      append([]string(nil), plan.SelectedVoiceGroups...),
		SubtitleGroups:   append([]string(nil), plan.SelectedSubtitleGroups...),
		CustomPattern:    plan.MatchedPattern,
		PlanJSON:         string(planBytes),
	}

	if err := s.history.SaveAnime(ctx, record); err != nil {
		return fmt.Errorf("save flat rename history: %w", err)
	}
	if err := s.history.DeleteRemuxEpisodes(ctx, hash); err != nil {
		return fmt.Errorf("clear stale remux episodes: %w", err)
	}

	artifacts := make([]domain.ExternalArtifact, 0, len(ignorePaths))
	for _, ignorePath := range ignorePaths {
		artifacts = append(artifacts, domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: hash,
			Kind:        domain.ArtifactIgnoreFile,
			FilePath:    ignorePath,
		})
	}
	if err := s.history.ReplaceExternalArtifacts(ctx, domain.CategoryAnime, hash, artifacts); err != nil {
		return fmt.Errorf("replace external artifacts: %w", err)
	}

	s.log.InfoContext(ctx, "flat rename completed", "hash", hash, "target_path", finalSavePath, "operations", len(plan.Episodes))
	return nil
}

func buildFlatRenameOperations(plan *domain.AnimeEnrichmentPlan, finalSavePath string) (commonRoot string, ops []domain.AnimePlannedFileOp, ignorePaths []string, err error) {
	commonRoot = computeCommonRoot(collectAllPlanPaths(plan))
	usedTargets := make(map[string]struct{})

	ops = make([]domain.AnimePlannedFileOp, 0, len(plan.Episodes)+len(plan.ExtraFiles)+1)

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		src := normalizeSlashPath(ep.VideoSourcePath)
		targetName := strings.TrimSpace(ep.FlatVideoTarget)
		if targetName == "" && strings.TrimSpace(ep.BaseTargetName) != "" {
			targetName = strings.TrimSpace(ep.BaseTargetName) + normalizedSourceExt(src)
		}
		if targetName == "" {
			return "", nil, nil, fmt.Errorf("episode %d target filename is required", ep.EpisodeNumber)
		}
		targetRel := uniqueTargetRelPath(commonRoot, targetName, usedTargets)
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       opKindEpisode,
			SourcePath: src,
			TargetPath: targetRel,
		})
	}

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		for j := range ep.Tracks {
			tr := &ep.Tracks[j]
			src := normalizeSlashPath(tr.SourcePath)
			if src == "" {
				return "", nil, nil, fmt.Errorf("episode %d track source path is required", ep.EpisodeNumber)
			}
			targetName := strings.TrimSpace(tr.FlatTargetName)
			if targetName == "" {
				return "", nil, nil, fmt.Errorf("episode %d track %q flat target name is required", ep.EpisodeNumber, src)
			}
			targetRel := uniqueTargetRelPath(commonRoot, targetName, usedTargets)
			ops = append(ops, domain.AnimePlannedFileOp{
				Kind:       opKindTrack,
				SourcePath: src,
				TargetPath: targetRel,
				Language:   tr.Language,
				Group:      tr.Group,
			})
		}
	}

	if posterSrc := normalizeSlashPath(plan.PosterFile); posterSrc != "" {
		ext := normalizedSourceExt(posterSrc)
		if ext == "" {
			ext = defaultPosterExt
		}
		targetRel := uniqueTargetRelPath(commonRoot, "poster"+ext, usedTargets)
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       opKindPoster,
			SourcePath: posterSrc,
			TargetPath: targetRel,
		})
	}

	extrasDir := joinRelPath(commonRoot, extrasDirName)
	for _, rawExtra := range plan.ExtraFiles {
		extraSrc := normalizeSlashPath(rawExtra)
		if extraSrc == "" {
			continue
		}
		baseName := sanitizePathComponent(path.Base(extraSrc))
		if baseName == "" {
			baseName = "extra" + normalizedSourceExt(extraSrc)
		}
		targetRel := uniqueTargetRelPath(extrasDir, baseName, usedTargets)
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       opKindExtra,
			SourcePath: extraSrc,
			TargetPath: targetRel,
		})
	}

	subdirs := computeIgnoreSubdirs(commonRoot, plan.SkippedFiles, plan.FontFiles)
	ignorePaths = make([]string, 0, len(subdirs))
	for _, sub := range subdirs {
		ignorePath := filepath.Join(finalSavePath, filepath.FromSlash(commonRoot), sub, ".ignore")
		ignorePaths = append(ignorePaths, ignorePath)
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       opKindIgnore,
			TargetPath: ignorePath,
		})
	}

	return commonRoot, ops, ignorePaths, nil
}

func collectAllPlanPaths(plan *domain.AnimeEnrichmentPlan) []string {
	var paths []string
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		paths = append(paths, ep.VideoSourcePath)
		for j := range ep.Tracks {
			paths = append(paths, ep.Tracks[j].SourcePath)
		}
	}
	if plan.PosterFile != "" {
		paths = append(paths, plan.PosterFile)
	}
	paths = append(paths, plan.ExtraFiles...)
	paths = append(paths, plan.FontFiles...)
	paths = append(paths, plan.SkippedFiles...)
	return paths
}

func uniqueTargetRelPath(dir, fileName string, used map[string]struct{}) string {
	ext := path.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	candidate := joinRelPath(dir, fileName)
	if _, exists := used[strings.ToLower(candidate)]; !exists {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		candidate = joinRelPath(dir, numbered)
		if _, exists := used[strings.ToLower(candidate)]; !exists {
			used[strings.ToLower(candidate)] = struct{}{}
			return candidate
		}
	}
}

func computeIgnoreSubdirs(commonRoot string, skippedFiles, fontFiles []string) []string {
	seen := make(map[string]struct{})
	var subdirs []string

	collect := func(paths []string) {
		for _, raw := range paths {
			clean := normalizeSlashPath(raw)
			if clean == "" {
				continue
			}
			rel := clean
			if commonRoot != "" {
				prefix := commonRoot + "/"
				if !strings.HasPrefix(clean, prefix) {
					continue
				}
				rel = strings.TrimPrefix(clean, prefix)
			}
			dir := path.Dir(rel)
			if dir == "." || dir == "" || dir == "/" {
				continue
			}
			top := strings.SplitN(dir, "/", 2)[0]
			if top == "" || top == "." || top == parentDirSegment || strings.EqualFold(top, extrasDirName) {
				continue
			}
			if _, ok := seen[top]; ok {
				continue
			}
			seen[top] = struct{}{}
			subdirs = append(subdirs, top)
		}
	}

	collect(skippedFiles)
	collect(fontFiles)
	sort.Strings(subdirs)
	return subdirs
}
