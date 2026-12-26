package revision

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"zamazka/internal/domain"
)

// warnCleanupAlreadyAbsent — предупреждение исхода о том, что часть или все пути очистки уже отсутствовали.
const warnCleanupAlreadyAbsent = "cleanup_path_absent"

// ListOrphans возвращает все подтверждённые потеряшки с фактической read-only
// инвентаризацией файлов приложения на диске и классификацией действия очистки.
func (s *Service) ListOrphans(ctx context.Context) ([]domain.OrphanItem, error) {
	orphans, err := s.repo.ListOrphanedCompleted(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]domain.OrphanItem, 0, len(orphans))
	for i := range orphans {
		item, err := s.inspectOrphan(ctx, &orphans[i])
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// Confirmation формирует свежие данные для экрана подтверждения удаления потеряшки
// без каких-либо побочных эффектов.
func (s *Service) Confirmation(ctx context.Context, key domain.HistoryKey) (domain.OrphanItem, error) {
	if !key.Valid() {
		return domain.OrphanItem{}, fmt.Errorf("%w: %s", domain.ErrOrphanInvalidRequest, key)
	}
	agg, err := s.repo.GetOrphanedCompleted(ctx, key)
	if err != nil {
		return domain.OrphanItem{}, err
	}
	if agg == nil {
		return domain.OrphanItem{}, fmt.Errorf("%w: %s", domain.ErrOrphanNotFound, key)
	}
	return s.inspectOrphan(ctx, agg)
}

// Execute выполняет ровно одно подтверждённое действие очистки потеряшки под
// блокировкой мутаций по хешу с повторной проверкой состояния и ревизии (TOCTOU).
// Запись истории удаляется только после успешного завершения всех шагов очистки.
func (s *Service) Execute(ctx context.Context, cmd domain.OrphanCleanupCommand) (domain.OrphanCleanupOutcome, error) {
	outcome := domain.OrphanCleanupOutcome{
		Key:    cmd.Key,
		Action: cmd.Action,
	}
	if !cmd.Key.Valid() {
		err := fmt.Errorf("%w: %s", domain.ErrOrphanInvalidRequest, cmd.Key)
		s.logCleanupFailure(cmd.Key, cmd.Action, "validation", err)
		return outcome, err
	}
	if cmd.Revision.Empty() {
		err := fmt.Errorf("%w: empty revision for %s", domain.ErrOrphanInvalidRequest, cmd.Key)
		s.logCleanupFailure(cmd.Key, cmd.Action, "validation", err)
		return outcome, err
	}
	if !cmd.Action.Valid() {
		err := fmt.Errorf("%w: %q", domain.ErrOrphanInvalidRequest, cmd.Action)
		s.logCleanupFailure(cmd.Key, cmd.Action, "validation", err)
		return outcome, err
	}

	agg, err := s.loadOrphan(ctx, cmd.Key)
	if err != nil {
		s.logCleanupFailure(cmd.Key, cmd.Action, "load", err)
		return outcome, err
	}
	if agg.Summary.Revision != cmd.Revision {
		revErr := fmt.Errorf("%w: %s", domain.ErrOrphanRevisionConflict, cmd.Key)
		s.logCleanupFailure(cmd.Key, cmd.Action, "revision_check", revErr)
		return outcome, revErr
	}

	lockedHash := agg.Summary.TorrentHash
	release, err := s.guard.Lock(ctx, lockedHash)
	if err != nil {
		lockErr := fmt.Errorf("lock torrent mutation: %w", err)
		s.logCleanupFailure(cmd.Key, cmd.Action, "lock", lockErr)
		return outcome, lockErr
	}
	defer release()

	// Повторная проверка агрегата, статуса orphaned и ревизии под блокировкой (защита от TOCTOU).
	agg, err = s.loadOrphan(ctx, cmd.Key)
	if err != nil {
		s.logCleanupFailure(cmd.Key, cmd.Action, "load_locked", err)
		return outcome, err
	}
	if agg.Summary.Revision != cmd.Revision || agg.Summary.TorrentHash != lockedHash {
		revErr := fmt.Errorf("%w: %s", domain.ErrOrphanRevisionConflict, cmd.Key)
		s.logCleanupFailure(cmd.Key, cmd.Action, "revision_check_locked", revErr)
		return outcome, revErr
	}

	switch cmd.Action {
	case domain.OrphanActionDeleteHistoryOnly:
		return s.executeDeleteHistoryOnly(ctx, &outcome, cmd, agg)
	case domain.OrphanActionDeleteArtifacts, domain.OrphanActionDeleteRemux:
		return s.executeDeleteFilesAndHistory(ctx, &outcome, cmd, agg)
	default:
		actErr := fmt.Errorf("%w: %q", domain.ErrOrphanInvalidRequest, cmd.Action)
		s.logCleanupFailure(cmd.Key, cmd.Action, "validation", actErr)
		return outcome, actErr
	}
}

func (s *Service) executeDeleteHistoryOnly(
	ctx context.Context,
	outcome *domain.OrphanCleanupOutcome,
	cmd domain.OrphanCleanupCommand,
	agg *domain.CompletedEnrichment,
) (domain.OrphanCleanupOutcome, error) {
	item, err := s.inspectOrphan(ctx, agg)
	if err != nil {
		s.logCleanupFailure(cmd.Key, cmd.Action, "inspect_before_history_delete", err)
		return *outcome, err
	}
	if item.Action != domain.OrphanActionDeleteHistoryOnly {
		mismatchErr := fmt.Errorf(
			"%w: history-only deletion unavailable (classified as %s)",
			domain.ErrOrphanActionMismatch,
			item.Action,
		)
		s.logCleanupFailure(cmd.Key, cmd.Action, "action_check", mismatchErr)
		return *outcome, mismatchErr
	}
	return s.removeOrphanHistory(ctx, outcome, cmd.Key, cmd.Revision)
}

func (s *Service) executeDeleteFilesAndHistory(
	ctx context.Context,
	outcome *domain.OrphanCleanupOutcome,
	cmd domain.OrphanCleanupCommand,
	agg *domain.CompletedEnrichment,
) (domain.OrphanCleanupOutcome, error) {
	isRemux := isAnimeRemux(agg)
	if cmd.Action == domain.OrphanActionDeleteRemux && !isRemux {
		mismatchErr := fmt.Errorf("%w: %s is only allowed for anime remux", domain.ErrOrphanActionMismatch, cmd.Action)
		s.logCleanupFailure(cmd.Key, cmd.Action, "action_check", mismatchErr)
		return *outcome, mismatchErr
	}
	if cmd.Action == domain.OrphanActionDeleteArtifacts && isRemux {
		mismatchErr := fmt.Errorf("%w: %s is not allowed for anime remux", domain.ErrOrphanActionMismatch, cmd.Action)
		s.logCleanupFailure(cmd.Key, cmd.Action, "action_check", mismatchErr)
		return *outcome, mismatchErr
	}

	scopes, err := buildActionScopes(cmd.Action, agg)
	if err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepFileCleanup,
			Outcome: domain.HistoryStepError,
			Message: err.Error(),
		})
		s.logCleanupFailure(cmd.Key, cmd.Action, "scope_build", err)
		return *outcome, err
	}

	if len(scopes) > 0 {
		if inspectErr := s.cleanup.InspectPathsAllowMismatch(ctx, scopes); inspectErr != nil {
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepFileCleanup,
				Outcome: domain.HistoryStepError,
				Message: inspectErr.Error(),
			})
			s.logCleanupFailure(cmd.Key, cmd.Action, "inspect_paths", inspectErr)
			return *outcome, inspectErr
		}
	}

	for i := range scopes {
		if cleanupErr := s.cleanupOrphanScope(ctx, outcome, &scopes[i]); cleanupErr != nil {
			return *outcome, cleanupErr
		}
	}

	return s.removeOrphanHistory(ctx, outcome, cmd.Key, cmd.Revision)
}

func buildActionScopes(action domain.OrphanAction, agg *domain.CompletedEnrichment) ([]domain.HistoryScope, error) {
	if action == domain.OrphanActionDeleteRemux {
		scope, err := domain.BuildRemuxCleanupScope(agg)
		if err != nil {
			return nil, err
		}
		return []domain.HistoryScope{*scope}, nil
	}
	return domain.BuildHistoryCleanupScopes(agg)
}

func (s *Service) cleanupOrphanScope(
	ctx context.Context,
	outcome *domain.OrphanCleanupOutcome,
	scope *domain.HistoryScope,
) error {
	steps, err := s.cleanup.CleanupAllowMismatch(ctx, scope)
	outcome.Steps = append(outcome.Steps, steps...)
	for i := range steps {
		if steps[i].Outcome == domain.HistoryStepAlreadyAbsent {
			addWarningUnique(outcome, warnCleanupAlreadyAbsent)
			break
		}
	}
	if err != nil {
		if len(steps) == 0 {
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepFileCleanup,
				Outcome: domain.HistoryStepError,
				Target:  scope.Root,
				Message: err.Error(),
			})
		}
		var cleanupErr *domain.HistoryCleanupError
		if errors.As(err, &cleanupErr) {
			outcome.ProblemPaths = append(outcome.ProblemPaths, cleanupErr.ProblemPaths...)
		}
		wrapped := fmt.Errorf("%w: %w", domain.ErrOrphanCleanupFailed, err)
		s.logCleanupFailure(outcome.Key, outcome.Action, "file_cleanup", wrapped)
		return wrapped
	}
	return nil
}

func (s *Service) removeOrphanHistory(
	ctx context.Context,
	outcome *domain.OrphanCleanupOutcome,
	key domain.HistoryKey,
	revision domain.HistoryRevision,
) (domain.OrphanCleanupOutcome, error) {
	if err := s.repo.RemoveCompleted(ctx, key, revision); err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepHistoryDelete,
			Outcome: domain.HistoryStepError,
			Target:  key.String(),
			Message: err.Error(),
		})
		s.logCleanupFailure(key, outcome.Action, "history_delete", err)
		return *outcome, fmt.Errorf("remove orphan history entry %s: %w", key, err)
	}
	outcome.HistoryRemoved = true
	outcome.AddStep(domain.HistoryStep{
		Kind:    domain.HistoryStepHistoryDelete,
		Outcome: domain.HistoryStepDone,
		Target:  key.String(),
	})
	s.logger.Info(
		"orphan cleanup completed",
		"key", key.String(),
		"action", outcome.Action,
		"history_removed", outcome.HistoryRemoved,
		"warnings", len(outcome.Warnings),
	)
	return *outcome, nil
}

func (s *Service) loadOrphan(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	agg, err := s.repo.GetOrphanedCompleted(ctx, key)
	if err != nil {
		return nil, err
	}
	if agg == nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrOrphanNotFound, key)
	}
	return agg, nil
}

func (s *Service) inspectOrphan(ctx context.Context, agg *domain.CompletedEnrichment) (domain.OrphanItem, error) {
	strategy := orphanStrategy(agg)
	isRemux := agg.Summary.Key.ContentType == domain.CategoryAnime && strategy == domain.StrategyRemux
	item := domain.OrphanItem{
		Key:         agg.Summary.Key,
		Revision:    agg.Summary.Revision,
		ContentType: agg.Summary.Key.ContentType,
		Strategy:    strategy,
		Title:       agg.Summary.Title,
		Subtitle:    agg.Summary.Subtitle,
		CompletedAt: agg.Summary.CompletedAt,
	}

	scopes, warnings := buildInspectionScopes(agg, isRemux)
	baseDir := resolveBaseDir(agg, scopes, isRemux)

	for i := range scopes {
		scope := &scopes[i]
		if len(scope.Paths) == 0 {
			continue
		}
		evidence, err := s.cleanup.Capture(ctx, scope)
		if err != nil {
			if ctx.Err() != nil {
				return domain.OrphanItem{}, ctx.Err()
			}
			warnings = append(warnings, err.Error())
			continue
		}
		for j := range evidence.Items {
			ev := &evidence.Items[j]
			switch ev.State {
			case domain.HistoryPathPresent:
				item.PresentFiles = append(item.PresentFiles, domain.OrphanFileEntry{
					Path:         ev.Path,
					RelativePath: relativeOrFallback(baseDir, scope.Root, ev.Path),
					Kind:         ev.Kind,
					State:        ev.State,
				})
			case domain.HistoryPathAbsent:
				item.AbsentCount++
			case domain.HistoryPathOutsideRoot, domain.HistoryPathAccessDenied, domain.HistoryPathShared:
				warnings = append(warnings, formatPathWarning(ev))
			}
		}
	}

	if len(warnings) > 0 {
		item.InspectionWarning = strings.Join(warnings, "; ")
	}

	switch {
	case len(item.PresentFiles) == 0 && item.InspectionWarning == "":
		item.Action = domain.OrphanActionDeleteHistoryOnly
		item.IsRemuxWithContent = false
	case isRemux:
		item.Action = domain.OrphanActionDeleteRemux
		item.IsRemuxWithContent = true
		item.BaseDir = baseDir
	default:
		item.Action = domain.OrphanActionDeleteArtifacts
		item.IsRemuxWithContent = false
		item.BaseDir = baseDir
	}

	return item, nil
}

func buildInspectionScopes(
	agg *domain.CompletedEnrichment,
	isRemux bool,
) (scopes []domain.HistoryScope, warnings []string) {
	if isRemux {
		remuxScope, err := domain.BuildRemuxCleanupScope(agg)
		if err == nil {
			return []domain.HistoryScope{*remuxScope}, nil
		}
		fallbackScopes, fbErr := domain.BuildHistoryCleanupScopes(agg)
		if fbErr == nil {
			if !hasScopePaths(fallbackScopes) && hasNonEmptyArtifact(agg.Artifacts) {
				return fallbackScopes, []string{err.Error()}
			}
			return fallbackScopes, nil
		}
		return nil, []string{err.Error()}
	}

	scopes, err := domain.BuildHistoryCleanupScopes(agg)
	if err != nil {
		return nil, []string{err.Error()}
	}
	return scopes, nil
}

func resolveBaseDir(agg *domain.CompletedEnrichment, scopes []domain.HistoryScope, isRemux bool) string {
	if isRemux {
		if agg.Fact.TargetPath != "" {
			return agg.Fact.TargetPath
		}
		for i := range scopes {
			if scopes[i].MediaRoot != "" {
				return scopes[i].MediaRoot
			}
		}
		return ""
	}
	if agg.Fact.SourcePath != "" {
		return agg.Fact.SourcePath
	}
	for i := range scopes {
		if scopes[i].Root != "" {
			return scopes[i].Root
		}
	}
	return ""
}

func relativeOrFallback(baseDir, scopeRoot, path string) string {
	if rel, ok := safeRel(baseDir, path); ok {
		return rel
	}
	if rel, ok := safeRel(scopeRoot, path); ok {
		return rel
	}
	return filepath.Base(path)
}

func safeRel(root, path string) (string, bool) {
	if root == "" || path == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return "", false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func formatPathWarning(ev *domain.HistoryPathEvidence) string {
	if ev.Detail != "" {
		return fmt.Sprintf("%s: %s (%s)", ev.State, ev.Path, ev.Detail)
	}
	return fmt.Sprintf("%s: %s", ev.State, ev.Path)
}

func orphanStrategy(agg *domain.CompletedEnrichment) domain.AnimeStrategy {
	if agg.Summary.Strategy != "" {
		return agg.Summary.Strategy
	}
	return agg.Fact.Summary.Strategy
}

func isAnimeRemux(agg *domain.CompletedEnrichment) bool {
	return agg.Summary.Key.ContentType == domain.CategoryAnime && orphanStrategy(agg) == domain.StrategyRemux
}

func hasScopePaths(scopes []domain.HistoryScope) bool {
	for i := range scopes {
		if len(scopes[i].Paths) > 0 {
			return true
		}
	}
	return false
}

func hasNonEmptyArtifact(artifacts []domain.ExternalArtifact) bool {
	for i := range artifacts {
		if artifacts[i].FilePath != "" {
			return true
		}
	}
	return false
}

func addWarningUnique(outcome *domain.OrphanCleanupOutcome, warning string) {
	if slices.Contains(outcome.Warnings, warning) {
		return
	}
	outcome.Warnings = append(outcome.Warnings, warning)
}

func (s *Service) logCleanupFailure(key domain.HistoryKey, action domain.OrphanAction, stage string, err error) {
	s.logger.Warn(
		"orphan cleanup failed",
		"key", key.String(),
		"action", action,
		"stage", stage,
		"error", err,
	)
}
