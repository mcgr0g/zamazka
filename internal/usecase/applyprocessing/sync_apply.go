package applyprocessing

import (
	"context"
	"crypto/rand"
	"encoding/binary"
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
	renames         []syncRenameItem
	saveHistory     func(
		ctx context.Context,
		sourceSavePath, actualSavePath, resolvedTitle string,
		executedSteps []domain.ApplyExecutedStep,
		fact *domain.EnrichmentFact,
	) (domain.HistoryKey, error)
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

	release, err := s.lockMutation(ctx, spec.hash)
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
		s.logApplyFailed(ctx, spec.contentType, spec.hash, false, err)
		return domain.ApplyResult{}, err
	}

	s.logApplyCompleted(ctx, spec.contentType, spec.hash, len(res.Operations))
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
	if spec.pendingCategory != "" && strings.TrimSpace(dl.Category) != spec.pendingCategory {
		return domain.ApplyResult{}, fmt.Errorf(
			"%w: expected category %q, got %q",
			domain.ErrApplyCategoryMismatch,
			spec.pendingCategory,
			strings.TrimSpace(dl.Category),
		)
	}
	if spec.targetCategory == "" {
		return domain.ApplyResult{}, domain.ErrApplyTargetCategoryNotSet
	}
	if s.history == nil {
		return domain.ApplyResult{}, errors.New("history store is required")
	}

	catSavePath, err := s.torrents.GetCategorySavePath(ctx, spec.targetCategory)
	if err != nil {
		return domain.ApplyResult{}, mapCategoryPathError(err)
	}

	sourceSavePath := cleanSavePath(dl.SavePath)
	expectedTargetSavePath := resolveExpectedSavePath(sourceSavePath, catSavePath, dl.AutoTMM)
	fromCategory := strings.TrimSpace(dl.Category)

	actualSavePath, executedSteps, err := s.executeSyncMutations(ctx, spec, dl, sourceSavePath, expectedTargetSavePath, fromCategory)
	if err != nil {
		return domain.ApplyResult{}, err
	}

	resolvedTitle := firstNonEmpty(spec.title, strings.TrimSpace(dl.Name), spec.hash)
	fact := buildSyncFact(spec, sourceSavePath, actualSavePath, resolvedTitle, executedSteps)
	historyKey, err := spec.saveHistory(ctx, sourceSavePath, actualSavePath, resolvedTitle, executedSteps, fact)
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
		HistoryID:      historyKey.ID,
	}, nil
}

func (s *Service) executeSyncMutations(
	ctx context.Context,
	spec *syncApplySpec,
	dl *TorrentDownload,
	sourceSavePath, expectedTargetSavePath, fromCategory string,
) (string, []domain.ApplyExecutedStep, error) {
	mutatingRenames := buildMutatingRenameSteps(spec.renames)
	catStep := domain.ApplyExecutedStep{
		Kind:       domain.ApplyStepKindCategory,
		Label:      fmt.Sprintf("set category %s", spec.targetCategory),
		SourcePath: fromCategory,
		TargetPath: spec.targetCategory,
	}

	for i := range mutatingRenames {
		step := mutatingRenames[i]
		if err := s.torrents.RenameFile(ctx, spec.hash, step.SourcePath, step.TargetPath); err != nil {
			remaining := make([]domain.ApplyExecutedStep, 0, len(mutatingRenames)-i+1)
			remaining = append(remaining, mutatingRenames[i:]...)
			remaining = append(remaining, catStep)
			return "", nil, &domain.ApplyPartialError{
				ContentType:     spec.contentType,
				TorrentHash:     spec.hash,
				FailedStage:     domain.ApplyStageRename,
				FailedStepLabel: step.Label,
				ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), mutatingRenames[:i]...),
				RemainingSteps:  remaining,
				Cause:           mapTorrentError(err),
			}
		}
	}

	if err := s.torrents.SetCategory(ctx, spec.hash, spec.targetCategory); err != nil {
		return "", nil, &domain.ApplyPartialError{
			ContentType:     spec.contentType,
			TorrentHash:     spec.hash,
			FailedStage:     domain.ApplyStageSetCategory,
			FailedStepLabel: catStep.Label,
			ExecutedSteps:   append([]domain.ApplyExecutedStep(nil), mutatingRenames...),
			RemainingSteps:  []domain.ApplyExecutedStep{catStep},
			Cause:           mapTorrentError(err),
		}
	}

	executedAll := make([]domain.ApplyExecutedStep, 0, len(mutatingRenames)+1)
	executedAll = append(executedAll, mutatingRenames...)
	executedAll = append(executedAll, catStep)

	actualSavePath := sourceSavePath
	if dl.AutoTMM && expectedTargetSavePath != "" && !pathsEqual(expectedTargetSavePath, sourceSavePath) {
		movedPath, err := s.waitForTorrentMove(ctx, spec.hash, sourceSavePath, expectedTargetSavePath)
		if err != nil {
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
				Cause: err,
			}
		}
		actualSavePath = movedPath
	}

	return actualSavePath, executedAll, nil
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
	actualSavePath, resolvedTitle string,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, error) {
	planBytes, err := json.Marshal(plan)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("marshal movie rename plan: %w", err)
	}

	record := &domain.Kino{
		ID:            newUUIDv7(),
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
	key, err := s.history.SaveCompletedKino(ctx, record, fact)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("save kino history: %w", err)
	}
	return key, nil
}

func (s *Service) saveSerialHistory(
	ctx context.Context,
	plan *domain.SeriesRenamePlan,
	actualSavePath, resolvedTitle string,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, error) {
	planBytes, err := json.Marshal(plan)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("marshal series rename plan: %w", err)
	}

	record := &domain.Serial{
		ID:            newUUIDv7(),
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
	key, err := s.history.SaveCompletedSerial(ctx, record, fact)
	if err != nil {
		return domain.HistoryKey{}, fmt.Errorf("save serial history: %w", err)
	}
	return key, nil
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
	capHint := len(renames)
	if targetCategory != "" {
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
	if targetCategory != "" {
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

func newUUIDv7() string {
	const (
		uuidLen     = 16
		versionBits = 0x70
		versionMask = 0x0f
		variantBits = 0x80
		variantMask = 0x3f
		timeBytes   = 6
		tsBufLen    = 8
	)

	var raw [uuidLen]byte
	_, _ = rand.Read(raw[:])

	nowMs := uint64(max(time.Now().UnixMilli(), 0))
	var tsBuf [tsBufLen]byte
	binary.BigEndian.PutUint64(tsBuf[:], nowMs)
	copy(raw[:timeBytes], tsBuf[2:])

	raw[6] = versionBits | (raw[6] & versionMask)
	raw[8] = variantBits | (raw[8] & variantMask)

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}
