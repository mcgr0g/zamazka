package animeprocessing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

type remuxOwnershipContext struct {
	ownEpKeys      map[string]struct{}
	ownPosterByKey map[string]domain.ExternalArtifact
	ownExtraByKey  map[string]domain.ExternalArtifact
	ownRemuxArts   []domain.ExternalArtifact
	foreignByKey   map[string]string
}

func (s *Service) prepareRemuxOwnershipAndAssets(
	ctx context.Context,
	hash, oldHash, targetDir string,
	checkpoint *domain.AnimeRemuxCheckpoint,
	built *remuxBuildPlan,
) ([]string, error) {
	ownCtx, err := s.loadRemuxOwnershipContext(ctx, hash, oldHash, checkpoint)
	if err != nil {
		return nil, err
	}
	if epErr := s.checkEpisodeTargetConflicts(hash, built, ownCtx.ownEpKeys, ownCtx.foreignByKey); epErr != nil {
		return nil, epErr
	}
	if extraErr := s.evaluateAndCheckExtras(hash, built, ownCtx.ownExtraByKey, ownCtx.foreignByKey); extraErr != nil {
		return nil, extraErr
	}
	posterWarning, err := s.evaluateAndCheckPoster(hash, targetDir, built, ownCtx.ownPosterByKey, ownCtx.foreignByKey)
	if err != nil {
		return nil, err
	}

	supersededNames, supersededScopes := s.collectSupersededRemuxArtifacts(
		hash, ownCtx.ownRemuxArts, ownCtx.foreignByKey, buildRemuxKeepKeys(built),
	)
	built.supersededScopes = supersededScopes

	var warnings []string
	if posterWarning != "" {
		warnings = append(warnings, posterWarning)
	}
	if warn := formatSupersededArtifactsWarning(supersededNames); warn != "" {
		warnings = append(warnings, warn)
	}
	return warnings, nil
}

func (s *Service) loadRemuxOwnershipContext(
	ctx context.Context,
	hash, oldHash string,
	checkpoint *domain.AnimeRemuxCheckpoint,
) (remuxOwnershipContext, error) {
	res := remuxOwnershipContext{
		ownEpKeys:      make(map[string]struct{}),
		ownPosterByKey: make(map[string]domain.ExternalArtifact),
		ownExtraByKey:  make(map[string]domain.ExternalArtifact),
		foreignByKey:   make(map[string]string),
	}
	if checkpoint != nil {
		for i := range checkpoint.CompletedEpisodes {
			p := strings.TrimSpace(checkpoint.CompletedEpisodes[i].TargetFilePath)
			if p != "" {
				res.ownEpKeys[normalizeTargetPathKey(p)] = struct{}{}
			}
		}
	}
	if s.history == nil {
		return res, nil
	}

	ownArts, err := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, hash)
	if err != nil {
		return res, fmt.Errorf("list own external artifacts: %w", err)
	}
	addOwnedRemuxArtifacts(&res, ownArts, true)

	trimmedOld := strings.TrimSpace(oldHash)
	if trimmedOld != "" && !strings.EqualFold(trimmedOld, hash) {
		oldArts, oldErr := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, trimmedOld)
		if oldErr != nil {
			return res, fmt.Errorf("list old external artifacts: %w", oldErr)
		}
		addOwnedRemuxArtifacts(&res, oldArts, false)
	}

	rawOwners, err := s.history.ListAnimeTargetPathOwners(ctx, hash)
	if err != nil {
		return res, fmt.Errorf("list anime target path owners: %w", err)
	}
	for rawPath, ownerHash := range rawOwners {
		if ownerHash == "" || ownerHash == hash {
			continue
		}
		if trimmedOld != "" && strings.EqualFold(ownerHash, trimmedOld) {
			continue
		}
		res.foreignByKey[normalizeTargetPathKey(rawPath)] = ownerHash
	}
	return res, nil
}

func addOwnedRemuxArtifacts(res *remuxOwnershipContext, arts []domain.ExternalArtifact, overwrite bool) {
	for i := range arts {
		art := arts[i]
		key := normalizeTargetPathKey(art.FilePath)
		switch art.Kind {
		case domain.ArtifactRemuxEpisode:
			res.ownEpKeys[key] = struct{}{}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		case domain.ArtifactRemuxPoster:
			if overwrite {
				res.ownPosterByKey[key] = art
			} else if _, exists := res.ownPosterByKey[key]; !exists {
				res.ownPosterByKey[key] = art
			}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		case domain.ArtifactRemuxExtra:
			if overwrite {
				res.ownExtraByKey[key] = art
			} else if _, exists := res.ownExtraByKey[key]; !exists {
				res.ownExtraByKey[key] = art
			}
			res.ownRemuxArts = append(res.ownRemuxArts, art)
		}
	}
}

func (s *Service) checkEpisodeTargetConflicts(
	hash string,
	built *remuxBuildPlan,
	ownEpKeys map[string]struct{},
	foreignByKey map[string]string,
) error {
	for i := range built.episodes {
		ep := &built.episodes[i]
		key := normalizeTargetPathKey(ep.TargetFilePath)
		if owner := s.reservedOwner(ep.TargetFilePath, hash); owner != "" {
			return fmt.Errorf("%w: episode target %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, ep.TargetFilePath, owner)
		}
		if owner := foreignByKey[key]; owner != "" {
			return fmt.Errorf("%w: episode target %q belongs to download %s", domain.ErrAnimeProcTargetPathConflict, ep.TargetFilePath, owner)
		}
		if ep.ReuseReady {
			continue
		}
		_, owned := ownEpKeys[key]
		if err := ensurePathFreeOrOwned(ep.TargetFilePath, owned, "episode"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) evaluateAndCheckExtras(
	hash string,
	built *remuxBuildPlan,
	ownExtraByKey map[string]domain.ExternalArtifact,
	foreignByKey map[string]string,
) error {
	reusableExtras := make(map[string]bool)
	for i := range built.extras {
		extra := &built.extras[i]
		key := normalizeTargetPathKey(extra.targetAbs)
		if owner := s.reservedOwner(extra.targetAbs, hash); owner != "" {
			return fmt.Errorf("%w: extra target %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, extra.targetAbs, owner)
		}
		if owner := foreignByKey[key]; owner != "" {
			return fmt.Errorf("%w: extra target %q belongs to download %s", domain.ErrAnimeProcTargetPathConflict, extra.targetAbs, owner)
		}
		ownArt, owned := ownExtraByKey[key]
		if owned && isRemuxAssetReusable(extra, &ownArt) {
			extra.ReuseReady = true
			reusableExtras[key] = true
			continue
		}
		if err := ensurePathFreeOrOwned(extra.targetAbs, owned, "extra"); err != nil {
			return err
		}
	}

	if len(reusableExtras) > 0 {
		for i := range built.ops {
			op := &built.ops[i]
			if op.Kind == opKindExtra && reusableExtras[normalizeTargetPathKey(op.TargetPath)] {
				op.ReuseReady = true
			}
		}
	}
	return nil
}

func (s *Service) evaluateAndCheckPoster(
	hash, targetDir string,
	built *remuxBuildPlan,
	ownPosterByKey map[string]domain.ExternalArtifact,
	foreignByKey map[string]string,
) (string, error) {
	if built.poster == nil {
		return "", nil
	}
	poster := built.poster
	key := normalizeTargetPathKey(poster.targetAbs)

	if s.reservedPosterInDir(targetDir, hash) != "" || findForeignPosterOwner(poster.targetAbs, targetDir, foreignByKey) != "" {
		return markSharedPosterSkipped(poster, &built.ops), nil
	}

	if ownArt, owned := ownPosterByKey[key]; owned {
		if isRemuxAssetReusable(poster, &ownArt) {
			poster.ReuseReady = true
			markOpReuseReady(built.ops, opKindPoster, poster.targetAbs)
		}
		return "", nil
	}

	existsOnDisk, err := posterExistsOnDisk(poster.targetAbs, targetDir, ownPosterByKey)
	if err != nil {
		return "", err
	}
	if existsOnDisk {
		return markSharedPosterSkipped(poster, &built.ops), nil
	}
	return "", nil
}

func markSharedPosterSkipped(poster *remuxAssetPlan, ops *[]domain.AnimePlannedFileOp) string {
	poster.SkipCopy = true
	poster.ReuseReady = false
	poster.SharedNotice = fmt.Sprintf(
		"Постер сезона %q уже существует или занят другой загрузкой — копирование постера пропущено.",
		poster.targetAbs,
	)
	removeOpKind(ops, opKindPoster)
	return poster.SharedNotice
}

func markOpReuseReady(ops []domain.AnimePlannedFileOp, kind, targetPath string) {
	targetKey := normalizeTargetPathKey(targetPath)
	for i := range ops {
		if ops[i].Kind == kind && normalizeTargetPathKey(ops[i].TargetPath) == targetKey {
			ops[i].ReuseReady = true
		}
	}
}

func removeOpKind(ops *[]domain.AnimePlannedFileOp, kind string) {
	filtered := (*ops)[:0]
	for i := range *ops {
		if (*ops)[i].Kind != kind {
			filtered = append(filtered, (*ops)[i])
		}
	}
	*ops = filtered
}

func ensurePathFreeOrOwned(targetPath string, owned bool, label string) error {
	_, err := os.Lstat(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect %s target %q: %w", label, targetPath, err)
	}
	if owned {
		return nil
	}
	return fmt.Errorf("%w: %s target %q already exists and does not belong to current download", domain.ErrAnimeProcTargetPathConflict, label, targetPath)
}

func isRemuxAssetReusable(asset *remuxAssetPlan, ownArt *domain.ExternalArtifact) bool {
	if asset == nil || ownArt == nil {
		return false
	}
	if normalizeSlashPath(ownArt.SourcePath) != normalizeSlashPath(asset.sourceRel) {
		return false
	}
	srcInfo, err := os.Stat(asset.sourceAbs)
	if err != nil || !srcInfo.Mode().IsRegular() {
		return false
	}
	dstInfo, err := os.Lstat(asset.targetAbs)
	if err != nil || dstInfo.Mode()&os.ModeSymlink != 0 || !dstInfo.Mode().IsRegular() {
		return false
	}
	if dstInfo.Size() != srcInfo.Size() {
		return false
	}
	return matchesRecordedAssetIdentity(ownArt.Identity, dstInfo)
}

func matchesRecordedAssetIdentity(recorded domain.FileIdentity, dstInfo os.FileInfo) bool {
	if recorded.IsZero() {
		return true
	}
	if recorded.HasNodeIdentity() {
		return recorded.Matches(fileIdentityFromInfo(dstInfo))
	}
	if recorded.Size > 0 && recorded.Size != dstInfo.Size() {
		return false
	}
	if recorded.ModTimeUnixNano != 0 && recorded.ModTimeUnixNano != dstInfo.ModTime().UnixNano() {
		return false
	}
	return true
}

func isSeasonPosterFileName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp":
	default:
		return false
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	return strings.EqualFold(stem, "poster")
}

func findForeignPosterOwner(posterPath, targetDir string, foreignByKey map[string]string) string {
	if owner := foreignByKey[normalizeTargetPathKey(posterPath)]; owner != "" {
		return owner
	}
	dirKey := normalizeTargetPathKey(targetDir)
	for pathKey, owner := range foreignByKey {
		if filepath.Dir(pathKey) == dirKey && isSeasonPosterFileName(filepath.Base(pathKey)) {
			return owner
		}
	}
	return ""
}

func posterExistsOnDisk(posterPath, targetDir string, ownPosterByKey map[string]domain.ExternalArtifact) (bool, error) {
	if _, err := os.Lstat(posterPath); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect poster target %q: %w", posterPath, err)
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read target directory %q for poster check: %w", targetDir, err)
	}
	for _, entry := range entries {
		if !isSeasonPosterFileName(entry.Name()) {
			continue
		}
		candidateKey := normalizeTargetPathKey(filepath.Join(targetDir, entry.Name()))
		if _, owned := ownPosterByKey[candidateKey]; !owned {
			return true, nil
		}
	}
	return false, nil
}
