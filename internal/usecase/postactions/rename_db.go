package postactions

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

var (
	seasonEpisodeCodeRe   = regexp.MustCompile(`(?i)S\d+E(\d+)`)
	fallbackEpisodeCodeRe = regexp.MustCompile(`(?i)(?:S\d+)?E(\d+)`)
)

func buildRenameDBUpdate(
	rec *domain.PostActionRecord,
	plan *computedRenamePlan,
	movedRemuxByDst map[string]domain.FileIdentity,
	newPosterID domain.FileIdentity,
	newNFOID domain.FileIdentity,
	nfoUpdated bool,
) *domain.PostActionDBUpdate {
	key := rec.Completed.Summary.Key
	hash := rec.Completed.Summary.TorrentHash
	newRev := domain.HistoryRevision(domain.NewUUIDv7())

	fact := rec.Completed.Fact
	fact.Revision = newRev
	fact.Renames = plan.updatedRenames
	fact.Summary.Title = plan.title
	fact.Summary.Subtitle = plan.subtitle
	if key.ContentType == domain.CategoryKino {
		fact.MovieVersion = plan.movieVersion
	}

	var (
		removePaths []string
		upserts     []domain.ExternalArtifact
	)

	if plan.isRemux {
		rm, up := applyRemuxArtifactUpdates(rec, plan, movedRemuxByDst, &fact)
		removePaths = append(removePaths, rm...)
		upserts = append(upserts, up...)
	}

	if plan.singleFilePosterRename != nil && plan.oldPosterArtifact != nil {
		removePaths = append(removePaths, plan.oldPosterArtifact.FilePath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType,
			TorrentHash: hash,
			Kind:        domain.ArtifactPosterFile,
			FilePath:    plan.singleFilePosterRename.TargetPath,
			Identity:    newPosterID,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactPosterFile, plan.singleFilePosterRename.TargetPath, newPosterID, plan.oldPosterArtifact.FilePath)
	}

	if plan.willRecreateNFO && nfoUpdated && plan.oldNFOArtifact != nil {
		if !pathsEqual(plan.oldNFOArtifact.FilePath, plan.newNFOPath) {
			removePaths = append(removePaths, plan.oldNFOArtifact.FilePath)
		}
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType,
			TorrentHash: hash,
			Kind:        domain.ArtifactNFOFile,
			FilePath:    plan.newNFOPath,
			Identity:    newNFOID,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactNFOFile, plan.newNFOPath, newNFOID, plan.oldNFOArtifact.FilePath)
		fact.Summary.HasNFO = true
	}

	updateFirstAndLastTargets(&fact.Summary, plan.plannedRenames)

	targetPathCol := rec.TargetPath
	if plan.isRemux {
		targetPathCol = plan.newTargetDir
	}

	return &domain.PostActionDBUpdate{
		Key:                 key,
		ExpectedRevision:    rec.Completed.Summary.Revision,
		NewRevision:         newRev,
		Title:               plan.title,
		Year:                plan.year,
		Season:              plan.seasonNum,
		Mode:                plan.mode,
		CustomPattern:       plan.pattern,
		PosterURL:           rec.PosterURL,
		TargetPath:          targetPathCol,
		Fact:                fact,
		UpsertArtifacts:     upserts,
		RemoveArtifactPaths: removePaths,
	}
}

func applyRemuxArtifactUpdates(
	rec *domain.PostActionRecord,
	plan *computedRenamePlan,
	movedRemuxByDst map[string]domain.FileIdentity,
	fact *domain.EnrichmentFact,
) (removePaths []string, upserts []domain.ExternalArtifact) {
	key := rec.Completed.Summary.Key
	hash := rec.Completed.Summary.TorrentHash
	fact.TargetPath = plan.newTargetDir
	fact.Summary.BasePath = plan.newTargetDir
	hasExtras := false

	oldEpByPath := make(map[string]domain.ExternalArtifact)
	for i := range rec.Completed.Artifacts {
		art := rec.Completed.Artifacts[i]
		if art.Kind == domain.ArtifactRemuxEpisode {
			oldEpByPath[normalizePathKey(art.FilePath)] = art
			continue
		}
		targetAbs, isExtra := remuxNonEpisodeTarget(art.Kind, plan.newTargetDir, art.FilePath)
		if isExtra {
			hasExtras = true
		}
		if targetAbs == "" || pathsEqual(art.FilePath, targetAbs) {
			continue
		}
		id := resolveMovedIdentity(movedRemuxByDst, targetAbs, art.Identity)
		removePaths = append(removePaths, art.FilePath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType, TorrentHash: hash, Kind: art.Kind,
			FilePath: targetAbs, SourcePath: art.SourcePath, Identity: id,
		})
		fact.Files = upsertFactFile(fact.Files, art.Kind, targetAbs, id, art.FilePath)
	}

	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if p.Kind != string(domain.ArtifactRemuxEpisode) || pathsEqual(p.CurrentPath, p.TargetPath) {
			continue
		}
		oldArt := oldEpByPath[normalizePathKey(p.CurrentPath)]
		id := resolveMovedIdentity(movedRemuxByDst, p.TargetPath, oldArt.Identity)
		removePaths = append(removePaths, p.CurrentPath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType, TorrentHash: hash, Kind: domain.ArtifactRemuxEpisode,
			FilePath: p.TargetPath, SourcePath: firstNonEmpty(oldArt.SourcePath, p.SourcePath), Identity: id,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactRemuxEpisode, p.TargetPath, id, p.CurrentPath)
	}

	newPrivateDirs := collectRemuxPrivateDirs(plan.mediaRoot, plan.newTargetDir, hasExtras)
	fact.Scopes = updateRemuxScopePrivateDirs(fact.Scopes, plan.mediaRoot, newPrivateDirs)
	return removePaths, upserts
}

func remuxNonEpisodeTarget(kind domain.ExternalArtifactKind, newTargetDir, oldPath string) (targetAbs string, isExtra bool) {
	switch kind {
	case domain.ArtifactRemuxPoster, domain.ArtifactPosterFile:
		return filepath.Join(newTargetDir, filepath.Base(oldPath)), false
	case domain.ArtifactRemuxExtra:
		return filepath.Join(newTargetDir, extrasDirName, filepath.Base(oldPath)), true
	default:
		return "", false
	}
}

func resolveMovedIdentity(movedByDst map[string]domain.FileIdentity, targetAbs string, fallback domain.FileIdentity) domain.FileIdentity {
	if newID, ok := movedByDst[normalizePathKey(targetAbs)]; ok {
		return newID
	}
	return fallback
}

func updateFirstAndLastTargets(summary *domain.HistorySummaryData, planned []domain.PostActionPlannedRename) {
	var first, last string
	for i := range planned {
		p := &planned[i]
		if p.Kind != kindEpisode && p.Kind != kindMovie && p.Kind != string(domain.ArtifactRemuxEpisode) {
			continue
		}
		name := path.Base(strings.ReplaceAll(p.TargetPath, "\\", "/"))
		if first == "" {
			first = name
		}
		last = name
	}
	if first != "" {
		summary.FirstTargetName = first
		summary.LastTargetName = last
	}
}

func collectRemuxPrivateDirs(mediaRoot, targetDir string, hasExtras bool) []string {
	cleanRoot := filepath.Clean(mediaRoot)
	cleanTarget := filepath.Clean(targetDir)
	seen := make(map[string]struct{})
	var dirs []string
	add := func(d string) {
		c := filepath.Clean(d)
		if !isPathWithinRoot(cleanRoot, c) {
			return
		}
		if _, ok := seen[c]; ok {
			return
		}
		seen[c] = struct{}{}
		dirs = append(dirs, c)
	}
	if hasExtras {
		add(filepath.Join(cleanTarget, extrasDirName))
	}
	add(cleanTarget)
	add(filepath.Dir(cleanTarget))
	sort.Strings(dirs)
	return dirs
}

func collectScopePrivateDirs(scopes []domain.HistoryScope, mediaRoot string) []string {
	if mediaRoot == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var dirs []string
	for i := range scopes {
		sc := &scopes[i]
		if sc.MediaRoot == "" || !pathsEqual(sc.MediaRoot, mediaRoot) {
			continue
		}
		for _, d := range sc.PrivateDirs {
			if !isPathWithinRoot(mediaRoot, d) {
				continue
			}
			key := normalizePathKey(d)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			dirs = append(dirs, filepath.Clean(d))
		}
	}
	return dirs
}

func updateRemuxScopePrivateDirs(scopes []domain.HistoryScope, mediaRoot string, newDirs []string) []domain.HistoryScope {
	updated := false
	out := make([]domain.HistoryScope, len(scopes))
	for i := range scopes {
		out[i] = scopes[i]
		if out[i].MediaRoot != "" && pathsEqual(out[i].MediaRoot, mediaRoot) {
			out[i].PrivateDirs = newDirs
			updated = true
		}
	}
	if !updated {
		out = append(out, domain.HistoryScope{
			Root:        filepath.Clean(mediaRoot),
			MediaRoot:   filepath.Clean(mediaRoot),
			PrivateDirs: newDirs,
		})
	}
	return out
}

func extractSerialSeasonLabel(rec *domain.PostActionRecord) string {
	if strings.TrimSpace(rec.PlanJSON) != "" {
		var sp domain.SeriesRenamePlan
		if err := json.Unmarshal([]byte(rec.PlanJSON), &sp); err == nil {
			if s := firstNonEmpty(sp.SeasonCode, sp.Season); s != "" {
				return s
			}
		}
	}
	return rec.Completed.Fact.Summary.Subtitle
}

func resolveSeason(raw, fallback string) (num int, code string, err error) {
	chosen := strings.TrimSpace(raw)
	if chosen == "" {
		chosen = strings.TrimSpace(fallback)
	}
	if chosen == "" {
		return 0, "", fmt.Errorf("%w: season is required", domain.ErrPostActionInvalidInput)
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(chosen, "S"), "s")
	n, convErr := strconv.Atoi(trimmed)
	if convErr != nil || n < 0 {
		return 0, "", fmt.Errorf("%w: invalid season %q", domain.ErrPostActionInvalidInput, chosen)
	}
	return n, fmt.Sprintf("S%02d", n), nil
}

func isFourDigits(s string) bool {
	if len(s) != yearDigitCount {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractSourceNames(renames []domain.HistoryRename) []string {
	out := make([]string, 0, len(renames))
	for i := range renames {
		out = append(out, renames[i].SourceName)
	}
	return out
}

func extractEpisodeNumberFromName(name string) (int, bool) {
	base := path.Base(normalizeSlashPath(name))
	if matches := seasonEpisodeCodeRe.FindAllStringSubmatch(base, -1); len(matches) > 0 {
		n, err := strconv.Atoi(matches[len(matches)-1][1])
		if err == nil && n >= 0 {
			return n, true
		}
	}
	m := fallbackEpisodeCodeRe.FindStringSubmatch(base)
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func computeCommonRoot(paths []string) string {
	var commonRoot string
	for _, raw := range paths {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			continue
		}
		parts := strings.Split(clean, "/")
		if len(parts) < 2 || parts[0] == "" {
			return ""
		}
		if commonRoot == "" {
			commonRoot = parts[0]
			continue
		}
		if parts[0] != commonRoot {
			return ""
		}
	}
	return commonRoot
}

func collectAnimePlanPaths(plan *domain.AnimeEnrichmentPlan) []string {
	var paths []string
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		paths = append(paths, ep.VideoSourcePath)
		for j := range ep.Tracks {
			paths = append(paths, ep.Tracks[j].SourcePath)
		}
	}
	if plan.PosterFile != "" {
		paths = append(paths, plan.PosterFile)
	}
	paths = append(paths, plan.ExtraFiles...)
	paths = append(paths, plan.FontFiles...)
	paths = append(paths, plan.SkippedFiles...)
	return paths
}

func collectAnimeMovingSources(plan *domain.AnimeEnrichmentPlan) map[string]struct{} {
	moving := make(map[string]struct{})
	add := func(raw string) {
		if clean := normalizeSlashPath(raw); clean != "" {
			moving[strings.ToLower(clean)] = struct{}{}
		}
	}
	for i := range plan.Episodes {
		add(plan.Episodes[i].VideoSourcePath)
		for j := range plan.Episodes[i].Tracks {
			add(plan.Episodes[i].Tracks[j].SourcePath)
		}
	}
	add(plan.PosterFile)
	for _, rawExtra := range plan.ExtraFiles {
		add(rawExtra)
	}
	return moving
}

func reserveAnimeNonMovingTargets(plan *domain.AnimeEnrichmentPlan, moving, used map[string]struct{}) {
	reserve := func(raw string) {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, isMoving := moving[key]; isMoving {
			return
		}
		used[key] = struct{}{}
	}
	for i := range plan.Snapshot.Files {
		reserve(plan.Snapshot.Files[i].Path)
	}
	for _, p := range plan.SkippedFiles {
		reserve(p)
	}
	for _, p := range plan.FontFiles {
		reserve(p)
	}
}

func uniqueTargetRelPath(dir, fileName string, used map[string]struct{}) string {
	ext := path.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	candidate := joinRelPath(dir, fileName)
	if _, exists := used[strings.ToLower(candidate)]; !exists {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		candidate = joinRelPath(dir, numbered)
		if _, exists := used[strings.ToLower(candidate)]; !exists {
			used[strings.ToLower(candidate)] = struct{}{}
			return candidate
		}
	}
}

func normalizeForeignMap(raw map[string]string) map[string]string {
	out := make(map[string]string, len(raw))
	for p, owner := range raw {
		out[normalizePathKey(p)] = owner
	}
	return out
}
