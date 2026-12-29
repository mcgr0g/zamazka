package animeprocessing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zamazka/internal/domain"
)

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
