package historyfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zamazka/internal/domain"
)

const messageAlreadyAbsent = "already absent"

// Cleaner проверяет принадлежность зарегистрированных внешних файлов
// и выполняет точечную очистку относительно подтверждённого корня.
type Cleaner struct{}

// New создаёт проверяющий и очищающий адаптер файловой системы.
func New() *Cleaner {
	return &Cleaner{}
}

// Capture фиксирует наблюдаемую идентичность и состояние путей области.
// Возвращает доменную проекцию всей области, чтобы вызывающий слой не импортировал
// инфраструктурные типы; поддерживается несколько зарегистрированных путей.
func (*Cleaner) Capture(
	ctx context.Context,
	scope *domain.HistoryScope,
) (domain.HistoryPathEvidenceSet, error) {
	return observeScope(ctx, scope, false, "capture history scope")
}

// Verify проверяет пути без переходов по символическим ссылкам и сверяет
// зафиксированную идентичность каждого зарегистрированного объекта.
func (*Cleaner) Verify(
	ctx context.Context,
	scope *domain.HistoryScope,
) (domain.HistoryPathEvidenceSet, error) {
	return observeScope(ctx, scope, true, "verify history scope")
}

func observeScope(
	ctx context.Context,
	scope *domain.HistoryScope,
	requireIdentity bool,
	op string,
) (domain.HistoryPathEvidenceSet, error) {
	if err := ctx.Err(); err != nil {
		return domain.HistoryPathEvidenceSet{}, fmt.Errorf("%s: %w", op, err)
	}
	if scope == nil {
		return domain.HistoryPathEvidenceSet{}, fmt.Errorf("%w: scope is nil", domain.ErrHistoryCleanupFailed)
	}
	root, err := os.OpenRoot(scope.Root)
	if err != nil {
		return domain.HistoryPathEvidenceSet{}, fmt.Errorf(
			"%w: open root %q: %w", domain.ErrHistoryCleanupFailed, scope.Root, err,
		)
	}
	defer func() { _ = root.Close() }()

	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		if err := ctx.Err(); err != nil {
			return domain.HistoryPathEvidenceSet{}, fmt.Errorf("%s: %w", op, err)
		}
		items = append(items, observePath(root, scope, &scope.Paths[i], requireIdentity))
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

// InspectPaths проверяет область до мутаций и классифицирует недопустимые пути.
func (*Cleaner) InspectPaths(ctx context.Context, scopes []domain.HistoryScope) error {
	return inspectScopes(ctx, scopes, true)
}

// InspectPathsAllowMismatch проверяет область до мутаций без строгой сверки FileIdentity,
// но сохраняет защиту от отказов доступа, символических ссылок, общих путей и выхода за корень.
func (*Cleaner) InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error {
	return inspectScopes(ctx, scopes, false)
}

func inspectScopes(ctx context.Context, scopes []domain.HistoryScope, requireIdentity bool) error {
	var errs []error
	for i := range scopes {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("inspect history scopes: %w", err)
		}
		errs = append(errs, inspectScope(ctx, &scopes[i], requireIdentity)...)
	}
	return errors.Join(errs...)
}

func inspectScope(ctx context.Context, scope *domain.HistoryScope, requireIdentity bool) []error {
	if scope == nil {
		return []error{fmt.Errorf("%w: scope is nil", domain.ErrHistoryCleanupFailed)}
	}
	root, err := os.OpenRoot(scope.Root)
	if err != nil {
		if !requireIdentity && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return []error{fmt.Errorf("%w: open root %q: %w", domain.ErrHistoryCleanupFailed, scope.Root, err)}
	}
	defer func() { _ = root.Close() }()

	var errs []error
	for i := range scope.Paths {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("inspect history scope: %w", err))
			return errs
		}
		evidence := observePath(root, scope, &scope.Paths[i], requireIdentity)
		if stateErr := stateError(evidence.State, evidence.Path, evidence.Detail); stateErr != nil {
			errs = append(errs, stateErr)
		}
	}
	for i := range scope.PrivateDirs {
		dir := scope.PrivateDirs[i]
		rel, ok := relativeWithin(scope.Root, dir)
		if !ok {
			errs = append(errs, fmt.Errorf("%w: %s", domain.ErrHistoryScopeOutsideRoot, dir))
			continue
		}
		if rel == "." || isProtectedPath(scope, dir) || isSharedPath(scope, dir) {
			continue
		}
		state, detail := inspectPrivateDir(root, rel)
		if stateErr := stateError(state, dir, detail); stateErr != nil {
			errs = append(errs, stateErr)
		}
	}
	return errs
}

// cleanupState накапливает шаги и проблемные пути текущей очистки.
type cleanupState struct {
	steps        []domain.HistoryStep
	problemPaths []string
}

// Cleanup повторяет проверку принадлежности и точечно удаляет зарегистрированные
// файлы и пустые частные каталоги относительно открытого корня.
// Возвращает шаги операции; частичный сбой оформляется domain.HistoryCleanupError.
func (*Cleaner) Cleanup(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	return cleanupScope(ctx, scope, true)
}

// CleanupAllowMismatch удаляет зарегистрированные файлы и пустые частные каталоги без строгой
// сверки FileIdentity, сохраняя защиту от символических ссылок, общих путей и выхода за корень.
func (*Cleaner) CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	return cleanupScope(ctx, scope, false)
}

func cleanupScope(ctx context.Context, scope *domain.HistoryScope, requireIdentity bool) ([]domain.HistoryStep, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("cleanup history scope: %w", err)
	}
	if scope == nil {
		return nil, fmt.Errorf("%w: scope is nil", domain.ErrHistoryCleanupFailed)
	}
	root, err := os.OpenRoot(scope.Root)
	if err != nil {
		if !requireIdentity && errors.Is(err, fs.ErrNotExist) {
			steps := make([]domain.HistoryStep, 0, len(scope.Paths))
			for i := range scope.Paths {
				steps = append(steps, domain.HistoryStep{
					Kind:    domain.HistoryStepFileCleanup,
					Target:  scope.Paths[i].Path,
					Outcome: domain.HistoryStepAlreadyAbsent,
					Message: messageAlreadyAbsent,
				})
			}
			return steps, nil
		}
		return nil, fmt.Errorf("%w: open root %q: %w", domain.ErrHistoryCleanupFailed, scope.Root, err)
	}
	defer func() { _ = root.Close() }()

	var state cleanupState
	var errs []error
	errs = append(errs, cleanupPaths(ctx, root, scope, &state, requireIdentity)...)
	dirs := sortedPrivateDirs(scope.PrivateDirs)
	for i := range dirs {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("cleanup history scope: %w", err))
			break
		}
		errs = append(errs, cleanupPrivateDir(root, scope, dirs[i], &state)...)
	}
	if len(errs) > 0 {
		return state.steps, &domain.HistoryCleanupError{
			ProblemPaths: state.problemPaths,
			Err:          errors.Join(errs...),
		}
	}
	return state.steps, nil
}

func (s *cleanupState) add(step domain.HistoryStep) {
	s.steps = append(s.steps, step)
}

func (s *cleanupState) problem(step domain.HistoryStep, path string) {
	s.steps = append(s.steps, step)
	s.problemPaths = append(s.problemPaths, path)
}

func cleanupPaths(
	ctx context.Context,
	root *os.Root,
	scope *domain.HistoryScope,
	state *cleanupState,
	requireIdentity bool,
) []error {
	var errs []error
	for i := range scope.Paths {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("cleanup history scope: %w", err))
			return errs
		}
		path := &scope.Paths[i]
		evidence := observePath(root, scope, path, requireIdentity)
		step, pathErr := cleanupPath(root, scope, path, &evidence)
		if pathErr != nil {
			state.problem(step, path.Path)
			errs = append(errs, pathErr)
			continue
		}
		state.add(step)
	}
	return errs
}

func cleanupPath(
	root *os.Root,
	scope *domain.HistoryScope,
	path *domain.HistoryPath,
	evidence *domain.HistoryPathEvidence,
) (domain.HistoryStep, error) {
	step := domain.HistoryStep{Kind: domain.HistoryStepFileCleanup, Target: path.Path}
	switch evidence.State {
	case domain.HistoryPathPresent:
		rel, ok := relativeWithin(scope.Root, path.Path)
		if !ok {
			step.Outcome = domain.HistoryStepNotPerformed
			return step, fmt.Errorf("%w: %s", domain.ErrHistoryScopeOutsideRoot, path.Path)
		}
		if err := root.Remove(rel); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				step.Outcome = domain.HistoryStepAlreadyAbsent
				step.Message = messageAlreadyAbsent
				return step, nil
			}
			step.Outcome = domain.HistoryStepError
			step.Message = err.Error()
			return step, fmt.Errorf("%w: remove %s: %w", domain.ErrHistoryCleanupFailed, path.Path, err)
		}
		step.Outcome = domain.HistoryStepDone
		return step, nil
	case domain.HistoryPathAbsent:
		step.Outcome = domain.HistoryStepAlreadyAbsent
		step.Message = messageAlreadyAbsent
		return step, nil
	case domain.HistoryPathAccessDenied:
		step.Outcome = domain.HistoryStepError
		step.Message = evidence.Detail
		return step, fmt.Errorf("%w: access denied: %s", domain.ErrHistoryCleanupFailed, path.Path)
	default:
		sentinel := domain.ErrHistoryScopeConflict
		if evidence.State == domain.HistoryPathOutsideRoot {
			sentinel = domain.ErrHistoryScopeOutsideRoot
		}
		step.Outcome = domain.HistoryStepNotPerformed
		step.Message = string(evidence.State)
		return step, fmt.Errorf("%w: %s (%s)", sentinel, path.Path, evidence.State)
	}
}

func stateError(state domain.HistoryPathState, path, detail string) error {
	switch state {
	case domain.HistoryPathOutsideRoot:
		return fmt.Errorf("%w: %s", domain.ErrHistoryScopeOutsideRoot, path)
	case domain.HistoryPathMismatch, domain.HistoryPathShared:
		if detail == "" {
			return fmt.Errorf("%w: %s (%s)", domain.ErrHistoryScopeConflict, path, state)
		}
		return fmt.Errorf("%w: %s (%s: %s)", domain.ErrHistoryScopeConflict, path, state, detail)
	case domain.HistoryPathAccessDenied:
		return fmt.Errorf("%w: access denied: %s (%s)", domain.ErrHistoryCleanupFailed, path, detail)
	default:
		return nil
	}
}

func cleanupPrivateDir(
	root *os.Root,
	scope *domain.HistoryScope,
	dir string,
	state *cleanupState,
) []error {
	step := domain.HistoryStep{Kind: domain.HistoryStepDirCleanup, Target: dir}
	rel, ok := relativeWithin(scope.Root, dir)
	if !ok {
		step.Outcome = domain.HistoryStepNotPerformed
		step.Message = "outside root"
		state.problem(step, dir)
		return []error{fmt.Errorf("%w: %s", domain.ErrHistoryScopeOutsideRoot, dir)}
	}
	if rel == "." || isProtectedPath(scope, dir) || isSharedPath(scope, dir) {
		step.Outcome = domain.HistoryStepNotPerformed
		step.Message = "protected directory skipped"
		state.add(step)
		return nil
	}
	dirState, detail := inspectPrivateDir(root, rel)
	switch dirState {
	case domain.HistoryPathAbsent:
		step.Outcome = domain.HistoryStepAlreadyAbsent
		step.Message = messageAlreadyAbsent
		state.add(step)
		return nil
	case domain.HistoryPathAccessDenied:
		step.Outcome = domain.HistoryStepError
		step.Message = detail
		state.problem(step, dir)
		return []error{fmt.Errorf("%w: access denied: %s", domain.ErrHistoryCleanupFailed, dir)}
	case domain.HistoryPathMismatch:
		step.Outcome = domain.HistoryStepNotPerformed
		step.Message = detail
		state.problem(step, dir)
		return []error{fmt.Errorf("%w: %s (%s)", domain.ErrHistoryScopeConflict, dir, detail)}
	}

	empty, err := directoryEmpty(root, rel)
	if err != nil {
		step.Outcome = domain.HistoryStepError
		step.Message = err.Error()
		state.problem(step, dir)
		return []error{fmt.Errorf("%w: inspect directory %s: %w", domain.ErrHistoryCleanupFailed, dir, err)}
	}
	if !empty {
		step.Outcome = domain.HistoryStepNotPerformed
		step.Message = "directory not empty"
		state.add(step)
		return nil
	}
	if err := root.Remove(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			step.Outcome = domain.HistoryStepAlreadyAbsent
			step.Message = messageAlreadyAbsent
			state.add(step)
			return nil
		}
		step.Outcome = domain.HistoryStepError
		step.Message = err.Error()
		state.problem(step, dir)
		return []error{fmt.Errorf("%w: remove directory %s: %w", domain.ErrHistoryCleanupFailed, dir, err)}
	}
	step.Outcome = domain.HistoryStepDone
	state.add(step)
	return nil
}

func directoryEmpty(root *os.Root, rel string) (bool, error) {
	dir, err := root.Open(rel)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return len(entries) == 0, nil
}

// sortedPrivateDirs возвращает уникальные частные каталоги от самых глубоких к корню.
func sortedPrivateDirs(dirs []string) []string {
	unique := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for i := range dirs {
		clean := filepath.Clean(dirs[i])
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		unique = append(unique, clean)
	}
	sort.SliceStable(unique, func(i, j int) bool {
		di := strings.Count(unique[i], string(filepath.Separator))
		dj := strings.Count(unique[j], string(filepath.Separator))
		if di != dj {
			return di > dj
		}
		return unique[i] > unique[j]
	})
	return unique
}
