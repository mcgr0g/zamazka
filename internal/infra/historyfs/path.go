package historyfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

// pathWithin сообщает, что path совпадает с base или находится внутри него.
func pathWithin(path, base string) bool {
	if base == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanBase := filepath.Clean(base)
	if cleanPath == cleanBase {
		return true
	}
	rel, err := filepath.Rel(cleanBase, cleanPath)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// relativeWithin возвращает путь относительно root; ok ложно для выхода за корень.
func relativeWithin(root, path string) (string, bool) {
	cleanRoot := filepath.Clean(root)
	cleanPath := filepath.Clean(path)
	rel, err := filepath.Rel(cleanRoot, cleanPath)
	if err != nil || filepath.IsAbs(rel) {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// isProtectedPath сообщает, что путь является корнем области, корнем медиатеки
// или общим путём, который нельзя удалять.
func isProtectedPath(scope *domain.HistoryScope, path string) bool {
	clean := filepath.Clean(path)
	if clean == filepath.Clean(scope.Root) {
		return true
	}
	if scope.MediaRoot != "" && clean == filepath.Clean(scope.MediaRoot) {
		return true
	}
	for i := range scope.SharedPaths {
		if clean == filepath.Clean(scope.SharedPaths[i]) {
			return true
		}
	}
	return false
}

// isSharedPath сообщает, что путь совпадает с общим или находится внутри него.
func isSharedPath(scope *domain.HistoryScope, path string) bool {
	for i := range scope.SharedPaths {
		if pathWithin(path, scope.SharedPaths[i]) {
			return true
		}
	}
	return false
}

// observePath проверяет один зарегистрированный путь без переходов по символическим ссылкам.
func observePath(
	root *os.Root,
	scope *domain.HistoryScope,
	path *domain.HistoryPath,
	requireIdentity bool,
) domain.HistoryPathEvidence {
	evidence := domain.HistoryPathEvidence{
		Path: path.Path,
		Kind: path.Kind,
	}
	rel, ok := relativeWithin(scope.Root, path.Path)
	if !ok || rel == "." {
		evidence.State = domain.HistoryPathOutsideRoot
		if rel == "." {
			evidence.State = domain.HistoryPathShared
		}
		return evidence
	}
	if isProtectedPath(scope, path.Path) {
		evidence.State = domain.HistoryPathShared
		return evidence
	}
	info, state, detail := inspectComponents(root, rel)
	if state != "" {
		evidence.State = state
		evidence.Detail = detail
		return evidence
	}
	if info.IsDir() {
		evidence.State = domain.HistoryPathMismatch
		evidence.Detail = "registered path is a directory"
		return evidence
	}
	identity := identityFromInfo(info)
	evidence.Identity = identity
	if path.Identity.IsZero() {
		if requireIdentity {
			evidence.State = domain.HistoryPathMismatch
			evidence.Detail = "identity not recorded"
			return evidence
		}
		evidence.State = domain.HistoryPathPresent
		return evidence
	}
	if requireIdentity && !path.Identity.Matches(identity) {
		evidence.State = domain.HistoryPathMismatch
		evidence.Detail = "identity changed"
		return evidence
	}
	evidence.State = domain.HistoryPathPresent
	return evidence
}

// inspectComponents обходит компоненты относительного пути, не следуя по символическим ссылкам.
// Возвращает FileInfo последнего компонента либо состояние отсутствия/отказа/конфликта.
func inspectComponents(root *os.Root, rel string) (info os.FileInfo, state domain.HistoryPathState, detail string) {
	parts := strings.Split(rel, string(filepath.Separator))
	current := ""
	var last os.FileInfo
	for i := range parts {
		if current == "" {
			current = parts[i]
		} else {
			current = filepath.Join(current, parts[i])
		}
		info, err := root.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, domain.HistoryPathAbsent, ""
			}
			if errors.Is(err, fs.ErrPermission) {
				return nil, domain.HistoryPathAccessDenied, err.Error()
			}
			return nil, domain.HistoryPathMismatch, "inspect path component"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, domain.HistoryPathMismatch, "symbolic link is not allowed"
		}
		if i < len(parts)-1 && !info.IsDir() {
			return nil, domain.HistoryPathMismatch, "ancestor is not a directory"
		}
		last = info
	}
	return last, "", ""
}

// inspectPrivateDir проверяет каталог без переходов по символическим ссылкам.
func inspectPrivateDir(root *os.Root, rel string) (state domain.HistoryPathState, detail string) {
	parts := strings.Split(rel, string(filepath.Separator))
	current := ""
	for i := range parts {
		if current == "" {
			current = parts[i]
		} else {
			current = filepath.Join(current, parts[i])
		}
		info, err := root.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return domain.HistoryPathAbsent, ""
			}
			if errors.Is(err, fs.ErrPermission) {
				return domain.HistoryPathAccessDenied, err.Error()
			}
			return domain.HistoryPathMismatch, "inspect directory component"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return domain.HistoryPathMismatch, "symbolic link is not allowed"
		}
		if !info.IsDir() {
			return domain.HistoryPathMismatch, "registered private path is not a directory"
		}
	}
	return domain.HistoryPathPresent, ""
}
