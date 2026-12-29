package animeanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type planBuildInput struct {
	hash                 string
	title                string
	season               string
	seasonCode           string
	mode                 domain.ProcessMode
	defaultStrategy      domain.AnimeStrategy
	matchedPattern       string
	posterFile           string
	extraFiles           []string
	fontFiles            []string
	episodeGroups        []domain.AnimeEpisodeConflictGroup
	missingEpisodes      []int
	voiceGroups          []domain.AnimeGroupSummary
	subtitleGroups       []domain.AnimeGroupSummary
	audioByEpisode       map[int]map[string][]mediaparse.AnimeMediaMatch
	subsByEpisode        map[int]map[string][]mediaparse.AnimeMediaMatch
	disabledTrackPaths   []string
	unmatchedTracks      []domain.AnimeFileEntry
	unrecognizedMedia    []domain.AnimeFileEntry
	mixedSeasons         bool
	hasEpisodeConflict   bool
	skippedEpisodesCount int
}

func resolveProcessMode(manualSubmitted bool) domain.ProcessMode {
	if manualSubmitted {
		return domain.ModeManual
	}
	return domain.ModeAuto
}

func (s *Service) buildInputSnapshot(hash string, allFiles []domain.AnimeFileEntry) domain.InputSnapshot {
	snapFiles := make([]domain.InputSnapshotFile, 0, len(allFiles))
	for i := range allFiles {
		snapFiles = append(snapFiles, domain.InputSnapshotFile{
			Path: allFiles[i].Path,
			Size: allFiles[i].Size,
			Kind: string(allFiles[i].Role),
		})
	}
	return domain.BuildInputSnapshot(
		hash,
		snapFiles,
		animeParserVersion,
		computeAnimeConfigVersion(s.parser, s.opts.DefaultStrategy),
	)
}

func computeAnimeConfigVersion(parser *mediaparse.AnimeParser, defaultStrategy domain.AnimeStrategy) string {
	h := sha256.New()
	writeConfigString(h, string(defaultStrategy))

	strategies := parser.Strategies()
	writeConfigLen(h, len(strategies))
	for i := range strategies {
		writeConfigString(h, strategies[i].Name)
		writeConfigString(h, strategies[i].FolderPattern)
		writeConfigString(h, strategies[i].FilePattern)
	}

	ext := parser.Extensions()
	writeConfigSlice(h, ext.Video)
	writeConfigSlice(h, ext.Audio)
	writeConfigSlice(h, ext.Subtitles)

	extras := parser.ExtrasRules()
	writeConfigSlice(h, extras.Directories)
	writeConfigSlice(h, extras.Markers)

	return hex.EncodeToString(h.Sum(nil))
}

func writeConfigString(h interface{ Write([]byte) (int, error) }, s string) {
	writeConfigLen(h, len(s))
	_, _ = h.Write([]byte(s))
}

func writeConfigSlice(h interface{ Write([]byte) (int, error) }, items []string) {
	writeConfigLen(h, len(items))
	for _, item := range items {
		writeConfigString(h, item)
	}
}

func writeConfigLen(h interface{ Write([]byte) (int, error) }, n int) {
	const uint32Bytes = 4
	var lenBuf [uint32Bytes]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(n)) //nolint:gosec // G115: количество стратегий конфигурации не превышает uint32
	_, _ = h.Write(lenBuf[:])
}

func buildAnimeEnrichmentPlan(in *planBuildInput) (plan *domain.AnimeEnrichmentPlan, unavailableReason string) {
	if in.mixedSeasons {
		return nil, "Уточните номер сезона, чтобы сформировать план обогащения."
	}
	if strings.TrimSpace(in.title) == "" {
		return nil, "Укажите название аниме, чтобы сформировать итоговые имена Jellyfin."
	}
	if domain.SanitizePathComponent(in.title) == "" {
		return nil, "Укажите корректное название аниме без одних лишь спецсимволов пути."
	}
	if strings.TrimSpace(in.season) == "" || in.seasonCode == "" {
		return nil, "Укажите корректный номер сезона, чтобы сформировать итоговые имена Jellyfin."
	}

	selectedVoices := enabledGroupNames(in.voiceGroups)
	selectedSubs := enabledGroupNames(in.subtitleGroups)

	episodes, skipped, ok := buildEpisodePlansAndSkipped(in, selectedVoices, selectedSubs)
	if !ok {
		return nil, "Не удалось сформировать итоговые имена эпизодов в конвенции Jellyfin."
	}
	if len(episodes) == 0 {
		return nil, "Не выбран ни один основной эпизод для формирования плана обогащения."
	}

	firstTarget := selectDisplayTargetName(&episodes[0], in.defaultStrategy)
	lastTarget := selectDisplayTargetName(&episodes[len(episodes)-1], in.defaultStrategy)
	rangeSummary := firstTarget
	if len(episodes) > 1 {
		rangeSummary = fmt.Sprintf("%s ... %s", firstTarget, lastTarget)
	}

	partial := in.hasEpisodeConflict ||
		in.skippedEpisodesCount > 0 ||
		len(in.missingEpisodes) > 0 ||
		len(in.unmatchedTracks) > 0 ||
		len(in.unrecognizedMedia) > 0 ||
		hasIncompleteGroupCoverage(in.voiceGroups, in.subtitleGroups)

	return &domain.AnimeEnrichmentPlan{
		TorrentHash:            in.hash,
		Title:                  in.title,
		SeasonCode:             in.seasonCode,
		Mode:                   in.mode,
		DefaultStrategy:        in.defaultStrategy,
		MatchedPattern:         in.matchedPattern,
		FirstTargetName:        firstTarget,
		LastTargetName:         lastTarget,
		RangeSummary:           rangeSummary,
		PartialAssembly:        partial,
		BuildEpisodesCount:     len(episodes),
		PosterFile:             in.posterFile,
		ExtraFiles:             in.extraFiles,
		FontFiles:              in.fontFiles,
		SelectedVoiceGroups:    selectedVoices,
		SelectedSubtitleGroups: selectedSubs,
		MissingEpisodes:        append([]int(nil), in.missingEpisodes...),
		Episodes:               episodes,
		SkippedFiles:           skipped,
	}, ""
}

func buildEpisodePlansAndSkipped(
	in *planBuildInput,
	selectedVoices, selectedSubs []string,
) (episodes []domain.AnimeEpisodePlan, skipped []string, ok bool) {
	episodes = make([]domain.AnimeEpisodePlan, 0, len(in.episodeGroups))
	skipped = make([]string, 0, len(in.disabledTrackPaths)+len(in.unmatchedTracks)+len(in.unrecognizedMedia))

	for i := range in.episodeGroups {
		g := &in.episodeGroups[i]
		if g.SelectedMain == "" {
			for j := range g.Videos {
				if g.Videos[j].Role != domain.AnimeFileRoleExtra {
					skipped = append(skipped, g.Videos[j].Path)
				}
			}
			continue
		}

		epPlan, built := buildSingleEpisodePlan(g, in.title, in.season, selectedVoices, selectedSubs, in.audioByEpisode, in.subsByEpisode, in.fontFiles)
		if !built {
			return nil, nil, false
		}
		episodes = append(episodes, epPlan)

		for j := range g.Videos {
			if g.Videos[j].Path != g.SelectedMain && g.Videos[j].Role != domain.AnimeFileRoleExtra {
				skipped = append(skipped, g.Videos[j].Path)
			}
		}
	}

	skipped = append(skipped, in.disabledTrackPaths...)
	skipped = append(skipped, collectPaths(in.unmatchedTracks)...)
	skipped = append(skipped, collectPaths(in.unrecognizedMedia)...)
	return episodes, skipped, true
}

func buildSingleEpisodePlan(
	g *domain.AnimeEpisodeConflictGroup,
	title, season string,
	selectedVoices, selectedSubs []string,
	audioByEpisode, subsByEpisode map[int]map[string][]mediaparse.AnimeMediaMatch,
	fontFiles []string,
) (domain.AnimeEpisodePlan, bool) {
	epStr := strconv.Itoa(g.EpisodeNumber)
	baseName, ok := mediaparse.FormatAnimeEpisodeBaseName(title, season, epStr)
	if !ok {
		return domain.AnimeEpisodePlan{}, false
	}
	remuxName, ok := mediaparse.FormatAnimeRemuxTargetName(title, season, epStr)
	if !ok {
		return domain.AnimeEpisodePlan{}, false
	}

	tracks := make([]domain.AnimeEpisodeTrackPlan, 0)
	tracks, ok = appendGroupTracksForEpisode(tracks, domain.AnimeTrackKindAudio, selectedVoices, audioByEpisode[g.EpisodeNumber], title, season, epStr)
	if !ok {
		return domain.AnimeEpisodePlan{}, false
	}
	tracks, ok = appendGroupTracksForEpisode(tracks, domain.AnimeTrackKindSubtitles, selectedSubs, subsByEpisode[g.EpisodeNumber], title, season, epStr)
	if !ok {
		return domain.AnimeEpisodePlan{}, false
	}

	fingerprint := domain.BuildEpisodeFingerprint(remuxName, g.SelectedMain, tracks, fontFiles)

	return domain.AnimeEpisodePlan{
		EpisodeNumber:    g.EpisodeNumber,
		EpisodeCode:      g.EpisodeCode,
		VideoSourcePath:  g.SelectedMain,
		BaseTargetName:   baseName,
		RemuxTargetName:  remuxName,
		FlatVideoTarget:  baseName + normalizedSourceExt(g.SelectedMain),
		Tracks:           tracks,
		RemuxStatus:      domain.AnimeEpisodeRemuxStatusNeedsBuild,
		ReuseReady:       false,
		BuildFingerprint: fingerprint,
	}, true
}

const preparedFinalizationPlanReason = "Для этой загрузки уже подготовлена финализация переупаковки. Подтверждение нового плана заблокировано — перейдите в «Загрузки → Аниме», чтобы завершить или повторить финализацию."

func (s *Service) applyPreparedFinalizationState(ctx context.Context, hash string, result *domain.AnimeAnalysisResult) {
	hasPrepared, preparedWarn := s.checkPreparedRemuxFinalization(ctx, hash)
	if hasPrepared {
		result.HasPreparedFinalization = true
	}
	if preparedWarn != "" {
		result.Warnings = append(result.Warnings, preparedWarn)
	}
}

func (s *Service) assignAnimeResultPlan(
	hash string,
	result *domain.AnimeAnalysisResult,
	plan *domain.AnimeEnrichmentPlan,
	unavailableReason string,
) {
	if result.HasPreparedFinalization {
		result.Plan = nil
		result.BuildEpisodesCount = 0
		result.PlanUnavailableReason = preparedFinalizationPlanReason
		return
	}
	if plan != nil {
		plan.Snapshot = s.buildInputSnapshot(hash, result.AllFiles)
		result.BuildEpisodesCount = plan.BuildEpisodesCount
	}
	result.Plan = plan
	result.PlanUnavailableReason = unavailableReason
}

func (s *Service) checkPreparedRemuxFinalization(ctx context.Context, hash string) (hasPrepared bool, warning string) {
	if s.history == nil {
		return false, ""
	}
	staged, err := s.history.GetRemuxFinalization(ctx, hash)
	if err != nil {
		if errors.Is(err, domain.ErrHistoryRemuxStageConflict) {
			return true, "Для этой загрузки уже подготовлена финализация переупаковки — подтверждение нового плана заблокировано."
		}
		s.log.WarnContext(ctx, "failed to check prepared remux finalization", "hash", hash, "error", err)
		return false, "Не удалось проверить наличие подготовленной финализации переупаковки — подтверждение может быть отклонено при конфликте стадии."
	}
	if staged != nil {
		return true, "Для этой загрузки уже подготовлена финализация переупаковки — подтверждение нового плана заблокировано."
	}
	return false, ""
}

func (s *Service) applyRemuxReuseStatus(ctx context.Context, hash string, result *domain.AnimeAnalysisResult) {
	if s.history == nil {
		return
	}

	checkpoint, err := s.history.GetIncompleteRemux(ctx, hash)
	if err != nil {
		s.log.WarnContext(ctx, "failed to read incomplete remux history", "hash", hash, "error", err)
		result.Warnings = append(result.Warnings, "Не удалось прочитать историю незавершённой переупаковки — статус переиспользования MKV недоступен, потребуется полная сборка.")
		return
	}

	var targetDir string
	if checkpoint != nil && len(checkpoint.CompletedEpisodes) > 0 {
		result.HasIncompleteRemuxHistory = true
		if result.Plan == nil {
			return
		}
		result.Plan.HasIncompleteRemuxHistory = true

		completedByEp := make(map[int]domain.AnimeCompletedEpisodeRecord, len(checkpoint.CompletedEpisodes))
		for i := range checkpoint.CompletedEpisodes {
			rec := checkpoint.CompletedEpisodes[i]
			completedByEp[rec.EpisodeNumber] = rec
		}

		var accessWarning string
		targetDir, accessWarning = s.resolveCurrentRemuxTargetDir(ctx, result.Plan.Title, result.Plan.SeasonCode)

		reusableCount := 0
		buildCount := 0
		var rebuildEpisodes []string

		for i := range result.Plan.Episodes {
			ep := &result.Plan.Episodes[i]
			prev, found := completedByEp[ep.EpisodeNumber]
			if !found {
				ep.ReuseReady = false
				ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsBuild
				buildCount++
				continue
			}

			epWarning, needsRebuild := s.evaluateEpisodeRemuxReuse(ctx, ep, checkpoint, &prev, targetDir, accessWarning != "")
			if accessWarning == "" && epWarning != "" {
				accessWarning = epWarning
			}
			if ep.ReuseReady {
				reusableCount++
				continue
			}
			buildCount++
			if needsRebuild {
				rebuildEpisodes = append(rebuildEpisodes, ep.EpisodeCode)
			}
		}

		result.ReusableEpisodesCount = reusableCount
		result.BuildEpisodesCount = buildCount
		result.Plan.ReusableEpisodesCount = reusableCount
		result.Plan.BuildEpisodesCount = buildCount

		appendRemuxReuseWarnings(result, accessWarning, rebuildEpisodes)
	}

	if result.Plan == nil {
		return
	}
	s.appendSupersededRemuxWarning(ctx, hash, result, targetDir)
}

func appendRemuxReuseWarnings(
	result *domain.AnimeAnalysisResult,
	accessWarning string,
	rebuildEpisodes []string,
) {
	if accessWarning != "" {
		result.Warnings = append(result.Warnings, accessWarning)
	}
	if len(rebuildEpisodes) > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"Параметры сборки или целевой путь изменились, либо готовые MKV отсутствуют/повреждены для эпизодов (%s) — потребуется их пересборка.",
			strings.Join(rebuildEpisodes, ", "),
		))
	}
}

func (s *Service) appendSupersededRemuxWarning(
	ctx context.Context,
	hash string,
	result *domain.AnimeAnalysisResult,
	resolvedTargetDir string,
) {
	artifacts, err := s.history.ListExternalArtifacts(ctx, domain.CategoryAnime, hash)
	if err != nil {
		s.log.WarnContext(ctx, "failed to list remux external artifacts", "hash", hash, "error", err)
		return
	}
	if len(artifacts) == 0 {
		return
	}

	targetDir := resolvedTargetDir
	if targetDir == "" {
		targetDir, _ = s.resolveCurrentRemuxTargetDir(ctx, result.Plan.Title, result.Plan.SeasonCode)
	}

	if superseded := collectSupersededRemuxArtifacts(artifacts, result.Plan, targetDir); len(superseded) > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"Прежние файлы прошлой незавершённой переупаковки (%s) не входят в текущий план и будут удалены после успешного завершения новой обработки.",
			strings.Join(superseded, ", "),
		))
	}
}

func collectSupersededRemuxArtifacts(
	artifacts []domain.ExternalArtifact,
	plan *domain.AnimeEnrichmentPlan,
	targetDir string,
) []string {
	if len(artifacts) == 0 || plan == nil {
		return nil
	}

	keepKeys := buildPlannedRemuxKeepKeys(plan, targetDir)
	seen := make(map[string]struct{})
	var superseded []string
	for i := range artifacts {
		art := &artifacts[i]
		if !isRemuxArtifactKind(art.Kind) || !art.Identity.IsComplete() {
			continue
		}
		cleanPath := filepath.Clean(strings.TrimSpace(art.FilePath))
		if cleanPath == "" || cleanPath == "." {
			continue
		}
		key := normalizeAnalysisPathKey(cleanPath)
		if _, dup := seen[key]; dup {
			continue
		}
		if _, kept := keepKeys[key]; kept {
			continue
		}
		if _, err := os.Lstat(cleanPath); err != nil {
			continue
		}
		seen[key] = struct{}{}
		superseded = append(superseded, filepath.Base(cleanPath))
	}
	sort.Strings(superseded)
	return superseded
}

func buildPlannedRemuxKeepKeys(plan *domain.AnimeEnrichmentPlan, targetDir string) map[string]struct{} {
	keep := make(map[string]struct{}, len(plan.Episodes)+len(plan.ExtraFiles)+1)
	if targetDir == "" {
		return keep
	}
	for i := range plan.Episodes {
		if epName, err := domain.ResolveAnimeRemuxEpisodeTargetName(&plan.Episodes[i]); err == nil {
			keep[normalizeAnalysisPathKey(filepath.Join(targetDir, epName))] = struct{}{}
		}
	}
	if posterSrc := strings.TrimSpace(strings.ReplaceAll(plan.PosterFile, "\\", "/")); posterSrc != "" {
		ext := normalizedSourceExt(posterSrc)
		if ext == "" {
			ext = ".jpg"
		}
		keep[normalizeAnalysisPathKey(filepath.Join(targetDir, "poster"+ext))] = struct{}{}
	}
	if len(plan.ExtraFiles) > 0 {
		extrasDir := filepath.Join(targetDir, "extras")
		usedExtras := make(map[string]struct{}, len(plan.ExtraFiles))
		for _, rawExtra := range plan.ExtraFiles {
			extraSrc := strings.TrimSpace(strings.ReplaceAll(rawExtra, "\\", "/"))
			if extraSrc == "" {
				continue
			}
			baseName := domain.SanitizePathComponent(path.Base(extraSrc))
			if baseName == "" {
				baseName = "extra" + normalizedSourceExt(extraSrc)
			}
			dedupName := uniqueAnalysisTargetName(baseName, usedExtras)
			keep[normalizeAnalysisPathKey(filepath.Join(extrasDir, dedupName))] = struct{}{}
		}
	}
	return keep
}

func uniqueAnalysisTargetName(fileName string, used map[string]struct{}) string {
	ext := path.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	candidate := fileName
	if _, exists := used[strings.ToLower(candidate)]; !exists {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		if _, exists := used[strings.ToLower(numbered)]; !exists {
			used[strings.ToLower(numbered)] = struct{}{}
			return numbered
		}
	}
}

func isRemuxArtifactKind(kind domain.ExternalArtifactKind) bool {
	return kind == domain.ArtifactRemuxEpisode || kind == domain.ArtifactRemuxPoster || kind == domain.ArtifactRemuxExtra
}

func normalizeAnalysisPathKey(rawPath string) string {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

func (s *Service) evaluateEpisodeRemuxReuse(
	ctx context.Context,
	ep *domain.AnimeEpisodePlan,
	checkpoint *domain.AnimeRemuxCheckpoint,
	prev *domain.AnimeCompletedEpisodeRecord,
	targetDir string,
	rootUnavailable bool,
) (accessWarning string, needsRebuild bool) {
	currentTargetPath := ""
	if targetDir != "" {
		epName, nameErr := domain.ResolveAnimeRemuxEpisodeTargetName(ep)
		if nameErr != nil {
			s.log.WarnContext(ctx, "failed to resolve current remux episode target name", "episode", ep.EpisodeCode, "error", nameErr)
		} else {
			currentTargetPath = filepath.Join(targetDir, epName)
			ep.ExistingTargetPath = currentTargetPath
		}
	}

	if prev.BuildFingerprint == "" || prev.BuildFingerprint != ep.BuildFingerprint {
		ep.ReuseReady = false
		ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsRebuild
		return "", true
	}

	if rootUnavailable || currentTargetPath == "" {
		ep.ReuseReady = false
		ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsBuild
		if !rootUnavailable {
			return "Не удалось определить актуальный целевой путь переупаковки — проверить сохранность готовых MKV сейчас невозможно, подтверждение плана не заблокировано.", false
		}
		return "", false
	}

	recordedPath := strings.TrimSpace(prev.TargetFilePath)
	if recordedPath == "" && strings.TrimSpace(checkpoint.TargetPath) != "" {
		recordedPath = filepath.Join(checkpoint.TargetPath, ep.RemuxTargetName)
	}
	if recordedPath == "" || normalizeAnalysisPathKey(recordedPath) != normalizeAnalysisPathKey(currentTargetPath) {
		ep.ReuseReady = false
		ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsRebuild
		return "", true
	}

	status, checkErr := s.checker.CheckMKV(ctx, currentTargetPath, prev.FileSize)
	if checkErr != nil {
		s.log.WarnContext(ctx, "failed to check existing remux mkv", "episode", ep.EpisodeCode, "path", currentTargetPath, "error", checkErr)
		ep.ReuseReady = false
		ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsBuild
		return "Целевой каталог или готовый MKV-файл временно недоступен для чтения — проверить сохранность готовых MKV сейчас невозможно, пропуск сборки не гарантируется (подтверждение плана не заблокировано).", false
	}
	if status == domain.RemuxFileIntact {
		ep.ReuseReady = true
		ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusReuseReady
		return "", false
	}

	ep.ReuseReady = false
	ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsRebuild
	return "", true
}

func (s *Service) resolveCurrentRemuxTargetDir(ctx context.Context, title, seasonCode string) (targetDir, warning string) {
	targetRoot, warning := s.resolveCurrentRemuxCategoryPath(ctx)
	if targetRoot == "" {
		return "", warning
	}
	resolvedDir, err := domain.BuildAnimeRemuxTargetDir(targetRoot, title, seasonCode)
	if err != nil {
		s.log.WarnContext(ctx, "failed to resolve current remux target dir", "error", err)
		return "", "Не удалось определить актуальный целевой каталог переупаковки — проверить сохранность готовых MKV сейчас невозможно, подтверждение плана не заблокировано."
	}
	return resolvedDir, ""
}

func (s *Service) resolveCurrentRemuxCategoryPath(ctx context.Context) (targetRoot, warning string) {
	if strings.TrimSpace(s.opts.EnrichedCategory) == "" || s.torrents == nil {
		return "", "Целевая категория переупаковки не настроена — проверить переиспользование готовых MKV невозможно, подтверждение плана остаётся доступным."
	}

	catSavePath, err := s.torrents.GetCategorySavePath(ctx, s.opts.EnrichedCategory)
	if err != nil {
		s.log.WarnContext(ctx, "failed to read target anime category save path", "category", s.opts.EnrichedCategory, "error", err)
		if errors.Is(err, domain.ErrAnalysisTargetCategoryNotSet) {
			return "", "Путь сохранения целевой категории аниме не задан в qBittorrent — проверить переиспользование готовых MKV невозможно, подтверждение плана остаётся доступным."
		}
		return "", "Не удалось получить актуальный путь целевой категории из qBittorrent — проверить переиспользование готовых MKV сейчас невозможно, подтверждение плана остаётся доступным."
	}

	trimmedPath := strings.TrimSpace(catSavePath)
	if trimmedPath == "" {
		return "", "Путь сохранения целевой категории аниме не задан в qBittorrent — проверить переиспользование готовых MKV невозможно, подтверждение плана остаётся доступным."
	}

	if s.checker == nil {
		return "", "Проверщик готовых MKV недоступен — проверить переиспользование готовых MKV сейчас невозможно, подтверждение плана остаётся доступным."
	}
	if dirErr := s.checker.CheckDir(ctx, trimmedPath); dirErr != nil {
		s.log.WarnContext(ctx, "target anime category directory is unavailable", "category", s.opts.EnrichedCategory, "path", trimmedPath, "error", dirErr)
		return "", "Целевой каталог переупаковки временно недоступен для чтения — проверить сохранность готовых MKV сейчас невозможно, пропуск сборки не гарантируется (подтверждение плана не заблокировано)."
	}

	return filepath.Clean(trimmedPath), ""
}

func appendGroupTracksForEpisode(
	dst []domain.AnimeEpisodeTrackPlan,
	kind domain.AnimeTrackKind,
	groupOrder []string,
	byGroup map[string][]mediaparse.AnimeMediaMatch,
	title, season, epStr string,
) ([]domain.AnimeEpisodeTrackPlan, bool) {
	for _, groupName := range groupOrder {
		matches := byGroup[groupName]
		if len(matches) == 0 {
			continue
		}
		sorted := append([]mediaparse.AnimeMediaMatch(nil), matches...)
		sort.Slice(sorted, func(i, j int) bool {
			return sorted[i].Path < sorted[j].Path
		})
		for _, m := range sorted {
			flatName, ok := mediaparse.FormatAnimeTrackTargetName(title, season, epStr, m.Language, m.GroupName, normalizedSourceExt(m.Path))
			if !ok {
				return nil, false
			}
			dst = append(dst, domain.AnimeEpisodeTrackPlan{
				Kind:           kind,
				Group:          m.GroupName,
				Language:       m.Language,
				SourcePath:     m.Path,
				FlatTargetName: flatName,
			})
		}
	}
	return dst, true
}

func selectDisplayTargetName(ep *domain.AnimeEpisodePlan, strategy domain.AnimeStrategy) string {
	if strategy == domain.StrategyRemux {
		return ep.RemuxTargetName
	}
	return ep.FlatVideoTarget
}

func enabledGroupNames(groups []domain.AnimeGroupSummary) []string {
	var names []string
	for _, g := range groups {
		if g.Enabled {
			names = append(names, g.Name)
		}
	}
	return names
}

func hasIncompleteGroupCoverage(voiceGroups, subtitleGroups []domain.AnimeGroupSummary) bool {
	for _, g := range voiceGroups {
		if g.Enabled && len(g.MissingEpisodeNumbers) > 0 {
			return true
		}
	}
	for _, g := range subtitleGroups {
		if g.Enabled && len(g.MissingEpisodeNumbers) > 0 {
			return true
		}
	}
	return false
}

func isCleanAnimeSuccess(
	hasEpisodeConflict bool,
	missingEpisodes []int,
	unmatchedTracks []domain.AnimeFileEntry,
	unrecognizedMedia []domain.AnimeFileEntry,
	voiceGroups []domain.AnimeGroupSummary,
	subtitleGroups []domain.AnimeGroupSummary,
	mixedSeasons bool,
	title, season string,
	plan *domain.AnimeEnrichmentPlan,
	skippedEpisodesCount int,
) bool {
	return !hasEpisodeConflict &&
		skippedEpisodesCount == 0 &&
		len(missingEpisodes) == 0 &&
		len(unmatchedTracks) == 0 &&
		len(unrecognizedMedia) == 0 &&
		!hasIncompleteGroupCoverage(voiceGroups, subtitleGroups) &&
		!mixedSeasons &&
		strings.TrimSpace(title) != "" &&
		strings.TrimSpace(season) != "" &&
		plan != nil
}
