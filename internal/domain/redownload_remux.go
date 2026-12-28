package domain

import (
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const (
	remuxReuseReasonMatch              = "match"
	remuxReuseReasonNewEpisode         = "new_episode"
	remuxReuseReasonTargetPathInvalid  = "target_path_invalid"
	remuxReuseReasonTargetPathChanged  = "target_path_changed"
	remuxReuseReasonArtifactMissing    = "artifact_missing"
	remuxReuseReasonCompositionChanged = "composition_changed"
	remuxReuseReasonSourceSizeChanged  = "source_size_changed"
)

// RemuxRedownloadReuseInput задаёт входные данные для чистой оценки переиспользования
// ранее собранных MKV-эпизодов при перезагрузке аниме.
type RemuxRedownloadReuseInput struct {
	TargetCategorySavePath string
	OldPlan                *AnimeEnrichmentPlan
	NewPlan                *AnimeEnrichmentPlan
	OldArtifacts           []ExternalArtifact
}

// RemuxEpisodeReuseDecision описывает результат проверки переиспользования одного эпизода.
type RemuxEpisodeReuseDecision struct {
	EpisodeNumber         int
	TargetFilePath        string
	FingerprintAndSizesOK bool
	ExpectedMKVSize       int64
	Reason                string
}

type remuxFontSpec struct {
	innerPath string
	size      int64
	hasSize   bool
}

type remuxReuseContext struct {
	targetCategorySavePath string
	oldPlan                *AnimeEnrichmentPlan
	newPlan                *AnimeEnrichmentPlan
	oldRoot                string
	newRoot                string
	oldSizes               map[string]int64
	newSizes               map[string]int64
	oldFonts               []remuxFontSpec
	newFonts               []remuxFontSpec
	oldEpisodesByNum       map[int]*AnimeEpisodePlan
	oldEpisodesBySource    map[string]*AnimeEpisodePlan
	oldEpisodesByInner     map[string]*AnimeEpisodePlan
	artifactsByPath        map[string]ExternalArtifact
}

// EvaluateRemuxRedownloadReuse проверяет, какие эпизоды новой перезагрузки аниме можно
// безопасно переиспользовать без повторного запуска mkvmerge, сравнивая постоянные данные
// прежнего плана, состав и порядок дорожек/шрифтов, точные размеры исходных файлов
// из InputSnapshot и наличие учтённого готового MKV в external_files (включая файлы,
// переименованные или перенесённые через post-actions, при совпадении SourcePath).
func EvaluateRemuxRedownloadReuse(in *RemuxRedownloadReuseInput) map[int]RemuxEpisodeReuseDecision {
	if in == nil || in.NewPlan == nil {
		return map[int]RemuxEpisodeReuseDecision{}
	}

	ctx := buildRemuxReuseContext(in)
	decisions := make(map[int]RemuxEpisodeReuseDecision, len(in.NewPlan.Episodes))
	for i := range in.NewPlan.Episodes {
		newEp := &in.NewPlan.Episodes[i]
		decisions[newEp.EpisodeNumber] = evaluateSingleRemuxEpisode(ctx, newEp)
	}
	return decisions
}

func buildRemuxReuseContext(in *RemuxRedownloadReuseInput) *remuxReuseContext {
	newRoot := detectCommonRoot(in.NewPlan.Snapshot.Files)
	newSizes := buildNormalizedSnapshotSizeMap(in.NewPlan.Snapshot.Files)
	ctx := &remuxReuseContext{
		targetCategorySavePath: in.TargetCategorySavePath,
		oldPlan:                in.OldPlan,
		newPlan:                in.NewPlan,
		newRoot:                newRoot,
		newSizes:               newSizes,
		newFonts:               buildSortedFontSpecs(in.NewPlan.FontFiles, newRoot, newSizes),
		oldEpisodesByNum:       make(map[int]*AnimeEpisodePlan),
		oldEpisodesBySource:    make(map[string]*AnimeEpisodePlan),
		oldEpisodesByInner:     make(map[string]*AnimeEpisodePlan),
		artifactsByPath:        indexRemuxEpisodeArtifacts(in.OldArtifacts),
	}

	if in.OldPlan != nil {
		ctx.oldRoot = detectCommonRoot(in.OldPlan.Snapshot.Files)
		ctx.oldSizes = buildNormalizedSnapshotSizeMap(in.OldPlan.Snapshot.Files)
		ctx.oldFonts = buildSortedFontSpecs(in.OldPlan.FontFiles, ctx.oldRoot, ctx.oldSizes)
		for i := range in.OldPlan.Episodes {
			ep := &in.OldPlan.Episodes[i]
			ctx.oldEpisodesByNum[ep.EpisodeNumber] = ep
			if normSrc := NormalizeSnapshotPath(ep.VideoSourcePath); normSrc != "" {
				ctx.oldEpisodesBySource[normSrc] = ep
				if inner := stripRootPrefix(normSrc, ctx.oldRoot); inner != "" {
					ctx.oldEpisodesByInner[inner] = ep
				}
			}
		}
	}
	return ctx
}

func evaluateSingleRemuxEpisode(ctx *remuxReuseContext, newEp *AnimeEpisodePlan) RemuxEpisodeReuseDecision {
	decision := RemuxEpisodeReuseDecision{EpisodeNumber: newEp.EpisodeNumber}

	newTargetPath, err := BuildAnimeRemuxEpisodeTargetPath(ctx.targetCategorySavePath, ctx.newPlan.Title, ctx.newPlan.SeasonCode, newEp)
	if err != nil {
		decision.Reason = remuxReuseReasonTargetPathInvalid
		return decision
	}
	decision.TargetFilePath = newTargetPath

	if ctx.oldPlan == nil {
		decision.Reason = remuxReuseReasonNewEpisode
		return decision
	}

	oldArtifact, hasArtifact := ctx.artifactsByPath[normalizeRemuxPathKey(newTargetPath)]
	if !hasArtifact {
		decision.Reason = classifyMissingTargetArtifact(ctx, newEp, newTargetPath)
		return decision
	}

	oldEp, reason := resolveOldEpisodeForArtifact(ctx, newEp, newTargetPath, &oldArtifact)
	if reason != "" {
		decision.Reason = reason
		return decision
	}

	if !remuxEpisodeCompositionEqual(ctx, oldEp, newEp) {
		decision.Reason = remuxReuseReasonCompositionChanged
		return decision
	}

	if !remuxEpisodeSourceSizesEqual(ctx, oldEp, newEp) {
		decision.Reason = remuxReuseReasonSourceSizeChanged
		return decision
	}

	decision.FingerprintAndSizesOK = true
	decision.ExpectedMKVSize = oldArtifact.Identity.Size
	decision.Reason = remuxReuseReasonMatch
	return decision
}

func classifyMissingTargetArtifact(ctx *remuxReuseContext, newEp *AnimeEpisodePlan, newTargetPath string) string {
	oldEp := ctx.oldEpisodesByNum[newEp.EpisodeNumber]
	if oldEp == nil {
		inner := stripRootPrefix(NormalizeSnapshotPath(newEp.VideoSourcePath), ctx.newRoot)
		if inner != "" {
			oldEp = ctx.oldEpisodesByInner[inner]
		}
	}
	if oldEp == nil {
		return remuxReuseReasonNewEpisode
	}
	oldTargetPath, err := BuildAnimeRemuxEpisodeTargetPath(ctx.targetCategorySavePath, ctx.oldPlan.Title, ctx.oldPlan.SeasonCode, oldEp)
	if err != nil || normalizeRemuxPathKey(oldTargetPath) != normalizeRemuxPathKey(newTargetPath) {
		return remuxReuseReasonTargetPathChanged
	}
	return remuxReuseReasonArtifactMissing
}

func resolveOldEpisodeForArtifact(
	ctx *remuxReuseContext,
	newEp *AnimeEpisodePlan,
	newTargetPath string,
	oldArtifact *ExternalArtifact,
) (oldEp *AnimeEpisodePlan, invalidReason string) {
	if normSrc := NormalizeSnapshotPath(oldArtifact.SourcePath); normSrc != "" {
		found := ctx.oldEpisodesBySource[normSrc]
		if found == nil {
			return nil, remuxReuseReasonCompositionChanged
		}
		return found, ""
	}
	found := ctx.oldEpisodesByNum[newEp.EpisodeNumber]
	if found == nil {
		return nil, remuxReuseReasonNewEpisode
	}
	oldTargetPath, err := BuildAnimeRemuxEpisodeTargetPath(ctx.targetCategorySavePath, ctx.oldPlan.Title, ctx.oldPlan.SeasonCode, found)
	if err != nil || normalizeRemuxPathKey(oldTargetPath) != normalizeRemuxPathKey(newTargetPath) {
		return nil, remuxReuseReasonTargetPathChanged
	}
	return found, ""
}

func remuxEpisodeCompositionEqual(ctx *remuxReuseContext, oldEp, newEp *AnimeEpisodePlan) bool {
	oldVideo := stripRootPrefix(NormalizeSnapshotPath(oldEp.VideoSourcePath), ctx.oldRoot)
	newVideo := stripRootPrefix(NormalizeSnapshotPath(newEp.VideoSourcePath), ctx.newRoot)
	if oldVideo == "" || oldVideo != newVideo {
		return false
	}

	if !remuxTracksCompositionEqual(oldEp.Tracks, newEp.Tracks, ctx.oldRoot, ctx.newRoot) {
		return false
	}

	if len(ctx.oldFonts) != len(ctx.newFonts) {
		return false
	}
	for i := range ctx.oldFonts {
		if ctx.oldFonts[i].innerPath != ctx.newFonts[i].innerPath {
			return false
		}
	}
	return true
}

func remuxTracksCompositionEqual(oldTracks, newTracks []AnimeEpisodeTrackPlan, oldRoot, newRoot string) bool {
	if len(oldTracks) != len(newTracks) {
		return false
	}
	for i := range oldTracks {
		ot := &oldTracks[i]
		nt := &newTracks[i]
		if strings.TrimSpace(string(ot.Kind)) != strings.TrimSpace(string(nt.Kind)) {
			return false
		}
		oldPath := stripRootPrefix(NormalizeSnapshotPath(ot.SourcePath), oldRoot)
		newPath := stripRootPrefix(NormalizeSnapshotPath(nt.SourcePath), newRoot)
		if oldPath == "" || oldPath != newPath {
			return false
		}
		if NormalizeRemuxTrackLanguage(ot.Language) != NormalizeRemuxTrackLanguage(nt.Language) {
			return false
		}
		if strings.TrimSpace(ot.Group) != strings.TrimSpace(nt.Group) {
			return false
		}
	}
	return true
}

func remuxEpisodeSourceSizesEqual(ctx *remuxReuseContext, oldEp, newEp *AnimeEpisodePlan) bool {
	if !snapshotSizesEqual(ctx.oldSizes, oldEp.VideoSourcePath, ctx.newSizes, newEp.VideoSourcePath) {
		return false
	}

	for i := range oldEp.Tracks {
		if !snapshotSizesEqual(ctx.oldSizes, oldEp.Tracks[i].SourcePath, ctx.newSizes, newEp.Tracks[i].SourcePath) {
			return false
		}
	}

	for i := range ctx.oldFonts {
		of := &ctx.oldFonts[i]
		nf := &ctx.newFonts[i]
		if !of.hasSize || !nf.hasSize || of.size != nf.size {
			return false
		}
	}
	return true
}

func snapshotSizesEqual(oldSizes map[string]int64, oldPath string, newSizes map[string]int64, newPath string) bool {
	oldSize, oldOK := oldSizes[NormalizeSnapshotPath(oldPath)]
	newSize, newOK := newSizes[NormalizeSnapshotPath(newPath)]
	if !oldOK || !newOK {
		return false
	}
	return oldSize == newSize
}

func buildNormalizedSnapshotSizeMap(files []InputSnapshotFile) map[string]int64 {
	sizes := make(map[string]int64, len(files))
	for i := range files {
		norm := NormalizeSnapshotPath(files[i].Path)
		if norm != "" {
			sizes[norm] = files[i].Size
		}
	}
	return sizes
}

func buildSortedFontSpecs(fontPaths []string, root string, sizes map[string]int64) []remuxFontSpec {
	specs := make([]remuxFontSpec, 0, len(fontPaths))
	for _, raw := range fontPaths {
		norm := NormalizeSnapshotPath(raw)
		if norm == "" {
			continue
		}
		sz, ok := sizes[norm]
		specs = append(specs, remuxFontSpec{
			innerPath: stripRootPrefix(norm, root),
			size:      sz,
			hasSize:   ok,
		})
	}
	sort.Slice(specs, func(i, j int) bool {
		return specs[i].innerPath < specs[j].innerPath
	})
	return specs
}

func indexRemuxEpisodeArtifacts(artifacts []ExternalArtifact) map[string]ExternalArtifact {
	index := make(map[string]ExternalArtifact)
	for i := range artifacts {
		art := &artifacts[i]
		if art.Kind != ArtifactRemuxEpisode || art.Identity.Size <= 0 {
			continue
		}
		key := normalizeRemuxPathKey(art.FilePath)
		if key != "" {
			index[key] = *art
		}
	}
	return index
}

func normalizeRemuxPathKey(rawPath string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}
