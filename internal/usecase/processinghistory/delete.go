package processinghistory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

// warnTorrentAbsent — предупреждение исхода о подтверждённом отсутствии загрузки.
const warnTorrentAbsent = "torrent_absent"

// warnCleanupAlreadyAbsent — предупреждение исхода о том, что часть путей очистки уже отсутствовала.
const warnCleanupAlreadyAbsent = "cleanup_path_absent"

// Execute выполняет ровно одно подтверждённое действие над завершённым обогащением.
// Запись истории сохраняется при любом сбое; повтор выполняется через новую страницу
// подтверждения, которая заново проверяет ревизию и фактическое состояние.
func (s *Service) Execute(ctx context.Context, command domain.HistoryCommand) (domain.HistoryOutcome, error) {
	outcome := domain.HistoryOutcome{
		Key:    command.Key,
		Action: command.Action,
	}
	if !command.Key.Valid() {
		err := fmt.Errorf("%w: %s", domain.ErrHistoryInvalidRequest, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "validation", err)
		return outcome, err
	}
	if command.Revision.Empty() {
		err := fmt.Errorf("%w: empty revision for %s", domain.ErrHistoryInvalidRequest, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "validation", err)
		return outcome, err
	}
	if !command.Action.Valid() {
		err := fmt.Errorf("%w: %q", domain.ErrHistoryActionNotAllowed, command.Action)
		s.logFailure(ctx, command.Key, command.Action, "validation", err)
		return outcome, err
	}

	// Действие «Забыть» локально: не обращается ни к qBittorrent, ни к файловой системе.
	if command.Action == domain.HistoryActionForget {
		return s.executeForget(ctx, command)
	}

	agg, err := s.loadCompleted(ctx, command.Key)
	if err != nil {
		s.logFailure(ctx, command.Key, command.Action, "load", err)
		return outcome, err
	}
	if agg.Summary.Revision != command.Revision {
		revErr := fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "revision_check", revErr)
		return outcome, revErr
	}
	if applyErr := checkActionApplicability(command.Action, &agg.Summary); applyErr != nil {
		s.logFailure(ctx, command.Key, command.Action, "applicability_check", applyErr)
		return outcome, applyErr
	}

	lockedHash := agg.Summary.TorrentHash
	release, err := s.guard.Lock(ctx, lockedHash)
	if err != nil {
		lockErr := fmt.Errorf("lock torrent mutation: %w", err)
		s.logFailure(ctx, command.Key, command.Action, "lock", lockErr)
		return outcome, lockErr
	}
	defer release()

	// Повторная проверка агрегата, ревизии и применимости под блокировкой (защита от TOCTOU).
	agg, err = s.loadCompleted(ctx, command.Key)
	if err != nil {
		s.logFailure(ctx, command.Key, command.Action, "load_locked", err)
		return outcome, err
	}
	if agg.Summary.Revision != command.Revision || agg.Summary.TorrentHash != lockedHash {
		revErr := fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "revision_check_locked", revErr)
		return outcome, revErr
	}
	if applyErr := checkActionApplicability(command.Action, &agg.Summary); applyErr != nil {
		s.logFailure(ctx, command.Key, command.Action, "applicability_check_locked", applyErr)
		return outcome, applyErr
	}

	switch command.Action {
	case domain.HistoryActionDelete:
		return s.executeDeleteAll(ctx, command, agg)
	case domain.HistoryActionDeleteRemuxFiles:
		return s.executeDeleteRemuxOnly(ctx, command, agg)
	default:
		actErr := fmt.Errorf("%w: %q", domain.ErrHistoryActionNotAllowed, command.Action)
		s.logFailure(ctx, command.Key, command.Action, "validation", actErr)
		return outcome, actErr
	}
}

// executeForget удаляет только запись истории без внешних эффектов.
func (s *Service) executeForget(ctx context.Context, command domain.HistoryCommand) (domain.HistoryOutcome, error) {
	outcome := domain.HistoryOutcome{
		Key:    command.Key,
		Action: command.Action,
	}
	agg, err := s.loadCompleted(ctx, command.Key)
	if err != nil {
		s.logFailure(ctx, command.Key, command.Action, "load", err)
		return outcome, err
	}
	if agg.Summary.Revision != command.Revision {
		revErr := fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "revision_check", revErr)
		return outcome, revErr
	}

	// Блокировка по хешу нужна даже для локального действия: выполняется удаление записи.
	lockedHash := agg.Summary.TorrentHash
	release, err := s.guard.Lock(ctx, lockedHash)
	if err != nil {
		lockErr := fmt.Errorf("lock torrent mutation: %w", err)
		s.logFailure(ctx, command.Key, command.Action, "lock", lockErr)
		return outcome, lockErr
	}
	defer release()

	// Повторная проверка под блокировкой (защита от TOCTOU).
	agg, err = s.loadCompleted(ctx, command.Key)
	if err != nil {
		s.logFailure(ctx, command.Key, command.Action, "load_locked", err)
		return outcome, err
	}
	if agg.Summary.Revision != command.Revision || agg.Summary.TorrentHash != lockedHash {
		revErr := fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, command.Key)
		s.logFailure(ctx, command.Key, command.Action, "revision_check_locked", revErr)
		return outcome, revErr
	}

	if err := s.repo.RemoveCompleted(ctx, command.Key, command.Revision); err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepHistoryDelete,
			Outcome: domain.HistoryStepError,
			Target:  command.Key.String(),
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "history_delete", err)
		return outcome, fmt.Errorf("forget history entry %s: %w", command.Key, err)
	}
	outcome.HistoryRemoved = true
	outcome.AddStep(domain.HistoryStep{
		Kind:    domain.HistoryStepHistoryDelete,
		Outcome: domain.HistoryStepDone,
		Target:  command.Key.String(),
	})
	return outcome, nil
}

// executeDeleteAll удаляет загрузку qBittorrent вместе с файлами, затем зачищает
// зарегистрированные внешние файлы приложения и удаляет запись истории.
func (s *Service) executeDeleteAll(
	ctx context.Context,
	command domain.HistoryCommand,
	agg *domain.CompletedEnrichment,
) (domain.HistoryOutcome, error) {
	outcome := domain.HistoryOutcome{Key: command.Key, Action: command.Action}

	scopes, err := buildCleanupScopes(agg)
	if err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepFileCleanup,
			Outcome: domain.HistoryStepError,
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "scope_build", err)
		return outcome, err
	}
	if len(scopes) > 0 {
		if inspectErr := s.cleanup.InspectPathsAllowMismatch(ctx, scopes); inspectErr != nil {
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepFileCleanup,
				Outcome: domain.HistoryStepError,
				Message: inspectErr.Error(),
			})
			s.logFailure(ctx, command.Key, command.Action, "inspect_paths", inspectErr)
			return outcome, inspectErr
		}
	}

	if agg.Summary.TorrentHash == "" {
		hashErr := fmt.Errorf("%w: empty torrent hash for %s", domain.ErrHistoryReportCorrupted, command.Key)
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepError,
			Message: hashErr.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "torrent_inspect", hashErr)
		return outcome, hashErr
	}

	// 1. Проверка наличия загрузки по хешу среди всех загрузок.
	view, err := s.torrents.Inspect(ctx, agg.Summary.TorrentHash)
	if err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepError,
			Target:  agg.Summary.TorrentHash,
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "torrent_inspect", err)
		return outcome, err
	}
	if !view.Present {
		addWarningUnique(&outcome, warnTorrentAbsent)
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepAlreadyAbsent,
			Target:  agg.Summary.TorrentHash,
			Message: "torrent already absent",
		})
	} else {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepDone,
			Target:  agg.Summary.TorrentHash,
		})
		// 2. Удаление раздачи с файлами: успешный ответ sufficient без проверки диска.
		if err := s.torrents.DeleteWithFiles(ctx, agg.Summary.TorrentHash); err != nil {
			step := domain.HistoryStep{
				Kind:    domain.HistoryStepTorrentDelete,
				Target:  agg.Summary.TorrentHash,
				Message: err.Error(),
			}
			switch {
			case errors.Is(err, domain.ErrHistoryTorrentAbsent):
				step.Outcome = domain.HistoryStepAlreadyAbsent
				addWarningUnique(&outcome, warnTorrentAbsent)
				outcome.AddStep(step)
			case errors.Is(err, domain.ErrHistoryTorrentOutcomeUnknown):
				step.Outcome = domain.HistoryStepUnknown
				outcome.AddStep(step)
				s.logFailure(ctx, command.Key, command.Action, "torrent_delete", err)
				return outcome, err
			default:
				step.Outcome = domain.HistoryStepError
				outcome.AddStep(step)
				s.logFailure(ctx, command.Key, command.Action, "torrent_delete", err)
				return outcome, err
			}
		} else {
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepTorrentDelete,
				Outcome: domain.HistoryStepDone,
				Target:  agg.Summary.TorrentHash,
			})
		}
	}

	// 3. Локальная зачистка зарегистрированных внешних файлов по областям.
	cleanupErr := s.runCleanup(ctx, &outcome, scopes)
	if cleanupErr != nil {
		return outcome, cleanupErr
	}

	// 4. Удаление записи истории при успешной зачистке.
	if err := s.repo.RemoveCompleted(ctx, command.Key, command.Revision); err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepHistoryDelete,
			Outcome: domain.HistoryStepError,
			Target:  command.Key.String(),
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "history_delete", err)
		return outcome, fmt.Errorf("remove history entry %s: %w", command.Key, err)
	}
	outcome.HistoryRemoved = true
	outcome.AddStep(domain.HistoryStep{
		Kind:    domain.HistoryStepHistoryDelete,
		Outcome: domain.HistoryStepDone,
		Target:  command.Key.String(),
	})
	return outcome, nil
}

// executeDeleteRemuxOnly удаляет только результаты переупаковки и снимает служебный
// тег с сохранённой исходной загрузки. Удаление загрузки не отправляется.
func (s *Service) executeDeleteRemuxOnly(
	ctx context.Context,
	command domain.HistoryCommand,
	agg *domain.CompletedEnrichment,
) (domain.HistoryOutcome, error) {
	outcome := domain.HistoryOutcome{Key: command.Key, Action: command.Action}

	scope, err := buildRemuxScope(agg)
	if err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepFileCleanup,
			Outcome: domain.HistoryStepError,
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "scope_build", err)
		return outcome, err
	}
	if inspectErr := s.cleanup.InspectPathsAllowMismatch(ctx, []domain.HistoryScope{*scope}); inspectErr != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepFileCleanup,
			Outcome: domain.HistoryStepError,
			Message: inspectErr.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "inspect_paths", inspectErr)
		return outcome, inspectErr
	}

	if agg.Summary.TorrentHash == "" {
		hashErr := fmt.Errorf("%w: empty torrent hash for %s", domain.ErrHistoryReportCorrupted, command.Key)
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepError,
			Message: hashErr.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "torrent_inspect", hashErr)
		return outcome, hashErr
	}

	// 1. Проверка исходной загрузки: наличие решает, снимается ли тег.
	view, err := s.torrents.Inspect(ctx, agg.Summary.TorrentHash)
	if err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepError,
			Target:  agg.Summary.TorrentHash,
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "torrent_inspect", err)
		return outcome, err
	}
	sourcePresent := view.Present
	if sourcePresent {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepDone,
			Target:  agg.Summary.TorrentHash,
		})
	} else {
		addWarningUnique(&outcome, warnSourceAbsent)
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTorrentInspect,
			Outcome: domain.HistoryStepAlreadyAbsent,
			Target:  agg.Summary.TorrentHash,
			Message: "source torrent already absent",
		})
	}

	// 2. Локальная зачистка результатов переупаковки в медиатеке.
	if err := s.cleanupSingle(ctx, &outcome, scope); err != nil {
		return outcome, err
	}

	// 3. Снятие служебного тега с сохранённой загрузки; при отсутствии исходника или пустого тега — пропуск.
	if sourcePresent {
		tag := remuxTag(agg)
		if tag == "" {
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepTagRemove,
				Outcome: domain.HistoryStepNotPerformed,
				Target:  agg.Summary.TorrentHash,
				Message: "remux tag is empty",
			})
		} else {
			if err := s.torrents.RemoveTag(ctx, agg.Summary.TorrentHash, tag); err != nil {
				outcome.AddStep(domain.HistoryStep{
					Kind:    domain.HistoryStepTagRemove,
					Outcome: domain.HistoryStepError,
					Target:  agg.Summary.TorrentHash,
					Message: err.Error(),
				})
				tagErr := fmt.Errorf("%w: %s: %w", domain.ErrHistoryTagRemoveFailed, agg.Summary.TorrentHash, err)
				s.logFailure(ctx, command.Key, command.Action, "tag_remove", tagErr)
				return outcome, tagErr
			}
			outcome.AddStep(domain.HistoryStep{
				Kind:    domain.HistoryStepTagRemove,
				Outcome: domain.HistoryStepDone,
				Target:  agg.Summary.TorrentHash,
			})
		}
	} else {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepTagRemove,
			Outcome: domain.HistoryStepNotPerformed,
			Target:  agg.Summary.TorrentHash,
			Message: "source torrent absent",
		})
	}

	// 4. Удаление записи истории.
	if err := s.repo.RemoveCompleted(ctx, command.Key, command.Revision); err != nil {
		outcome.AddStep(domain.HistoryStep{
			Kind:    domain.HistoryStepHistoryDelete,
			Outcome: domain.HistoryStepError,
			Target:  command.Key.String(),
			Message: err.Error(),
		})
		s.logFailure(ctx, command.Key, command.Action, "history_delete", err)
		return outcome, fmt.Errorf("remove history entry %s: %w", command.Key, err)
	}
	outcome.HistoryRemoved = true
	outcome.AddStep(domain.HistoryStep{
		Kind:    domain.HistoryStepHistoryDelete,
		Outcome: domain.HistoryStepDone,
		Target:  command.Key.String(),
	})
	return outcome, nil
}

// warnSourceAbsent — предупреждение исхода об отсутствии исходной загрузки.
const warnSourceAbsent = "source_torrent_absent"

// remuxTag возвращает имя служебного тега из факта записи с fallback на сводку.
func remuxTag(agg *domain.CompletedEnrichment) string {
	if agg.Fact.Tag != "" {
		return agg.Fact.Tag
	}
	return agg.Summary.RemuxTag
}

func addWarningUnique(outcome *domain.HistoryOutcome, warning string) {
	for _, existing := range outcome.Warnings {
		if existing == warning {
			return
		}
	}
	outcome.Warnings = append(outcome.Warnings, warning)
}

// runCleanup выполняет очистку всех областей и объединяет их шаги.
func (s *Service) runCleanup(ctx context.Context, outcome *domain.HistoryOutcome, scopes []domain.HistoryScope) error {
	for i := range scopes {
		if err := s.cleanupSingle(ctx, outcome, &scopes[i]); err != nil {
			return err
		}
	}
	return nil
}

// cleanupSingle выполняет очистку одной области, накапливая шаги, предупреждения и проблемные пути.
func (s *Service) cleanupSingle(
	ctx context.Context,
	outcome *domain.HistoryOutcome,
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
		wrapped := fmt.Errorf("%w: %w", domain.ErrHistoryCleanupFailed, err)
		s.logFailure(ctx, outcome.Key, outcome.Action, "file_cleanup", wrapped)
		return wrapped
	}
	return nil
}

// buildCleanupScopes группирует зарегистрированные внешние файлы по подтверждённым
// корням из факта. Артефакт, не покрытый областью факта, блокирует операцию:
// владение объектом не доказано.
func buildCleanupScopes(agg *domain.CompletedEnrichment) ([]domain.HistoryScope, error) {
	scopes := make([]domain.HistoryScope, 0, len(agg.Fact.Scopes))
	for i := range agg.Fact.Scopes {
		factScope := &agg.Fact.Scopes[i]
		if factScope.Root == "" {
			return nil, fmt.Errorf("%w: fact scope with empty root", domain.ErrHistoryScopeConflict)
		}
		scope := domain.HistoryScope{
			Root:        factScope.Root,
			MediaRoot:   factScope.MediaRoot,
			PrivateDirs: factScope.PrivateDirs,
			SharedPaths: factScope.SharedPaths,
		}
		scopes = append(scopes, scope)
	}

	var uncovered []string
	for i := range agg.Artifacts {
		artifact := &agg.Artifacts[i]
		if artifact.FilePath == "" {
			continue
		}
		idx, ok := scopeForPath(scopes, artifact.FilePath)
		if !ok {
			uncovered = append(uncovered, artifact.FilePath)
			continue
		}
		scope := &scopes[idx]
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path:     artifact.FilePath,
			Kind:     artifact.Kind,
			Identity: artifact.Identity,
		})
	}
	if len(uncovered) > 0 {
		return nil, fmt.Errorf("%w: artifacts outside confirmed scopes: %s",
			domain.ErrHistoryScopeConflict, strings.Join(uncovered, ", "))
	}
	return scopes, nil
}

// buildRemuxScope строит область очистки только результатов переупаковки:
// выборка включает remux-артефакты, а также созданные пост-действиями poster_file
// и nfo_file внутри подтверждённого корня медиатеки. Поддерживаются области с
// Root != MediaRoot; сохраняются частные каталоги внутри MediaRoot и общие пути,
// не смешивая пути из Root.
func buildRemuxScope(agg *domain.CompletedEnrichment) (*domain.HistoryScope, error) {
	mediaRoot := ""
	for i := range agg.Fact.Scopes {
		if scope := &agg.Fact.Scopes[i]; scope.MediaRoot != "" {
			mediaRoot = scope.MediaRoot
			break
		}
	}
	if mediaRoot == "" {
		return nil, fmt.Errorf("%w: fact has no confirmed media root", domain.ErrHistoryScopeConflict)
	}

	scope := domain.HistoryScope{Root: mediaRoot, MediaRoot: mediaRoot}
	scope.PrivateDirs, scope.SharedPaths = collectMediaRootDirs(agg.Fact.Scopes, mediaRoot)

	var uncovered []string
	for i := range agg.Artifacts {
		artifact := &agg.Artifacts[i]
		isRemux := domain.IsRemuxArtifact(artifact.Kind)
		isPostArtifact := artifact.Kind == domain.ArtifactPosterFile || artifact.Kind == domain.ArtifactNFOFile
		if !isRemux && !isPostArtifact {
			continue
		}
		if !withinRoot(mediaRoot, artifact.FilePath) {
			if isRemux {
				uncovered = append(uncovered, artifact.FilePath)
			}
			continue
		}
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path:     artifact.FilePath,
			Kind:     artifact.Kind,
			Identity: artifact.Identity,
		})
	}
	if len(scope.Paths) == 0 && len(uncovered) == 0 {
		return nil, fmt.Errorf("%w: no remux artifacts for %s", domain.ErrHistoryScopeConflict, agg.Summary.Key)
	}
	if len(uncovered) > 0 {
		return nil, fmt.Errorf("%w: remux artifacts outside confirmed media root: %s",
			domain.ErrHistoryScopeConflict, strings.Join(uncovered, ", "))
	}
	return &scope, nil
}

// collectMediaRootDirs собирает уникальные частные каталоги строго внутри mediaRoot
// и общие пути внутри (или равные) mediaRoot из matching-областей факта.
func collectMediaRootDirs(scopes []domain.HistoryScope, mediaRoot string) (privateDirs, sharedPaths []string) {
	cleanMediaRoot := filepath.Clean(mediaRoot)
	seenPrivate := make(map[string]struct{})
	seenShared := make(map[string]struct{})
	for i := range scopes {
		fs := &scopes[i]
		if fs.MediaRoot == "" || filepath.Clean(fs.MediaRoot) != cleanMediaRoot {
			continue
		}
		privateDirs = appendFilteredUnique(privateDirs, seenPrivate, fs.PrivateDirs, func(p string) bool {
			return withinRoot(mediaRoot, p)
		})
		sharedPaths = appendFilteredUnique(sharedPaths, seenShared, fs.SharedPaths, func(p string) bool {
			return withinRoot(mediaRoot, p) || filepath.Clean(p) == cleanMediaRoot
		})
	}
	return privateDirs, sharedPaths
}

func appendFilteredUnique(dst []string, seen map[string]struct{}, items []string, keep func(string) bool) []string {
	for _, item := range items {
		if !keep(item) {
			continue
		}
		clean := filepath.Clean(item)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		dst = append(dst, item)
	}
	return dst
}

// scopeForPath находит область, чей подтверждённый корень содержит путь.
func scopeForPath(scopes []domain.HistoryScope, path string) (int, bool) {
	best := -1
	bestLen := 0
	for i := range scopes {
		if withinRoot(scopes[i].Root, path) {
			if l := len(scopes[i].Root); l > bestLen {
				best = i
				bestLen = l
			}
		}
	}
	return best, best >= 0
}

// withinRoot сообщает, что путь находится строго внутри корня без выхода за его границы.
func withinRoot(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
