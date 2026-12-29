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
	// Права для общих медиафайлов и каталогов задаются с учётом umask процесса и default ACL на NAS.
	ignoreDirPerms   = 0o777
	ignoreFilePerms  = 0o666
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

	hash := strings.TrimSpace(req.Plan.TorrentHash)
	inPlace, err := s.resolveFlatInPlaceMode(ctx, hash, dl, req.DryRun)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	finalSavePath := filepath.Clean(dl.SavePath)
	if !inPlace {
		finalSavePath, err = s.resolveFlatFinalSavePath(ctx, dl)
		if err != nil {
			return domain.AnimeProcessResult{}, err
		}
	}

	commonRoot, ops, ignorePaths, err := buildFlatRenameOperations(&req.Plan, finalSavePath)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	supersededNames, supersededScopes := s.loadFlatSupersededRemux(ctx, hash)

	targetDisplayPath := filepath.Join(finalSavePath, filepath.FromSlash(commonRoot))
	result := domain.AnimeProcessResult{
		TorrentHash:        hash,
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
	if warn := formatSupersededArtifactsWarning(supersededNames); warn != "" {
		result.Warnings = append(result.Warnings, warn)
	}

	if req.DryRun {
		result.State = domain.AnimeProcessStateDryRun
		return result, nil
	}

	// После проверок и подготовки плана не обрываем flat_rename при закрытии браузера;
	// выполнение ограничивается жизненным контекстом приложения и таймаутом.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.AnimeProcessResult{}, ctxErr
	}
	mutCtx, cancelMut := s.syncMutationContext()
	defer cancelMut()

	executedSteps, err := s.applyFlatRenameChanges(mutCtx, hash, dl, finalSavePath, ops, ignorePaths, inPlace)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	historyKey, replacedSuperseded, err := s.saveFlatRenameHistory(mutCtx, hash, dl.SavePath, finalSavePath, targetDisplayPath, &req.Plan, ops, ignorePaths, executedSteps)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}
	supersededScopes = append(supersededScopes, replacedSuperseded...)
	if cleanupWarn := s.cleanupSupersededScopes(mutCtx, hash, supersededScopes); cleanupWarn != "" {
		result.Warnings = append(result.Warnings, cleanupWarn)
	}

	result.State = domain.AnimeProcessStateCompleted
	result.HistoryID = historyKey.ID
	return result, nil
}

func (s *Service) resolveFlatInPlaceMode(ctx context.Context, hash string, dl *TorrentDownload, dryRun bool) (bool, error) {
	if dryRun || s.opts.EnrichedCategory == "" || strings.TrimSpace(dl.Category) != s.opts.EnrichedCategory {
		return false, nil
	}
	completed, err := s.history.IsCompletedHash(ctx, hash)
	if err != nil {
		return false, fmt.Errorf("check completed history hash: %w", err)
	}
	if completed {
		return false, fmt.Errorf("%w: torrent %s is already completed", domain.ErrApplyCategoryMismatch, hash)
	}
	return true, nil
}

func (s *Service) loadFlatSupersededRemux(ctx context.Context, hash string) ([]string, []domain.HistoryScope) {
	if s.history == nil || hash == "" {
		return nil, nil
	}
	checkpoint, err := s.history.GetIncompleteRemux(ctx, hash)
	if err != nil {
		s.log.WarnContext(ctx, "failed to check incomplete remux before flat rename", "hash", hash, "error", err)
	}
	ownCtx, ownErr := s.loadRemuxOwnershipContext(ctx, hash, "", checkpoint)
	if ownErr != nil {
		s.log.WarnContext(ctx, "failed to check remux external artifacts before flat rename", "hash", hash, "error", ownErr)
		return nil, nil
	}
	return s.collectSupersededRemuxArtifacts(hash, ownCtx.ownRemuxArts, ownCtx.foreignByKey, nil)
}

func (s *Service) resolveFlatFinalSavePath(ctx context.Context, dl *TorrentDownload) (string, error) {
	finalSavePath := filepath.Clean(dl.SavePath)
	if s.opts.EnrichedCategory == "" {
		return finalSavePath, nil
	}

	catSavePath, err := s.torrents.GetCategorySavePath(ctx, s.opts.EnrichedCategory)
	if err != nil {
		if errors.Is(err, domain.ErrAnimeProcTargetCategoryNotSet) && !dl.AutoTMM {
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
	inPlace bool,
) ([]domain.ApplyExecutedStep, error) {
	renameSteps := buildFlatRenameSteps(ops)
	var catStep domain.ApplyExecutedStep
	if !inPlace {
		catStep = domain.ApplyExecutedStep{
			Kind:       domain.ApplyStepKindCategory,
			Label:      fmt.Sprintf("set category %s", s.opts.EnrichedCategory),
			SourcePath: strings.TrimSpace(dl.Category),
			TargetPath: s.opts.EnrichedCategory,
		}
	}
	ignoreSteps := buildFlatIgnoreSteps(ignorePaths)

	for i := range renameSteps {
		step := renameSteps[i]
		if err := s.torrents.RenameFile(ctx, hash, step.SourcePath, step.TargetPath); err != nil {
			extra := 0
			if !inPlace {
				extra = 1
			}
			remaining := make([]domain.ApplyExecutedStep, 0, len(renameSteps)-i+extra+len(ignoreSteps))
			remaining = append(remaining, renameSteps[i:]...)
			if !inPlace {
				remaining = append(remaining, catStep)
			}
			remaining = append(remaining, ignoreSteps...)
			return nil, &domain.ApplyPartialError{
				ContentType:     domain.CategoryAnime,
				TorrentHash:     hash,
				FailedStage:     domain.ApplyStageRename,
				FailedStepLabel: step.Label,
				ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), renameSteps[:i]...),
				RemainingSteps:  remaining,
				Cause:           fmt.Errorf("rename torrent file %q to %q: %w", step.SourcePath, step.TargetPath, err),
			}
		}
	}

	executed := make([]domain.ApplyExecutedStep, 0, len(renameSteps)+1+len(ignoreSteps))
	executed = append(executed, renameSteps...)

	if !inPlace {
		if err := s.torrents.SetCategory(ctx, hash, s.opts.EnrichedCategory); err != nil {
			remaining := make([]domain.ApplyExecutedStep, 0, 1+len(ignoreSteps))
			remaining = append(remaining, catStep)
			remaining = append(remaining, ignoreSteps...)
			return nil, &domain.ApplyPartialError{
				ContentType:     domain.CategoryAnime,
				TorrentHash:     hash,
				FailedStage:     domain.ApplyStageSetCategory,
				FailedStepLabel: catStep.Label,
				ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), renameSteps...),
				RemainingSteps:  remaining,
				Cause:           fmt.Errorf("set category %q: %w", s.opts.EnrichedCategory, err),
			}
		}
		executed = append(executed, catStep)

		if dl.AutoTMM && !pathsEqual(finalSavePath, dl.SavePath) {
			if err := s.waitForTorrentMove(ctx, hash, dl.SavePath, finalSavePath); err != nil {
				return nil, &domain.ApplyPartialError{
					ContentType:     domain.CategoryAnime,
					TorrentHash:     hash,
					FailedStage:     domain.ApplyStageWaitMove,
					FailedStepLabel: fmt.Sprintf("wait for move to %s", finalSavePath),
					ExecutedSteps:   executed,
					RemainingSteps:  append([]domain.ApplyExecutedStep(nil), ignoreSteps...),
					Cause:           err,
				}
			}
		}
	}

	for i := range ignoreSteps {
		ignorePath := ignoreSteps[i].TargetPath
		if err := os.MkdirAll(filepath.Dir(ignorePath), ignoreDirPerms); err != nil {
			return nil, newWriteIgnorePartialError(
				hash,
				executed,
				ignoreSteps,
				i,
				fmt.Errorf("create directory for ignore file %q: %w", ignorePath, err),
			)
		}
		if err := os.WriteFile(ignorePath, nil, ignoreFilePerms); err != nil {
			return nil, newWriteIgnorePartialError(
				hash,
				executed,
				ignoreSteps,
				i,
				fmt.Errorf("write ignore file %q: %w", ignorePath, err),
			)
		}
		executed = append(executed, ignoreSteps[i])
	}

	return executed, nil
}

func buildFlatRenameSteps(ops []domain.AnimePlannedFileOp) []domain.ApplyExecutedStep {
	steps := make([]domain.ApplyExecutedStep, 0, len(ops))
	for i := range ops {
		op := &ops[i]
		if op.Kind == opKindIgnore || op.SourcePath == op.TargetPath {
			continue
		}
		steps = append(steps, domain.ApplyExecutedStep{
			Kind:       domain.ApplyStepKindRename,
			Label:      fmt.Sprintf("rename %s: %s -> %s", op.Kind, op.SourcePath, op.TargetPath),
			SourcePath: op.SourcePath,
			TargetPath: op.TargetPath,
		})
	}
	return orderRenameSteps(steps)
}

// orderRenameSteps упорядочивает переименования так, чтобы шаги, освобождающие целевой путь
// другого шага (цепочки A -> B, B -> C), выполнялись раньше без коллизий в qBittorrent.
func orderRenameSteps(steps []domain.ApplyExecutedStep) []domain.ApplyExecutedStep {
	if len(steps) <= 1 {
		return steps
	}

	sourceOwner := make(map[string]int, len(steps))
	for i := range steps {
		sourceOwner[strings.ToLower(normalizeSlashPath(steps[i].SourcePath))] = i
	}

	ordered := make([]domain.ApplyExecutedStep, 0, len(steps))
	visited := make([]uint8, len(steps)) // 0: unvisited, 1: visiting, 2: done
	var visit func(idx int)
	visit = func(idx int) {
		if visited[idx] != 0 {
			return
		}
		visited[idx] = 1
		targetKey := strings.ToLower(normalizeSlashPath(steps[idx].TargetPath))
		if blocker, hasBlocker := sourceOwner[targetKey]; hasBlocker && blocker != idx {
			visit(blocker)
		}
		visited[idx] = 2
		ordered = append(ordered, steps[idx])
	}
	for i := range steps {
		visit(i)
	}
	return ordered
}

func buildFlatIgnoreSteps(ignorePaths []string) []domain.ApplyExecutedStep {
	steps := make([]domain.ApplyExecutedStep, 0, len(ignorePaths))
	for _, ignorePath := range ignorePaths {
		steps = append(steps, domain.ApplyExecutedStep{
			Kind:       domain.ApplyStepKindIgnore,
			Label:      fmt.Sprintf("write ignore %s", ignorePath),
			TargetPath: ignorePath,
		})
	}
	return steps
}

func newWriteIgnorePartialError(
	hash string,
	executed []domain.ApplyExecutedStep,
	ignoreSteps []domain.ApplyExecutedStep,
	failedIdx int,
	cause error,
) error {
	return &domain.ApplyPartialError{
		ContentType:     domain.CategoryAnime,
		TorrentHash:     hash,
		FailedStage:     domain.ApplyStageWriteIgnore,
		FailedStepLabel: ignoreSteps[failedIdx].Label,
		ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), executed...),
		RemainingSteps:  append([]domain.ApplyExecutedStep(nil), ignoreSteps[failedIdx:]...),
		Cause:           cause,
	}
}

func newFlatHistoryPartialError(
	hash, stepLabel string,
	executedSteps []domain.ApplyExecutedStep,
	cause error,
) error {
	return &domain.ApplyPartialError{
		ContentType:       domain.CategoryAnime,
		TorrentHash:       hash,
		FailedStage:       domain.ApplyStageSaveHistory,
		FailedStepLabel:   stepLabel,
		ExternalSucceeded: true,
		ExecutedSteps:     append([]domain.ApplyExecutedStep(nil), executedSteps...),
		Cause:             fmt.Errorf("%w: %w", domain.ErrApplyHistorySaveFailed, cause),
	}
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
			if waitCtx.Err() != nil && ctx.Err() == nil {
				return fmt.Errorf("wait for qbittorrent move from %q to %q: %w", sourceSavePath, finalSavePath, waitCtx.Err())
			}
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
	hash, sourceSavePath, finalSavePath, targetDisplayPath string,
	plan *domain.AnimeEnrichmentPlan,
	ops []domain.AnimePlannedFileOp,
	ignorePaths []string,
	executedSteps []domain.ApplyExecutedStep,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	planForJSON := *plan
	planForJSON.ReplaceHistory = nil
	planBytes, err := json.Marshal(&planForJSON)
	if err != nil {
		return domain.HistoryKey{}, nil, newFlatHistoryPartialError(hash, "save anime history", executedSteps, fmt.Errorf("marshal anime enrichment plan: %w", err))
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
		Mode:             normalizeProcessMode(plan.Mode),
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
		PlanDigest:       domain.ComputePlanDigest(planBytes),
	}

	artifacts, factFiles, scopes, err := s.captureFlatArtifacts(ctx, hash, finalSavePath, targetDisplayPath, ignorePaths)
	if err != nil {
		return domain.HistoryKey{}, nil, newFlatHistoryPartialError(hash, "capture external artifacts", executedSteps, err)
	}

	fact := buildFlatRenameFact(filepath.Clean(sourceSavePath), targetDisplayPath, s.opts.EnrichedCategory, plan, ops, factFiles, scopes, executedSteps)
	var (
		historyKey         domain.HistoryKey
		replacedSuperseded []domain.HistoryScope
	)
	if plan.ReplaceHistory != nil {
		historyKey, replacedSuperseded, err = s.history.ReplaceCompletedFlatRenameHash(ctx, plan.ReplaceHistory, record, fact, artifacts)
		if err != nil {
			return domain.HistoryKey{}, nil, newFlatHistoryPartialError(hash, "replace flat rename history", executedSteps, fmt.Errorf("replace flat rename history: %w", err))
		}
	} else {
		historyKey, err = s.history.SaveCompletedFlatRename(ctx, record, fact, artifacts)
		if err != nil {
			return domain.HistoryKey{}, nil, newFlatHistoryPartialError(hash, "save flat rename history", executedSteps, fmt.Errorf("save flat rename history: %w", err))
		}
	}

	s.log.InfoContext(ctx, "flat rename completed", "hash", hash, "target_path", finalSavePath, "operations", len(plan.Episodes))
	return historyKey, replacedSuperseded, nil
}

func (s *Service) captureFlatArtifacts(
	ctx context.Context,
	hash, finalSavePath, targetDisplayPath string,
	ignorePaths []string,
) (artifacts []domain.ExternalArtifact, factFiles []domain.HistoryFactFile, scopes []domain.HistoryScope, err error) {
	if len(ignorePaths) == 0 {
		return nil, nil, nil, nil
	}
	if s.capturer == nil {
		return nil, nil, nil, errors.New("scope capturer is required to record flat rename artifacts")
	}

	cleanRoot := filepath.Clean(finalSavePath)
	scope := domain.HistoryScope{
		Root:        cleanRoot,
		PrivateDirs: collectFlatPrivateDirs(cleanRoot, targetDisplayPath, ignorePaths),
		Paths:       make([]domain.HistoryPath, 0, len(ignorePaths)),
	}
	for _, ignorePath := range ignorePaths {
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path: ignorePath,
			Kind: domain.ArtifactIgnoreFile,
		})
	}

	evidence, capErr := s.capturer.Capture(ctx, &scope)
	if capErr != nil {
		return nil, nil, nil, fmt.Errorf("capture flat rename artifacts: %w", capErr)
	}
	identities := make(map[string]domain.FileIdentity, len(evidence.Items))
	for i := range evidence.Items {
		item := &evidence.Items[i]
		if item.State != domain.HistoryPathPresent {
			return nil, nil, nil, fmt.Errorf("capture flat rename artifact %q: unexpected state %s", item.Path, item.State)
		}
		identities[item.Path] = item.Identity
	}

	artifacts = make([]domain.ExternalArtifact, 0, len(scope.Paths))
	factFiles = make([]domain.HistoryFactFile, 0, len(scope.Paths))
	for i := range scope.Paths {
		p := &scope.Paths[i]
		identity, ok := identities[p.Path]
		if !ok {
			return nil, nil, nil, fmt.Errorf("capture flat rename artifact %q: missing evidence", p.Path)
		}
		artifacts = append(artifacts, domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: hash,
			Kind:        domain.ArtifactIgnoreFile,
			FilePath:    p.Path,
			Identity:    identity,
		})
		factFiles = append(factFiles, domain.HistoryFactFile{
			Kind:     domain.ArtifactIgnoreFile,
			Path:     p.Path,
			Identity: identity,
		})
	}
	// Пути очистки читаются из external_files; не дублируем их в fact.Scopes.
	scope.Paths = nil
	return artifacts, factFiles, []domain.HistoryScope{scope}, nil
}

// collectFlatPrivateDirs собирает уникальные частные каталоги строго внутри cleanRoot:
// родительские каталоги .ignore и targetDisplayPath (при непустом commonRoot).
func collectFlatPrivateDirs(cleanRoot, targetDisplayPath string, ignorePaths []string) []string {
	seen := make(map[string]struct{})
	var dirs []string
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if clean == "" || clean == cleanRoot {
			return
		}
		rel, err := filepath.Rel(cleanRoot, clean)
		if err != nil || rel == "." || rel == parentDirSegment || filepath.IsAbs(rel) || strings.HasPrefix(rel, parentDirSegment+string(filepath.Separator)) {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		dirs = append(dirs, clean)
	}
	for _, ignorePath := range ignorePaths {
		add(filepath.Dir(ignorePath))
	}
	add(targetDisplayPath)
	sort.Strings(dirs)
	return dirs
}

func buildFlatRenameFact(
	sourceSavePath, targetDisplayPath, category string,
	plan *domain.AnimeEnrichmentPlan,
	ops []domain.AnimePlannedFileOp,
	factFiles []domain.HistoryFactFile,
	scopes []domain.HistoryScope,
	executedSteps []domain.ApplyExecutedStep,
) *domain.EnrichmentFact {
	steps := make([]string, 0, len(executedSteps))
	for i := range executedSteps {
		if executedSteps[i].Label != "" {
			steps = append(steps, executedSteps[i].Label)
		}
	}

	renames := make([]domain.HistoryRename, 0, len(ops))
	var firstEp, lastEp string
	var hasPoster, hasExtra bool
	for i := range ops {
		op := &ops[i]
		switch op.Kind {
		case opKindIgnore:
			continue
		case opKindEpisode:
			name := path.Base(strings.ReplaceAll(op.TargetPath, "\\", "/"))
			if firstEp == "" {
				firstEp = name
			}
			lastEp = name
		case opKindPoster:
			hasPoster = true
		case opKindExtra:
			hasExtra = true
		}
		renames = append(renames, domain.HistoryRename{
			SourceName: op.SourcePath,
			TargetName: op.TargetPath,
		})
	}

	return &domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      domain.HistoryRevision(domain.NewUUIDv7()),
		CompletedAt:   time.Now().UTC(),
		Category:      category,
		Steps:         steps,
		SourcePath:    sourceSavePath,
		TargetPath:    targetDisplayPath,
		Summary: domain.HistorySummaryData{
			Title:           plan.Title,
			Subtitle:        plan.SeasonCode,
			Strategy:        domain.StrategyFlatRename,
			Category:        category,
			BasePath:        targetDisplayPath,
			EpisodeCount:    len(plan.Episodes),
			FirstTargetName: firstEp,
			LastTargetName:  lastEp,
			HasPoster:       hasPoster,
			HasExtra:        hasExtra,
		},
		Renames: renames,
		Files:   factFiles,
		Scopes:  scopes,
	}
}

type flatRenameCandidate struct {
	kind     string
	src      string
	dir      string
	fileName string
	lang     string
	group    string
}

func buildFlatRenameOperations(plan *domain.AnimeEnrichmentPlan, finalSavePath string) (commonRoot string, ops []domain.AnimePlannedFileOp, ignorePaths []string, err error) {
	commonRoot = computeCommonRoot(collectAllPlanPaths(plan))
	usedTargets := make(map[string]struct{})
	movingSources := collectMovingSources(plan)

	// Резервируем неподвижные файлы раздачи (не переименовываемые в ops),
	// чтобы uniqueTargetRelPath не сталкивался с существующим poster/extra/skipped файлом.
	reserveNonMovingTargets(plan, movingSources, usedTargets)

	candidates, err := collectFlatRenameCandidates(plan, commonRoot)
	if err != nil {
		return "", nil, nil, err
	}

	ops = assignFlatRenameTargets(candidates, usedTargets)
	subdirs := computeIgnoreSubdirs(commonRoot, plan.SkippedFiles, plan.FontFiles)
	ignorePaths = make([]string, 0, len(subdirs))
	for _, sub := range subdirs {
		ignorePath := filepath.Join(finalSavePath, filepath.FromSlash(commonRoot), filepath.FromSlash(sub), ".ignore")
		ignorePaths = append(ignorePaths, ignorePath)
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       opKindIgnore,
			TargetPath: ignorePath,
		})
	}

	return commonRoot, ops, ignorePaths, nil
}

func collectFlatRenameCandidates(plan *domain.AnimeEnrichmentPlan, commonRoot string) ([]flatRenameCandidate, error) {
	candidates := make([]flatRenameCandidate, 0, len(plan.Episodes)+len(plan.ExtraFiles)+1)

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		src := normalizeSlashPath(ep.VideoSourcePath)
		targetName := strings.TrimSpace(ep.FlatVideoTarget)
		if targetName == "" && strings.TrimSpace(ep.BaseTargetName) != "" {
			targetName = strings.TrimSpace(ep.BaseTargetName) + normalizedSourceExt(src)
		}
		if targetName != "" {
			targetName = domain.SanitizePathComponent(path.Base(targetName))
		}
		if targetName == "" {
			return nil, fmt.Errorf("episode %d target filename is required", ep.EpisodeNumber)
		}
		candidates = append(candidates, flatRenameCandidate{kind: opKindEpisode, src: src, dir: commonRoot, fileName: targetName})
	}

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		for j := range ep.Tracks {
			tr := &ep.Tracks[j]
			src := normalizeSlashPath(tr.SourcePath)
			if src == "" {
				return nil, fmt.Errorf("episode %d track source path is required", ep.EpisodeNumber)
			}
			targetName := domain.SanitizePathComponent(path.Base(strings.TrimSpace(tr.FlatTargetName)))
			if targetName == "" {
				return nil, fmt.Errorf("episode %d track %q flat target name is required", ep.EpisodeNumber, src)
			}
			candidates = append(candidates, flatRenameCandidate{
				kind: opKindTrack, src: src, dir: commonRoot, fileName: targetName, lang: tr.Language, group: tr.Group,
			})
		}
	}

	if posterSrc := normalizeSlashPath(plan.PosterFile); posterSrc != "" {
		ext := normalizedSourceExt(posterSrc)
		if ext == "" {
			ext = defaultPosterExt
		}
		candidates = append(candidates, flatRenameCandidate{kind: opKindPoster, src: posterSrc, dir: commonRoot, fileName: "poster" + ext})
	}

	extrasDir := joinRelPath(commonRoot, extrasDirName)
	for _, rawExtra := range plan.ExtraFiles {
		extraSrc := normalizeSlashPath(rawExtra)
		if extraSrc == "" {
			continue
		}
		baseName := domain.SanitizePathComponent(path.Base(extraSrc))
		if baseName == "" {
			baseName = "extra" + normalizedSourceExt(extraSrc)
		}
		candidates = append(candidates, flatRenameCandidate{kind: opKindExtra, src: extraSrc, dir: extrasDir, fileName: baseName})
	}

	return candidates, nil
}

func assignFlatRenameTargets(candidates []flatRenameCandidate, usedTargets map[string]struct{}) []domain.AnimePlannedFileOp {
	// Сначала закрепляем no-op файлы, уже лежащие по целевому пути, чтобы они не получили суффикс (2).
	assigned := make([]string, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		desired := joinRelPath(c.dir, c.fileName)
		key := strings.ToLower(desired)
		if c.src == desired {
			if _, exists := usedTargets[key]; !exists {
				usedTargets[key] = struct{}{}
				assigned[i] = c.src
			}
		}
	}

	ops := make([]domain.AnimePlannedFileOp, 0, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		targetRel := assigned[i]
		if targetRel == "" {
			targetRel = uniqueTargetRelPath(c.dir, c.fileName, usedTargets)
		}
		ops = append(ops, domain.AnimePlannedFileOp{
			Kind:       c.kind,
			SourcePath: c.src,
			TargetPath: targetRel,
			Language:   c.lang,
			Group:      c.group,
		})
	}
	return ops
}

func collectMovingSources(plan *domain.AnimeEnrichmentPlan) map[string]struct{} {
	moving := make(map[string]struct{})
	add := func(raw string) {
		if clean := normalizeSlashPath(raw); clean != "" {
			moving[strings.ToLower(clean)] = struct{}{}
		}
	}
	for i := range plan.Episodes {
		add(plan.Episodes[i].VideoSourcePath)
		for j := range plan.Episodes[i].Tracks {
			add(plan.Episodes[i].Tracks[j].SourcePath)
		}
	}
	add(plan.PosterFile)
	for _, rawExtra := range plan.ExtraFiles {
		add(rawExtra)
	}
	return moving
}

func reserveNonMovingTargets(plan *domain.AnimeEnrichmentPlan, moving, used map[string]struct{}) {
	reserve := func(raw string) {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, isMoving := moving[key]; isMoving {
			return
		}
		used[key] = struct{}{}
	}
	for i := range plan.Snapshot.Files {
		reserve(plan.Snapshot.Files[i].Path)
	}
	for _, p := range plan.SkippedFiles {
		reserve(p)
	}
	for _, p := range plan.FontFiles {
		reserve(p)
	}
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
			ignoreDir, ok := resolveIgnoreSubdir(commonRoot, raw)
			if !ok {
				continue
			}
			if _, exists := seen[ignoreDir]; exists {
				continue
			}
			seen[ignoreDir] = struct{}{}
			subdirs = append(subdirs, ignoreDir)
		}
	}

	collect(skippedFiles)
	collect(fontFiles)
	sort.Strings(subdirs)
	return subdirs
}

func resolveIgnoreSubdir(commonRoot, raw string) (string, bool) {
	clean := normalizeSlashPath(raw)
	if clean == "" {
		return "", false
	}
	rel := clean
	if commonRoot != "" {
		prefix := commonRoot + "/"
		if !strings.HasPrefix(clean, prefix) {
			return "", false
		}
		rel = strings.TrimPrefix(clean, prefix)
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "" || dir == "/" {
		return "", false
	}
	top := strings.SplitN(dir, "/", 2)[0]
	if top == "" || top == "." || top == parentDirSegment {
		return "", false
	}
	if !strings.EqualFold(top, extrasDirName) {
		return top, true
	}
	parts := strings.SplitN(dir, "/", 3)
	if len(parts) < 2 || parts[1] == "" || parts[1] == "." || parts[1] == parentDirSegment {
		return "", false
	}
	return path.Join(top, parts[1]), true
}
