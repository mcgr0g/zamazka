package downloads

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"zamazka/internal/domain"
)

type artifactSummary struct {
	names        []string
	skippedCount int
	scopes       []domain.HistoryScope
}

func (s *Service) collectAnimeRemuxArtifacts(ctx context.Context, hash string) (artifactSummary, error) {
	if s.history == nil {
		return artifactSummary{}, nil
	}

	ownArts, err := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, hash)
	if err != nil {
		return artifactSummary{}, fmt.Errorf("list external artifacts for %s: %w", hash, err)
	}
	if len(ownArts) == 0 {
		return artifactSummary{}, nil
	}

	rawOwners, err := s.history.ListAnimeTargetPathOwners(ctx, hash)
	if err != nil {
		return artifactSummary{}, fmt.Errorf("list anime target path owners for %s: %w", hash, err)
	}

	foreignKeys := buildForeignArtifactKeys(rawOwners, hash)
	return buildArtifactSummary(ownArts, foreignKeys), nil
}

func buildForeignArtifactKeys(rawOwners map[string]string, selfHash string) map[string]struct{} {
	foreignKeys := make(map[string]struct{}, len(rawOwners))
	for rawPath, ownerHash := range rawOwners {
		if ownerHash == "" || ownerHash == selfHash {
			continue
		}
		foreignKeys[normalizeArtifactPathKey(rawPath)] = struct{}{}
	}
	return foreignKeys
}

func buildArtifactSummary(ownArts []domain.ExternalArtifact, foreignKeys map[string]struct{}) artifactSummary {
	byRoot := make(map[string]*domain.HistoryScope)
	var names []string
	var skippedCount int

	for i := range ownArts {
		art := ownArts[i]
		if !isRemuxArtifactKind(art.Kind) {
			continue
		}
		cleaned := filepath.Clean(strings.TrimSpace(art.FilePath))
		if cleaned == "." || cleaned == "" {
			continue
		}
		if _, isForeign := foreignKeys[normalizeArtifactPathKey(cleaned)]; isForeign {
			skippedCount++
			continue
		}
		if addArtifactToScopes(byRoot, cleaned, art.Kind, art.Identity, foreignKeys) {
			names = append(names, filepath.Base(cleaned))
		}
	}

	sort.Strings(names)
	return artifactSummary{
		names:        names,
		skippedCount: skippedCount,
		scopes:       sortedHistoryScopes(byRoot),
	}
}

func isRemuxArtifactKind(kind domain.ExternalArtifactKind) bool {
	return kind == domain.ArtifactRemuxEpisode ||
		kind == domain.ArtifactRemuxPoster ||
		kind == domain.ArtifactRemuxExtra
}

func addArtifactToScopes(
	byRoot map[string]*domain.HistoryScope,
	cleanedPath string,
	kind domain.ExternalArtifactKind,
	identity domain.FileIdentity,
	foreignKeys map[string]struct{},
) bool {
	root, privateDirs, ok := artifactRootAndPrivateDirs(cleanedPath, kind)
	if !ok {
		return false
	}
	scope, exists := byRoot[root]
	if !exists {
		scope = &domain.HistoryScope{
			Root:      root,
			MediaRoot: root,
		}
		byRoot[root] = scope
	}
	scope.Paths = append(scope.Paths, domain.HistoryPath{
		Path:     cleanedPath,
		Kind:     kind,
		Identity: identity,
	})
	for _, d := range privateDirs {
		if !containsString(scope.PrivateDirs, d) && !isDirSharedByOther(d, foreignKeys) {
			scope.PrivateDirs = append(scope.PrivateDirs, d)
		}
	}
	return true
}

func sortedHistoryScopes(byRoot map[string]*domain.HistoryScope) []domain.HistoryScope {
	roots := make([]string, 0, len(byRoot))
	for r := range byRoot {
		roots = append(roots, r)
	}
	sort.Strings(roots)

	scopes := make([]domain.HistoryScope, 0, len(roots))
	for _, r := range roots {
		sc := byRoot[r]
		sort.Slice(sc.Paths, func(i, j int) bool { return sc.Paths[i].Path < sc.Paths[j].Path })
		sort.Strings(sc.PrivateDirs)
		scopes = append(scopes, *sc)
	}
	return scopes
}

func artifactRootAndPrivateDirs(filePath string, kind domain.ExternalArtifactKind) (root string, privateDirs []string, ok bool) {
	cleanPath := filepath.Clean(filePath)
	var seasonDir string
	if kind == domain.ArtifactRemuxExtra {
		extrasDir := filepath.Dir(cleanPath)
		seasonDir = filepath.Dir(extrasDir)
		privateDirs = append(privateDirs, extrasDir)
	} else {
		seasonDir = filepath.Dir(cleanPath)
	}

	titleDir := filepath.Dir(seasonDir)
	root = filepath.Dir(titleDir)
	if root == "" || root == "." || titleDir == root || seasonDir == titleDir {
		return "", nil, false
	}

	privateDirs = append(privateDirs, seasonDir, titleDir)
	return root, privateDirs, true
}

func normalizeArtifactPathKey(p string) string {
	return filepath.ToSlash(filepath.Clean(strings.TrimSpace(p)))
}

func isDirSharedByOther(dir string, foreignKeys map[string]struct{}) bool {
	prefix := normalizeArtifactPathKey(dir) + "/"
	for fk := range foreignKeys {
		if strings.HasPrefix(fk, prefix) {
			return true
		}
	}
	return false
}

func containsString(items []string, target string) bool {
	for i := range items {
		if items[i] == target {
			return true
		}
	}
	return false
}
