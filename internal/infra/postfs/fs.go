package postfs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
)

const (
	// Права для общих медиафайлов и каталогов задаются с учётом umask процесса и default ACL на NAS.
	postDirPerms   = 0o777
	postFilePerms  = 0o666
	tempTokenBytes = 16
	tempFilePrefix = ".zamazka-tmp-"
	tempMovePrefix = ".zamazka-mv-"
	episodeNFOHead = `<?xml version="1.0" encoding="utf-8" standalone="yes"?>` + "\n"
)

// FS выполняет безопасные локальные файловые операции для пост-действий поверх os.Root.
type FS struct {
	cleaner *historyfs.Cleaner
}

// New создаёт адаптер файловых операций пост-действий.
func New() *FS {
	return &FS{cleaner: historyfs.New()}
}

// CheckFilesExist проверяет наличие каждого обычного файла внутри root без переходов по symlink
// и возвращает список отсутствующих путей. Если каталог root не существует, все пути возвращаются как missing.
func (*FS) CheckFilesExist(ctx context.Context, root string, paths []string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("check files exist: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
	}
	if len(paths) == 0 {
		return nil, nil
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			missing := make([]string, len(paths))
			copy(missing, paths)
			return missing, nil
		}
		return nil, fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
	}
	defer func() { _ = r.Close() }()

	var missing []string
	for i := range paths {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("check files exist: %w", err)
		}
		rel, err := safeFileRelPath(root, paths[i])
		if err != nil {
			return nil, err
		}
		info, err := inspectFileComponents(r, rel)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, paths[i])
				continue
			}
			return nil, err
		}
		if !info.Mode().IsRegular() {
			missing = append(missing, paths[i])
		}
	}
	return missing, nil
}

// PathExists проверяет существование пути внутри root без переходов по symlink на промежуточных компонентах.
func (*FS) PathExists(ctx context.Context, root, targetPath string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("check path exists: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return false, fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
	}
	rel, err := safeRelPath(root, targetPath)
	if err != nil {
		return false, err
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
	}
	defer func() { _ = r.Close() }()

	if rel == "." {
		return true, nil
	}
	if _, err := inspectPathComponentsAllowLeafSymlink(r, rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// WriteFileAtomic записывает файл атомарно внутри root через временный файл, Sync, Close и Rename,
// затем фиксирует FileIdentity через historyfs.Cleaner.Capture.
func (f *FS) WriteFileAtomic(
	ctx context.Context,
	root, targetPath string,
	content []byte,
) (domain.FileIdentity, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileIdentity{}, fmt.Errorf("write file atomic: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return domain.FileIdentity{}, fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
	}
	rel, err := safeFileRelPath(root, targetPath)
	if err != nil {
		return domain.FileIdentity{}, err
	}

	if err := writeAtomicInRoot(ctx, root, rel, targetPath, content); err != nil {
		return domain.FileIdentity{}, err
	}
	return f.captureIdentity(ctx, root, targetPath)
}

func writeAtomicInRoot(ctx context.Context, root, rel, targetPath string, content []byte) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
	}
	defer func() { _ = r.Close() }()

	parentRel := filepath.Dir(rel)
	if mkErr := mkdirAllInRoot(r, parentRel); mkErr != nil {
		return mkErr
	}

	if info, statErr := r.Lstat(rel); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: target is a symbolic link: %s", domain.ErrPostActionFilesystemFailed, targetPath)
		}
		if info.IsDir() {
			return fmt.Errorf("%w: target is a directory: %s", domain.ErrPostActionFilesystemFailed, targetPath)
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("%w: stat target %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, statErr)
	}

	token, err := randomHexToken(tempTokenBytes)
	if err != nil {
		return fmt.Errorf("%w: generate temp name: %w", domain.ErrPostActionFilesystemFailed, err)
	}
	tmpRel := joinRel(parentRel, tempFilePrefix+token)

	tmpFile, err := r.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, postFilePerms)
	if err != nil {
		return fmt.Errorf("%w: create temp file for %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}

	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = r.Remove(tmpRel)
		}
	}()

	if err := writeSyncClose(tmpFile, content, targetPath); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write file atomic: %w", err)
	}
	if err := r.Rename(tmpRel, rel); err != nil {
		return fmt.Errorf("%w: rename temp file to %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	cleanupTemp = false
	return nil
}

func writeSyncClose(file *os.File, content []byte, targetPath string) error {
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return fmt.Errorf("%w: write temp file for %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("%w: sync temp file for %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("%w: close temp file for %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	return nil
}

// WriteEpisodeNFO формирует UTF-8 XML <episodedetails> и атомарно записывает его внутри root.
func (f *FS) WriteEpisodeNFO(
	ctx context.Context,
	root, targetPath string,
	nfo *domain.EpisodeNFO,
) (domain.FileIdentity, error) {
	if err := ctx.Err(); err != nil {
		return domain.FileIdentity{}, fmt.Errorf("write episode nfo: %w", err)
	}
	content, err := marshalEpisodeNFO(nfo)
	if err != nil {
		return domain.FileIdentity{}, err
	}
	return f.WriteFileAtomic(ctx, root, targetPath, content)
}

type episodeDetailsXML struct {
	XMLName   xml.Name `xml:"episodedetails"`
	Title     string   `xml:"title"`
	ShowTitle string   `xml:"showtitle"`
	Season    int      `xml:"season"`
	Episode   int      `xml:"episode"`
}

func marshalEpisodeNFO(nfo *domain.EpisodeNFO) ([]byte, error) {
	if nfo == nil {
		return nil, fmt.Errorf("%w: episode nfo is nil", domain.ErrPostActionInvalidRequest)
	}
	payload := episodeDetailsXML{
		Title:     nfo.Title,
		ShowTitle: nfo.ShowTitle,
		Season:    nfo.Season,
		Episode:   nfo.Episode,
	}
	body, err := xml.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%w: marshal episode nfo: %w", domain.ErrPostActionFilesystemFailed, err)
	}
	out := make([]byte, 0, len(episodeNFOHead)+len(body)+1)
	out = append(out, episodeNFOHead...)
	out = append(out, body...)
	out = append(out, '\n')
	return out, nil
}

// RemoveFile удаляет обычный файл внутри root без переходов по symlink.
// Если root или файл уже отсутствует, возвращает alreadyAbsent=true, err=nil.
func (*FS) RemoveFile(ctx context.Context, root, targetPath string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("remove file: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return false, fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
	}
	rel, err := safeFileRelPath(root, targetPath)
	if err != nil {
		return false, err
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
	}
	defer func() { _ = r.Close() }()

	info, err := inspectFileComponents(r, rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, err
	}
	if info.IsDir() {
		return false, fmt.Errorf("%w: path is a directory: %s", domain.ErrPostActionFilesystemFailed, targetPath)
	}
	if err := r.Remove(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("%w: remove %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	return false, nil
}

type validatedMove struct {
	move   domain.PostActionFileMove
	srcRel string
	dstRel string
	noOp   bool
}

type renameStep struct {
	moveIdx int
	fromRel string
	toRel   string
	isStage bool
}

// RenameFiles безопасно переименовывает и перемещает файлы внутри root.
// До первого переименования проверяет наличие всех источников и отсутствие коллизий целей,
// поддерживает цепочки в топологическом порядке и циклы через двухфазный временный перенос.
func (f *FS) RenameFiles(
	ctx context.Context,
	root string,
	moves []domain.PostActionFileMove,
) ([]domain.PostActionMovedFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("rename files: %w", err)
	}
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
	}
	if len(moves) == 0 {
		return nil, nil
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
	}
	defer func() { _ = r.Close() }()

	validated, err := validateAndPrepareMoves(ctx, r, root, moves)
	if err != nil {
		return nil, err
	}

	steps, err := planRenameSteps(r, validated)
	if err != nil {
		return nil, err
	}

	return f.executeRenameSteps(ctx, r, root, validated, steps)
}

func validateAndPrepareMoves(
	ctx context.Context,
	r *os.Root,
	root string,
	moves []domain.PostActionFileMove,
) ([]validatedMove, error) {
	validated := make([]validatedMove, len(moves))
	seenSources := make(map[string]struct{}, len(moves))
	seenTargets := make(map[string]struct{}, len(moves))
	activeSources := make(map[string]struct{}, len(moves))
	sourceInfos := make([]os.FileInfo, len(moves))

	for i := range moves {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("validate rename moves: %w", err)
		}
		vm, srcInfo, err := validateMoveSource(r, root, &moves[i], seenSources, seenTargets)
		if err != nil {
			return nil, err
		}
		validated[i] = vm
		sourceInfos[i] = srcInfo
		if !vm.noOp {
			activeSources[vm.srcRel] = struct{}{}
		}
	}

	if err := validateAndMkdirTargets(ctx, r, validated, sourceInfos, activeSources); err != nil {
		return nil, err
	}
	return validated, nil
}

func validateMoveSource(
	r *os.Root,
	root string,
	move *domain.PostActionFileMove,
	seenSources, seenTargets map[string]struct{},
) (validatedMove, os.FileInfo, error) {
	srcRel, err := safeFileRelPath(root, move.SourcePath)
	if err != nil {
		return validatedMove{}, nil, err
	}
	dstRel, err := safeFileRelPath(root, move.TargetPath)
	if err != nil {
		return validatedMove{}, nil, err
	}
	if _, dup := seenSources[srcRel]; dup {
		return validatedMove{}, nil, fmt.Errorf("%w: duplicate source %q", domain.ErrPostActionInvalidRequest, move.SourcePath)
	}
	if _, dup := seenTargets[dstRel]; dup {
		return validatedMove{}, nil, fmt.Errorf("%w: duplicate target %q", domain.ErrPostActionTargetConflict, move.TargetPath)
	}
	seenSources[srcRel] = struct{}{}
	seenTargets[dstRel] = struct{}{}

	srcInfo, err := inspectFileComponents(r, srcRel)
	if err != nil {
		return validatedMove{}, nil, fmt.Errorf("source %q: %w", move.SourcePath, err)
	}
	if srcInfo.IsDir() {
		return validatedMove{}, nil, fmt.Errorf("%w: source is a directory: %s", domain.ErrPostActionFilesystemFailed, move.SourcePath)
	}

	return validatedMove{
		move:   *move,
		srcRel: srcRel,
		dstRel: dstRel,
		noOp:   srcRel == dstRel,
	}, srcInfo, nil
}

func validateAndMkdirTargets(
	ctx context.Context,
	r *os.Root,
	validated []validatedMove,
	sourceInfos []os.FileInfo,
	activeSources map[string]struct{},
) error {
	for i := range validated {
		if validated[i].noOp {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("validate rename targets: %w", err)
		}
		if err := validateTargetPath(r, &validated[i], sourceInfos[i], activeSources); err != nil {
			return err
		}
	}
	for i := range validated {
		if validated[i].noOp {
			continue
		}
		if err := mkdirAllInRoot(r, filepath.Dir(validated[i].dstRel)); err != nil {
			return err
		}
	}
	return nil
}

func validateTargetPath(
	r *os.Root,
	vm *validatedMove,
	srcInfo os.FileInfo,
	activeSources map[string]struct{},
) error {
	dstInfo, err := inspectFileComponents(r, vm.dstRel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("target %q: %w", vm.move.TargetPath, err)
	}
	if dstInfo.IsDir() {
		return fmt.Errorf("%w: target is a directory: %s", domain.ErrPostActionTargetConflict, vm.move.TargetPath)
	}
	if _, isOtherSource := activeSources[vm.dstRel]; isOtherSource {
		return nil
	}
	// На регистронезависимых ФС (например, APFS) переименование с изменением только регистра
	// ссылается на тот же самый файл.
	if strings.EqualFold(vm.srcRel, vm.dstRel) && os.SameFile(srcInfo, dstInfo) {
		return nil
	}
	return fmt.Errorf("%w: target already exists: %s", domain.ErrPostActionTargetConflict, vm.move.TargetPath)
}

func planRenameSteps(r *os.Root, validated []validatedMove) ([]renameStep, error) {
	occupiedBy := make(map[string]int, len(validated))
	currentLoc := make(map[int]string, len(validated))
	pending := make([]int, 0, len(validated))

	for i := range validated {
		if validated[i].noOp {
			continue
		}
		occupiedBy[validated[i].srcRel] = i
		currentLoc[i] = validated[i].srcRel
		pending = append(pending, i)
	}

	steps := make([]renameStep, 0, len(pending))
	for len(pending) > 0 {
		progressed := false
		nextPending := make([]int, 0, len(pending))
		for _, idx := range pending {
			dstRel := validated[idx].dstRel
			owner, occupied := occupiedBy[dstRel]
			if !occupied || owner == idx {
				fromRel := currentLoc[idx]
				steps = append(steps, renameStep{
					moveIdx: idx,
					fromRel: fromRel,
					toRel:   dstRel,
				})
				delete(occupiedBy, fromRel)
				delete(currentLoc, idx)
				progressed = true
				continue
			}
			nextPending = append(nextPending, idx)
		}
		pending = nextPending
		if progressed || len(pending) == 0 {
			continue
		}

		// Все оставшиеся шаги заблокированы циклом; выносим один элемент во временное имя,
		// чтобы разорвать цикл.
		breaker := pending[0]
		tmpRel, err := allocateTempMovePath(r, filepath.Dir(validated[breaker].dstRel), breaker)
		if err != nil {
			return nil, err
		}
		fromRel := currentLoc[breaker]
		steps = append(steps, renameStep{
			moveIdx: breaker,
			fromRel: fromRel,
			toRel:   tmpRel,
			isStage: true,
		})
		delete(occupiedBy, fromRel)
		currentLoc[breaker] = tmpRel
	}
	return steps, nil
}

func allocateTempMovePath(r *os.Root, dirRel string, idx int) (string, error) {
	token, err := randomHexToken(tempTokenBytes)
	if err != nil {
		return "", fmt.Errorf("%w: generate temp move name: %w", domain.ErrPostActionFilesystemFailed, err)
	}
	tmpRel := joinRel(dirRel, fmt.Sprintf("%s%s-%d", tempMovePrefix, token, idx))
	if _, err := r.Lstat(tmpRel); err == nil {
		return "", fmt.Errorf("%w: temp move path already exists: %s", domain.ErrPostActionFilesystemFailed, tmpRel)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: stat temp move path %q: %w", domain.ErrPostActionFilesystemFailed, tmpRel, err)
	}
	return tmpRel, nil
}

func (f *FS) executeRenameSteps(
	ctx context.Context,
	r *os.Root,
	root string,
	validated []validatedMove,
	steps []renameStep,
) ([]domain.PostActionMovedFile, error) {
	results := make([]domain.PostActionMovedFile, 0, len(validated))

	for i := range validated {
		if !validated[i].noOp {
			continue
		}
		if err := ctx.Err(); err != nil {
			return results, fmt.Errorf("rename files: %w", err)
		}
		identity, err := f.captureIdentity(ctx, root, validated[i].move.TargetPath)
		if err != nil {
			return results, err
		}
		results = append(results, domain.PostActionMovedFile{
			SourcePath: validated[i].move.SourcePath,
			TargetPath: validated[i].move.TargetPath,
			Kind:       validated[i].move.Kind,
			Identity:   identity,
		})
	}

	for i := range steps {
		if err := ctx.Err(); err != nil {
			return results, fmt.Errorf("rename files: %w", err)
		}
		step := steps[i]
		vm := &validated[step.moveIdx]
		if err := r.Rename(step.fromRel, step.toRel); err != nil {
			return results, fmt.Errorf(
				"%w: rename %q to %q: %w",
				domain.ErrPostActionFilesystemFailed,
				step.fromRel,
				step.toRel,
				err,
			)
		}
		if step.isStage {
			continue
		}
		identity, err := f.captureIdentity(ctx, root, vm.move.TargetPath)
		if err != nil {
			return results, err
		}
		results = append(results, domain.PostActionMovedFile{
			SourcePath: vm.move.SourcePath,
			TargetPath: vm.move.TargetPath,
			Kind:       vm.move.Kind,
			Identity:   identity,
		})
	}
	return results, nil
}

// RemoveEmptyDirs сортирует каталоги от самых глубоких к корню, пропускает сам root
// и удаляет через os.Root только пустые каталоги.
func (*FS) RemoveEmptyDirs(ctx context.Context, root string, dirs []string) []domain.PostActionDirCleanupResult {
	sorted := sortedDirsDeepestFirst(dirs)
	if len(sorted) == 0 {
		return nil
	}
	results := make([]domain.PostActionDirCleanupResult, 0, len(sorted))
	if err := ctx.Err(); err != nil {
		results = append(results, domain.PostActionDirCleanupResult{Dir: sorted[0], Err: err})
		return results
	}
	if strings.TrimSpace(root) == "" {
		err := fmt.Errorf("%w: root path is empty", domain.ErrPostActionFilesystemFailed)
		for i := range sorted {
			results = append(results, domain.PostActionDirCleanupResult{Dir: sorted[i], Err: err})
		}
		return results
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			for i := range sorted {
				results = append(results, domain.PostActionDirCleanupResult{Dir: sorted[i], AlreadyAbsent: true})
			}
			return results
		}
		openErr := fmt.Errorf("%w: open root %q: %w", domain.ErrPostActionFilesystemFailed, root, err)
		for i := range sorted {
			results = append(results, domain.PostActionDirCleanupResult{Dir: sorted[i], Err: openErr})
		}
		return results
	}
	defer func() { _ = r.Close() }()

	for i := range sorted {
		if err := ctx.Err(); err != nil {
			results = append(results, domain.PostActionDirCleanupResult{Dir: sorted[i], Err: err})
			break
		}
		results = append(results, removeEmptyDir(r, root, sorted[i]))
	}
	return results
}

func removeEmptyDir(r *os.Root, root, dir string) domain.PostActionDirCleanupResult {
	res := domain.PostActionDirCleanupResult{Dir: dir}
	rel, err := safeRelPath(root, dir)
	if err != nil {
		res.Err = err
		return res
	}
	if rel == "." {
		return res
	}
	if err = inspectDirComponents(r, rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			res.AlreadyAbsent = true
			return res
		}
		res.Err = err
		return res
	}
	empty, err := directoryEmpty(r, rel)
	if err != nil {
		res.Err = fmt.Errorf("%w: inspect directory %q: %w", domain.ErrPostActionFilesystemFailed, dir, err)
		return res
	}
	if !empty {
		res.NotEmpty = true
		return res
	}
	if err := r.Remove(rel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			res.AlreadyAbsent = true
			return res
		}
		res.Err = fmt.Errorf("%w: remove directory %q: %w", domain.ErrPostActionFilesystemFailed, dir, err)
		return res
	}
	res.Removed = true
	return res
}

func (f *FS) captureIdentity(ctx context.Context, root, targetPath string) (domain.FileIdentity, error) {
	evidence, err := f.cleaner.Capture(ctx, &domain.HistoryScope{
		Root:  root,
		Paths: []domain.HistoryPath{{Path: targetPath}},
	})
	if err != nil {
		return domain.FileIdentity{}, fmt.Errorf("%w: capture identity %q: %w", domain.ErrPostActionFilesystemFailed, targetPath, err)
	}
	if len(evidence.Items) != 1 || evidence.Items[0].State != domain.HistoryPathPresent {
		state := domain.HistoryPathState("")
		detail := ""
		if len(evidence.Items) == 1 {
			state = evidence.Items[0].State
			detail = evidence.Items[0].Detail
		}
		return domain.FileIdentity{}, fmt.Errorf(
			"%w: capture identity %q: state=%s %s",
			domain.ErrPostActionFilesystemFailed,
			targetPath,
			state,
			detail,
		)
	}
	return evidence.Items[0].Identity, nil
}

func safeFileRelPath(root, path string) (string, error) {
	rel, err := safeRelPath(root, path)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return "", fmt.Errorf("%w: path resolves to root: %s", domain.ErrPostActionFilesystemFailed, path)
	}
	return rel, nil
}

func safeRelPath(root, path string) (string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: invalid path %q", domain.ErrPostActionFilesystemFailed, path)
	}
	if hasParentTraversal(path) {
		return "", fmt.Errorf("%w: path traversal is not allowed: %s", domain.ErrPostActionFilesystemFailed, path)
	}
	cleanRoot := filepath.Clean(root)
	cleanPath := filepath.Clean(path)
	rel, err := filepath.Rel(cleanRoot, cleanPath)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path outside root: %s", domain.ErrPostActionFilesystemFailed, path)
	}
	return rel, nil
}

func hasParentTraversal(raw string) bool {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	parts := strings.Split(normalized, "/")
	for i := range parts {
		if parts[i] == ".." {
			return true
		}
	}
	return false
}

func inspectFileComponents(r *os.Root, rel string) (os.FileInfo, error) {
	return inspectComponents(r, rel, false, false)
}

func inspectPathComponentsAllowLeafSymlink(r *os.Root, rel string) (os.FileInfo, error) {
	return inspectComponents(r, rel, true, false)
}

func inspectDirComponents(r *os.Root, rel string) error {
	_, err := inspectComponents(r, rel, false, true)
	return err
}

func inspectComponents(r *os.Root, rel string, allowLeafSymlink, requireLeafDir bool) (os.FileInfo, error) {
	parts := strings.Split(rel, string(filepath.Separator))
	current := ""
	var last os.FileInfo
	for i := range parts {
		current = joinRel(current, parts[i])
		info, err := r.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: inspect %q: %w", domain.ErrPostActionFilesystemFailed, current, err)
		}
		isLeaf := i == len(parts)-1
		if info.Mode()&os.ModeSymlink != 0 && (!isLeaf || !allowLeafSymlink) {
			return nil, fmt.Errorf("%w: symbolic link is not allowed: %s", domain.ErrPostActionFilesystemFailed, current)
		}
		if !isLeaf && !info.IsDir() {
			return nil, fmt.Errorf("%w: ancestor is not a directory: %s", domain.ErrPostActionFilesystemFailed, current)
		}
		if isLeaf && requireLeafDir && !info.IsDir() {
			return nil, fmt.Errorf("%w: path is not a directory: %s", domain.ErrPostActionFilesystemFailed, current)
		}
		last = info
	}
	return last, nil
}

func mkdirAllInRoot(r *os.Root, relDir string) error {
	if relDir == "." || relDir == "" {
		return nil
	}
	parts := strings.Split(relDir, string(filepath.Separator))
	current := ""
	for i := range parts {
		if parts[i] == "" || parts[i] == "." {
			continue
		}
		current = joinRel(current, parts[i])
		info, err := r.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: symbolic link is not allowed: %s", domain.ErrPostActionFilesystemFailed, current)
			}
			if !info.IsDir() {
				return fmt.Errorf("%w: ancestor is not a directory: %s", domain.ErrPostActionFilesystemFailed, current)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: inspect directory %q: %w", domain.ErrPostActionFilesystemFailed, current, err)
		}
		if mkErr := r.Mkdir(current, postDirPerms); mkErr != nil {
			if !errors.Is(mkErr, fs.ErrExist) {
				return fmt.Errorf("%w: create directory %q: %w", domain.ErrPostActionFilesystemFailed, current, mkErr)
			}
			info, statErr := r.Lstat(current)
			if statErr != nil {
				return fmt.Errorf("%w: inspect created directory %q: %w", domain.ErrPostActionFilesystemFailed, current, statErr)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("%w: created path is not a regular directory: %s", domain.ErrPostActionFilesystemFailed, current)
			}
		}
	}
	return nil
}

func directoryEmpty(r *os.Root, rel string) (bool, error) {
	dir, err := r.Open(rel)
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

func sortedDirsDeepestFirst(dirs []string) []string {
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

func joinRel(parent, name string) string {
	if parent == "" || parent == "." {
		return name
	}
	return filepath.Join(parent, name)
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
