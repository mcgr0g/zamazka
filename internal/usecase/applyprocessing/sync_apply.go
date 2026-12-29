package applyprocessing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const qbitMovingState = "moving"

type syncRenameItem struct {
	episodeCode string
	sourcePath  string
	targetPath  string
}

type syncApplySpec struct {
	contentType     domain.DownloadCategory
	hash            string
	title           string
	subtitle        string
	pendingCategory string
	targetCategory  string
	dryRun          bool
	snapshot        *domain.InputSnapshot
	replaceHistory  *domain.HistoryReplaceTarget
	renames         []syncRenameItem
	saveHistory     func(
		ctx context.Context,
		sourceSavePath, actualSavePath, resolvedTitle string,
		executedSteps []domain.ApplyExecutedStep,
		fact *domain.EnrichmentFact,
	) (domain.HistoryKey, []domain.HistoryScope, error)
}

func (s *Service) applySync(ctx context.Context, spec *syncApplySpec) (domain.ApplyResult, error) {
	if spec.dryRun {
		if valErr := validateSyncRenamePairs(spec.renames); valErr != nil {
			s.logApplyFailed(ctx, spec.contentType, spec.hash, true, valErr)
			return domain.ApplyResult{}, valErr
		}
		res := s.executeSyncDryRun(ctx, spec)
		s.logApplyBlueprint(ctx, &res)
		return res, nil
	}

	release, err := s.lockMutationPair(ctx, spec.hash, replaceOldHash(spec.replaceHistory))
	if err != nil {
		s.logApplyFailed(ctx, spec.contentType, spec.hash, false, err)
		return domain.ApplyResult{}, err
	}
	defer release()

	dl, err := s.verifyTorrentSnapshot(ctx, spec.hash, spec.snapshot)
	if err != nil {
		s.logApplyFailed(ctx, spec.contentType, spec.hash, false, err)
		return domain.ApplyResult{}, err
	}

	if valErr := validateSyncRenames(spec.renames, spec.snapshot.Files); valErr != nil {
		s.logApplyFailed(ctx, spec.contentType, spec.hash, false, valErr)
		return domain.ApplyResult{}, valErr
	}

	res, err := s.executeSyncApply(ctx, spec, &dl)
	if err != nil {
		s.logApplyFailed(context.WithoutCancel(ctx), spec.contentType, spec.hash, false, err)
		return domain.ApplyResult{}, err
	}

	s.logApplyCompleted(context.WithoutCancel(ctx), spec.contentType, spec.hash, len(res.Operations))
	return res, nil
}

func (s *Service) executeSyncDryRun(ctx context.Context, spec *syncApplySpec) domain.ApplyResult {
	var (
		sourcePath   string
		targetPath   string
		fromCategory string
		dlName       string
		warnings     []string
	)
	fromCategory = spec.pendingCategory

	if s.torrents != nil {
		dl, err := s.torrents.GetDownload(ctx, spec.hash)
		if err != nil {
			warnings = append(warnings, "Не удалось получить актуальные сведения загрузки из qBittorrent — пути и текущая категория не уточнены.")
		} else {
			dlName = dl.Name
			sourcePath = cleanSavePath(dl.SavePath)
			targetPath = sourcePath
			if cat := strings.TrimSpace(dl.Category); cat != "" {
				fromCategory = cat
			}
			if spec.targetCategory != "" {
				catSavePath, catErr := s.torrents.GetCategorySavePath(ctx, spec.targetCategory)
				if catErr != nil {
					warnings = append(warnings, "Не удалось получить путь сохранения целевой категории из qBittorrent — целевой каталог не уточнён.")
				} else if dl.AutoTMM {
					if cleaned := cleanSavePath(catSavePath); cleaned != "" {
						targetPath = cleaned
					}
				}
			}
		}
	}

	return domain.ApplyResult{
		ContentType:    spec.contentType,
		TorrentHash:    spec.hash,
		Title:          firstNonEmpty(spec.title, strings.TrimSpace(dlName), spec.hash),
		Subtitle:       spec.subtitle,
		State:          domain.ApplyStateDryRun,
		DryRun:         true,
		SourcePath:     sourcePath,
		TargetPath:     targetPath,
		FromCategory:   fromCategory,
		TargetCategory: spec.targetCategory,
		Operations:     buildSyncOperations(spec.renames, fromCategory, spec.targetCategory),
		Warnings:       warnings,
	}
}

func (s *Service) executeSyncApply(ctx context.Context, spec *syncApplySpec, dl *TorrentDownload) (domain.ApplyResult, error) {
	inPlace, err := s.resolveApplyCategoryMode(ctx, spec, dl)
	if err != nil {
		return domain.ApplyResult{}, err
	}

	sourceSavePath := cleanSavePath(dl.SavePath)
	expectedTargetSavePath := sourceSavePath
	if !inPlace {
		catSavePath, catErr := s.torrents.GetCategorySavePath(ctx, spec.targetCategory)
		if catErr != nil {
			return domain.ApplyResult{}, mapCategoryPathError(catErr)
		}
		expectedTargetSavePath = resolveExpectedSavePath(sourceSavePath, catSavePath, dl.AutoTMM)
	}
	fromCategory := strings.TrimSpace(dl.Category)

	// После проверки снимка и категорий не обрываем многошаговую мутацию при закрытии браузера;
	// выполнение ограничивается контекстом жизненного цикла приложения и таймаутом.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return domain.ApplyResult{}, ctxErr
	}
	mutCtx, cancelMut := s.mutationContext()
	defer cancelMut()

	actualSavePath, executedSteps, err := s.executeSyncMutations(mutCtx, spec, dl, sourceSavePath, expectedTargetSavePath, fromCategory, inPlace)
	if err != nil {
		return domain.ApplyResult{}, err
	}

	resolvedTitle := firstNonEmpty(spec.title, strings.TrimSpace(dl.Name), spec.hash)
	fact := buildSyncFact(spec, sourceSavePath, actualSavePath, resolvedTitle, executedSteps)
	historyKey, supersededScopes, err := spec.saveHistory(mutCtx, sourceSavePath, actualSavePath, resolvedTitle, executedSteps, fact)
	if err != nil {
		return domain.ApplyResult{}, &domain.ApplyPartialError{
			ContentType:       spec.contentType,
			TorrentHash:       spec.hash,
			FailedStage:       domain.ApplyStageSaveHistory,
			FailedStepLabel:   fmt.Sprintf("save %s history", spec.contentType),
			ExternalSucceeded: true,
			ExecutedSteps:     executedSteps,
			Cause:             fmt.Errorf("%w: %w", domain.ErrApplyHistorySaveFailed, err),
		}
	}

	var warnings []string
	if cleanupWarn := s.cleanupSupersededScopes(mutCtx, spec.hash, supersededScopes); cleanupWarn != "" {
		warnings = append(warnings, cleanupWarn)
	}

	return domain.ApplyResult{
		ContentType:    spec.contentType,
		TorrentHash:    spec.hash,
		Title:          resolvedTitle,
		Subtitle:       spec.subtitle,
		State:          domain.ApplyStateCompleted,
		DryRun:         false,
		SourcePath:     sourceSavePath,
		TargetPath:     actualSavePath,
		FromCategory:   fromCategory,
		TargetCategory: spec.targetCategory,
		Operations:     buildSyncOperations(spec.renames, fromCategory, spec.targetCategory),
		Warnings:       warnings,
		HistoryID:      historyKey.ID,
	}, nil
}

func (s *Service) resolveApplyCategoryMode(ctx context.Context, spec *syncApplySpec, dl *TorrentDownload) (inPlace bool, err error) {
	if spec.targetCategory == "" {
		return false, domain.ErrApplyTargetCategoryNotSet
	}
	if s.history == nil {
		return false, errors.New("history store is required")
	}

	dlCat := strings.TrimSpace(dl.Category)
	if dlCat == spec.targetCategory {
		completed, chkErr := s.history.IsCompletedHash(ctx, spec.hash)
		if chkErr != nil {
			return false, fmt.Errorf("check completed history hash: %w", chkErr)
		}
		if completed {
			return false, fmt.Errorf("%w: torrent %s is already completed", domain.ErrApplyCategoryMismatch, spec.hash)
		}
		return true, nil
	}
	if spec.pendingCategory != "" && dlCat != spec.pendingCategory {
		return false, fmt.Errorf(
			"%w: expected category %q, got %q",
			domain.ErrApplyCategoryMismatch,
			spec.pendingCategory,
			dlCat,
		)
	}
	return false, nil
}

func (s *Service) executeSyncMutations(
	ctx context.Context,
	spec *syncApplySpec,
	dl *TorrentDownload,
	sourceSavePath, expectedTargetSavePath, fromCategory string,
	inPlace bool,
) (actualSavePath string, executedAll []domain.ApplyExecutedStep, err error) {
	mutatingRenames := buildMutatingRenameSteps(spec.renames)
	var catStep domain.ApplyExecutedStep
	if !inPlace {
		catStep = domain.ApplyExecutedStep{
			Kind:       domain.ApplyStepKindCategory,
			Label:      fmt.Sprintf("set category %s", spec.targetCategory),
			SourcePath: fromCategory,
			TargetPath: spec.targetCategory,
		}
	}

	for i := range mutatingRenames {
		step := mutatingRenames[i]
		if renErr := s.torrents.RenameFile(ctx, spec.hash, step.SourcePath, step.TargetPath); renErr != nil {
			extraCap := 0
			if !inPlace {
				extraCap = 1
			}
			remaining := make([]domain.ApplyExecutedStep, 0, len(mutatingRenames)-i+extraCap)
			remaining = append(remaining, mutatingRenames[i:]...)
			if !inPlace {
				remaining = append(remaining, catStep)
			}
			return "", nil, &domain.ApplyPartialError{
				ContentType:     spec.contentType,
				TorrentHash:     spec.hash,
				FailedStage:     domain.ApplyStageRename,
				FailedStepLabel: step.Label,
				ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), mutatingRenames[:i]...),
				RemainingSteps:  remaining,
				Cause:           mapTorrentError(renErr),
			}
		}
	}

	if inPlace {
		return sourceSavePath, append([]domain.ApplyExecutedStep(nil), mutatingRenames...), nil
	}

	if catErr := s.torrents.SetCategory(ctx, spec.hash, spec.targetCategory); catErr != nil {
		return "", nil, &domain.ApplyPartialError{
			ContentType:     spec.contentType,
			TorrentHash:     spec.hash,
			FailedStage:     domain.ApplyStageSetCategory,
			FailedStepLabel: catStep.Label,
			ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), mutatingRenames...),
			RemainingSteps:  []domain.ApplyExecutedStep{catStep},
			Cause:           mapTorrentError(catErr),
		}
	}

	executedAll = make([]domain.ApplyExecutedStep, 0, len(mutatingRenames)+1)
	executedAll = append(executedAll, mutatingRenames...)
	executedAll = append(executedAll, catStep)

	actualSavePath = sourceSavePath
	if dl.AutoTMM && expectedTargetSavePath != "" && !pathsEqual(expectedTargetSavePath, sourceSavePath) {
		movedPath, moveErr := s.waitForTorrentMove(ctx, spec.hash, sourceSavePath, expectedTargetSavePath)
		if moveErr != nil {
			return "", nil, &domain.ApplyPartialError{
				ContentType:     spec.contentType,
				TorrentHash:     spec.hash,
				FailedStage:     domain.ApplyStageWaitMove,
				FailedStepLabel: fmt.Sprintf("wait for move to %s", expectedTargetSavePath),
				ExecutedSteps:   executedAll,
				RemainingSteps: []domain.ApplyExecutedStep{
					{
						Kind:  domain.ApplyStepKindHistory,
						Label: fmt.Sprintf("save %s history", spec.contentType),
					},
				},
				Cause: moveErr,
			}
		}
		actualSavePath = movedPath
	}

	return actualSavePath, executedAll, nil
}

func (s *Service) cleanupSupersededScopes(ctx context.Context, hash string, scopes []domain.HistoryScope) string {
	if len(scopes) == 0 || s.cleaner == nil {
		return ""
	}
	var errs []string
	for i := range scopes {
		if _, err := s.cleaner.Cleanup(ctx, &scopes[i]); err != nil {
			s.log.WarnContext(ctx, "failed to clean superseded external artifacts", "hash", hash, "root", scopes[i].Root, "error", err)
			errs = append(errs, err.Error())
		}
	}
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("warning: failed to clean superseded external artifacts: %s", strings.Join(errs, "; "))
}

func (s *Service) waitForTorrentMove(ctx context.Context, hash, sourceSavePath, expectedSavePath string) (string, error) {
	waitCtx := ctx
	var cancel context.CancelFunc
	if s.opts.MoveWaitTimeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, s.opts.MoveWaitTimeout)
		defer cancel()
	}

	pollInterval := s.opts.MovePollInterval
	if pollInterval <= 0 {
		pollInterval = defaultMovePollInterval
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		cur, err := s.torrents.GetDownload(waitCtx, hash)
		if err != nil {
			if waitCtx.Err() != nil && ctx.Err() == nil {
				return "", fmt.Errorf("wait for qbittorrent move from %q to %q: %w", sourceSavePath, expectedSavePath, waitCtx.Err())
			}
			return "", mapTorrentError(err)
		}
		if !strings.EqualFold(strings.TrimSpace(cur.State), qbitMovingState) && pathsEqual(cur.SavePath, expectedSavePath) {
			return cleanSavePath(cur.SavePath), nil
		}

		select {
		case <-waitCtx.Done():
			return "", fmt.Errorf("wait for qbittorrent move from %q to %q: %w", sourceSavePath, expectedSavePath, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func buildSyncFact(
	spec *syncApplySpec,
	sourceSavePath, actualSavePath, resolvedTitle string,
	executedSteps []domain.ApplyExecutedStep,
) *domain.EnrichmentFact {
	steps := make([]string, 0, len(executedSteps))
	for i := range executedSteps {
		if executedSteps[i].Label != "" {
			steps = append(steps, executedSteps[i].Label)
		}
	}
	renames := make([]domain.HistoryRename, 0, len(spec.renames))
	for i := range spec.renames {
		renames = append(renames, domain.HistoryRename{
			SourceName: spec.renames[i].sourcePath,
			TargetName: spec.renames[i].targetPath,
		})
	}
	summary := domain.HistorySummaryData{
		Title:    resolvedTitle,
		Subtitle: spec.subtitle,
		Category: spec.targetCategory,
		BasePath: actualSavePath,
	}
	if spec.contentType == domain.CategorySerial {
		summary.EpisodeCount = len(spec.renames)
	}
	if len(spec.renames) > 0 {
		summary.FirstTargetName = path.Base(strings.ReplaceAll(spec.renames[0].targetPath, "\\", "/"))
		summary.LastTargetName = path.Base(strings.ReplaceAll(spec.renames[len(spec.renames)-1].targetPath, "\\", "/"))
	}
	return &domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      domain.HistoryRevision(domain.NewUUIDv7()),
		CompletedAt:   time.Now().UTC(),
		Category:      spec.targetCategory,
		Steps:         steps,
		SourcePath:    sourceSavePath,
		TargetPath:    actualSavePath,
		Summary:       summary,
		Renames:       renames,
	}
}

func (s *Service) saveKinoHistory(
	ctx context.Context,
	plan *domain.MovieRenamePlan,
	replaceTarget *domain.HistoryReplaceTarget,
	actualSavePath, resolvedTitle string,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	planCopy := *plan
	planCopy.ReplaceHistory = nil
	planBytes, err := json.Marshal(&planCopy)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("marshal movie rename plan: %w", err)
	}

	record := &domain.Kino{
		ID:            domain.NewUUIDv7(),
		TorrentHash:   strings.TrimSpace(plan.TorrentHash),
		Title:         resolvedTitle,
		Year:          strings.TrimSpace(plan.Year),
		DetectedBase:  strings.TrimSpace(plan.Title),
		DetectedParts: append([]string(nil), plan.DetectedParts...),
		CustomPattern: strings.TrimSpace(plan.MatchedPattern),
		Mode:          normalizeProcessMode(plan.Mode),
		Applied:       true,
		SavePath:      actualSavePath,
		PlanJSON:      string(planBytes),
		PlanDigest:    domain.ComputePlanDigest(planBytes),
	}
	if replaceTarget != nil {
		key, scopes, repErr := s.history.ReplaceCompletedKinoHash(ctx, replaceTarget, record, fact)
		if repErr != nil {
			return domain.HistoryKey{}, nil, fmt.Errorf("replace kino history hash: %w", repErr)
		}
		return key, scopes, nil
	}
	key, err := s.history.SaveCompletedKino(ctx, record, fact)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("save kino history: %w", err)
	}
	return key, nil, nil
}

func (s *Service) saveSerialHistory(
	ctx context.Context,
	plan *domain.SeriesRenamePlan,
	replaceTarget *domain.HistoryReplaceTarget,
	actualSavePath, resolvedTitle string,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	planCopy := *plan
	planCopy.ReplaceHistory = nil
	planBytes, err := json.Marshal(&planCopy)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("marshal series rename plan: %w", err)
	}

	record := &domain.Serial{
		ID:            domain.NewUUIDv7(),
		TorrentHash:   strings.TrimSpace(plan.TorrentHash),
		Title:         resolvedTitle,
		DetectedBase:  strings.TrimSpace(plan.Title),
		DetectedParts: append([]string(nil), plan.DetectedParts...),
		CustomPattern: strings.TrimSpace(plan.MatchedPattern),
		Mode:          normalizeProcessMode(plan.Mode),
		Applied:       true,
		SavePath:      actualSavePath,
		PlanJSON:      string(planBytes),
		PlanDigest:    domain.ComputePlanDigest(planBytes),
	}
	if replaceTarget != nil {
		key, scopes, repErr := s.history.ReplaceCompletedSerialHash(ctx, replaceTarget, record, fact)
		if repErr != nil {
			return domain.HistoryKey{}, nil, fmt.Errorf("replace serial history hash: %w", repErr)
		}
		return key, scopes, nil
	}
	key, err := s.history.SaveCompletedSerial(ctx, record, fact)
	if err != nil {
		return domain.HistoryKey{}, nil, fmt.Errorf("save serial history: %w", err)
	}
	return key, nil, nil
}

func (s *Service) logApplyBlueprint(ctx context.Context, res *domain.ApplyResult) {
	blueprintJSON, err := json.Marshal(res)
	if err != nil {
		s.log.WarnContext(ctx, "failed to marshal apply dry run blueprint",
			"content_type", res.ContentType,
			"hash", res.TorrentHash,
			"error", err,
		)
		return
	}
	s.log.InfoContext(ctx, logMsgApplyBlueprint,
		"content_type", res.ContentType,
		"hash", res.TorrentHash,
		"dry_run", res.DryRun,
		"operations_count", len(res.Operations),
		"blueprint_json", string(blueprintJSON),
	)
}

func buildSyncOperations(renames []syncRenameItem, fromCategory, targetCategory string) []domain.ApplyOperation {
	includeCategory := targetCategory != "" && strings.TrimSpace(fromCategory) != strings.TrimSpace(targetCategory)
	capHint := len(renames)
	if includeCategory {
		capHint++
	}
	ops := make([]domain.ApplyOperation, 0, capHint)
	for i := range renames {
		ops = append(ops, domain.ApplyOperation{
			Kind:        domain.ApplyOperationRename,
			EpisodeCode: renames[i].episodeCode,
			SourcePath:  renames[i].sourcePath,
			TargetPath:  renames[i].targetPath,
		})
	}
	if includeCategory {
		ops = append(ops, domain.ApplyOperation{
			Kind:       domain.ApplyOperationCategory,
			SourcePath: fromCategory,
			TargetPath: targetCategory,
		})
	}
	return ops
}

func buildMutatingRenameSteps(renames []syncRenameItem) []domain.ApplyExecutedStep {
	steps := make([]domain.ApplyExecutedStep, 0, len(renames))
	for i := range renames {
		item := renames[i]
		if isNoOpRename(item.sourcePath, item.targetPath) {
			continue
		}
		steps = append(steps, domain.ApplyExecutedStep{
			Kind:       domain.ApplyStepKindRename,
			Label:      renameStepLabel(item.episodeCode, item.sourcePath, item.targetPath),
			SourcePath: item.sourcePath,
			TargetPath: item.targetPath,
		})
	}
	return steps
}

func renameStepLabel(episodeCode, sourcePath, targetPath string) string {
	if episodeCode != "" {
		return fmt.Sprintf("rename %s: %s -> %s", episodeCode, sourcePath, targetPath)
	}
	return fmt.Sprintf("rename: %s -> %s", sourcePath, targetPath)
}

func isNoOpRename(sourcePath, targetPath string) bool {
	if sourcePath == targetPath {
		return true
	}
	return domain.NormalizeSnapshotPath(sourcePath) == domain.NormalizeSnapshotPath(targetPath)
}

func validateSyncRenamePairs(renames []syncRenameItem) error {
	return domain.ValidateRenamePairs(toRenamePairs(renames))
}

func validateSyncRenames(renames []syncRenameItem, snapshotFiles []domain.InputSnapshotFile) error {
	return domain.ValidateRenamePairsAgainstSnapshot(toRenamePairs(renames), snapshotFiles)
}

func toRenamePairs(renames []syncRenameItem) []domain.RenamePair {
	pairs := make([]domain.RenamePair, 0, len(renames))
	for i := range renames {
		pairs = append(pairs, domain.RenamePair{
			SourcePath: renames[i].sourcePath,
			TargetPath: renames[i].targetPath,
		})
	}
	return pairs
}

func resolveExpectedSavePath(sourceSavePath, catSavePath string, autoTMM bool) string {
	if !autoTMM {
		return sourceSavePath
	}
	if cleaned := cleanSavePath(catSavePath); cleaned != "" {
		return cleaned
	}
	return sourceSavePath
}

func mapCategoryPathError(err error) error {
	if errors.Is(err, domain.ErrApplyTargetCategoryNotSet) {
		return err
	}
	return mapTorrentError(err)
}

func cleanSavePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func pathsEqual(a, b string) bool {
	ca := resolveComparablePath(a)
	cb := resolveComparablePath(b)
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func resolveComparablePath(raw string) string {
	cleaned := cleanSavePath(raw)
	if cleaned == "" {
		return ""
	}
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func normalizeProcessMode(mode domain.ProcessMode) string {
	if mode == domain.ModeManual {
		return string(domain.ModeManual)
	}
	return string(domain.ModeAuto)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
