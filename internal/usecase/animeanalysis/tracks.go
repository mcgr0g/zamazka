package animeanalysis

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

func indexEpisodeSelections(selections []domain.AnimeEpisodeSelection) map[int]map[string]domain.AnimeVideoRole {
	if len(selections) == 0 {
		return nil
	}
	out := make(map[int]map[string]domain.AnimeVideoRole, len(selections))
	for _, sel := range selections {
		if len(sel.Videos) == 0 {
			continue
		}
		byPath := out[sel.EpisodeNumber]
		if byPath == nil {
			byPath = make(map[string]domain.AnimeVideoRole, len(sel.Videos))
			out[sel.EpisodeNumber] = byPath
		}
		for _, v := range sel.Videos {
			if v.Path != "" {
				byPath[v.Path] = v.Role
			}
		}
	}
	return out
}

type episodeGroupBuildResult struct {
	groups               []domain.AnimeEpisodeConflictGroup
	conflictGroups       []domain.AnimeEpisodeConflictGroup
	videoEntries         []domain.AnimeFileEntry
	userExtraEntries     []domain.AnimeFileEntry
	activeEpisodes       []int
	skippedEpisodesCount int
	hasAnyConflict       bool
}

func buildEpisodeGroups(
	matched []mediaparse.AnimeMediaMatch,
	sizeByPath map[string]int64,
	selectionByEp map[int]map[string]domain.AnimeVideoRole,
	title, season string,
	defaultStrategy domain.AnimeStrategy,
) episodeGroupBuildResult {
	byEp := make(map[int][]mediaparse.AnimeMediaMatch)
	epNumbers := make([]int, 0)
	for _, m := range matched {
		if _, exists := byEp[m.EpisodeNum]; !exists {
			epNumbers = append(epNumbers, m.EpisodeNum)
		}
		byEp[m.EpisodeNum] = append(byEp[m.EpisodeNum], m)
	}
	sort.Ints(epNumbers)

	res := episodeGroupBuildResult{
		groups:         make([]domain.AnimeEpisodeConflictGroup, 0, len(epNumbers)),
		videoEntries:   make([]domain.AnimeFileEntry, 0, len(matched)),
		activeEpisodes: make([]int, 0, len(epNumbers)),
	}

	for _, epNum := range epNumbers {
		videos := byEp[epNum]
		hasConflict := len(videos) >= 2
		if hasConflict {
			res.hasAnyConflict = true
		}

		selMap := selectionByEp[epNum]
		selectedMain := resolveSelectedMainVideo(videos, sizeByPath, selMap)
		if selectedMain != "" {
			res.activeEpisodes = append(res.activeEpisodes, epNum)
		} else {
			res.skippedEpisodesCount++
		}

		targetName := formatGroupTargetName(title, season, epNum, selectedMain, defaultStrategy)
		videoRoles := make(map[string]domain.AnimeVideoRole, len(videos))
		groupEntries := make([]domain.AnimeFileEntry, 0, len(videos))

		for _, v := range videos {
			videoRole, fileRole, reason := resolveVideoEntryRole(v.Path, selectedMain, selMap)
			videoRoles[v.Path] = videoRole
			entry := domain.AnimeFileEntry{
				Path:             v.Path,
				Size:             sizeByPath[v.Path],
				Role:             fileRole,
				RoleReason:       reason,
				ExtractedTitle:   v.Title,
				ExtractedSeason:  v.Season,
				ExtractedEpisode: v.Episode,
				EpisodeNumber:    v.EpisodeNum,
				HasEpisode:       true,
			}
			groupEntries = append(groupEntries, entry)
			res.videoEntries = append(res.videoEntries, entry)
			if videoRole == domain.AnimeVideoRoleExtra {
				res.userExtraEntries = append(res.userExtraEntries, entry)
			}
		}

		group := domain.AnimeEpisodeConflictGroup{
			EpisodeNumber: epNum,
			EpisodeCode:   fmt.Sprintf("E%02d", epNum),
			SelectedMain:  selectedMain,
			TargetName:    targetName,
			HasConflict:   hasConflict,
			Videos:        groupEntries,
			VideoRoles:    videoRoles,
		}
		res.groups = append(res.groups, group)
		if hasConflict {
			res.conflictGroups = append(res.conflictGroups, group)
		}
	}

	return res
}

func resolveSelectedMainVideo(videos []mediaparse.AnimeMediaMatch, sizeByPath map[string]int64, selMap map[string]domain.AnimeVideoRole) string {
	if len(selMap) > 0 {
		for _, v := range videos {
			if selMap[v.Path] == domain.AnimeVideoRoleMain {
				return v.Path
			}
		}
		return ""
	}
	return selectLargestVideo(videos, sizeByPath)
}

func resolveVideoEntryRole(videoPath, selectedMain string, selMap map[string]domain.AnimeVideoRole) (domain.AnimeVideoRole, domain.AnimeFileRole, string) {
	if videoPath == selectedMain {
		return domain.AnimeVideoRoleMain, domain.AnimeFileRoleMain, "Основной видеофайл эпизода"
	}
	if len(selMap) > 0 && selMap[videoPath] == domain.AnimeVideoRoleExtra {
		return domain.AnimeVideoRoleExtra, domain.AnimeFileRoleExtra, "Бонусное видео (extra, выбрано пользователем)"
	}
	if len(selMap) > 0 && selMap[videoPath] == domain.AnimeVideoRoleSkip {
		return domain.AnimeVideoRoleSkip, domain.AnimeFileRoleSkip, "Видеофайл пропущен пользователем"
	}
	return domain.AnimeVideoRoleSkip, domain.AnimeFileRoleSkip, "Лишний видеофайл эпизода (будет пропущен)"
}

func selectLargestVideo(videos []mediaparse.AnimeMediaMatch, sizeByPath map[string]int64) string {
	if len(videos) == 0 {
		return ""
	}
	bestPath := videos[0].Path
	bestSize := sizeByPath[bestPath]
	for _, v := range videos[1:] {
		sz := sizeByPath[v.Path]
		if sz > bestSize || (sz == bestSize && v.Path < bestPath) {
			bestSize = sz
			bestPath = v.Path
		}
	}
	return bestPath
}

func formatGroupTargetName(title, season string, epNum int, selectedMain string, strategy domain.AnimeStrategy) string {
	if selectedMain == "" || title == "" || season == "" {
		return ""
	}
	epStr := strconv.Itoa(epNum)
	if strategy == domain.StrategyRemux {
		name, ok := mediaparse.FormatAnimeRemuxTargetName(title, season, epStr)
		if ok {
			return name
		}
		return ""
	}
	base, ok := mediaparse.FormatAnimeEpisodeBaseName(title, season, epStr)
	if !ok {
		return ""
	}
	return base + normalizedSourceExt(selectedMain)
}

func findMissingEpisodes(groups []domain.AnimeEpisodeConflictGroup) []int {
	if len(groups) < 2 {
		return nil
	}
	minEp := groups[0].EpisodeNumber
	maxEp := groups[len(groups)-1].EpisodeNumber
	if maxEp-minEp+1 == len(groups) {
		return nil
	}

	present := make(map[int]struct{}, len(groups))
	for _, g := range groups {
		present[g.EpisodeNumber] = struct{}{}
	}

	var missing []int
	for ep := minEp; ep <= maxEp; ep++ {
		if _, ok := present[ep]; !ok {
			missing = append(missing, ep)
		}
	}
	return missing
}

type trackAnalysisResult struct {
	audioMatched     []mediaparse.AnimeMediaMatch
	audioUnmatched   []mediaparse.AnimeMediaMatch
	subMatched       []mediaparse.AnimeMediaMatch
	subUnmatched     []mediaparse.AnimeMediaMatch
	audioEntries     []domain.AnimeFileEntry
	subEntries       []domain.AnimeFileEntry
	unmatchedEntries []domain.AnimeFileEntry
	audioByEpisode   map[int]map[string][]mediaparse.AnimeMediaMatch
	subsByEpisode    map[int]map[string][]mediaparse.AnimeMediaMatch
}

func analyzeTracks(outcome *mediaparse.AnimeParseOutcome, sizeByPath map[string]int64, activeEpisodes []int) trackAnalysisResult {
	activeSet := make(map[int]struct{}, len(activeEpisodes))
	for _, ep := range activeEpisodes {
		activeSet[ep] = struct{}{}
	}

	res := trackAnalysisResult{
		audioByEpisode: make(map[int]map[string][]mediaparse.AnimeMediaMatch),
		subsByEpisode:  make(map[int]map[string][]mediaparse.AnimeMediaMatch),
	}

	partitionTrackKind(
		outcome.MatchedAudio,
		domain.AnimeTrackKindAudio,
		domain.AnimeFileRoleAudio,
		"Внешняя звуковая дорожка",
		activeSet,
		sizeByPath,
		&res.audioMatched,
		&res.audioUnmatched,
		&res.audioEntries,
		&res.unmatchedEntries,
		res.audioByEpisode,
	)

	partitionTrackKind(
		outcome.MatchedSubtitles,
		domain.AnimeTrackKindSubtitles,
		domain.AnimeFileRoleSubtitles,
		"Внешние субтитры",
		activeSet,
		sizeByPath,
		&res.subMatched,
		&res.subUnmatched,
		&res.subEntries,
		&res.unmatchedEntries,
		res.subsByEpisode,
	)

	return res
}

func partitionTrackKind(
	tracks []mediaparse.AnimeMediaMatch,
	kind domain.AnimeTrackKind,
	matchedRole domain.AnimeFileRole,
	matchedReason string,
	activeSet map[int]struct{},
	sizeByPath map[string]int64,
	matchedOut *[]mediaparse.AnimeMediaMatch,
	unmatchedOut *[]mediaparse.AnimeMediaMatch,
	matchedEntries *[]domain.AnimeFileEntry,
	unmatchedEntries *[]domain.AnimeFileEntry,
	byEpisode map[int]map[string][]mediaparse.AnimeMediaMatch,
) {
	for _, tr := range tracks {
		entry := domain.AnimeFileEntry{
			Path:             tr.Path,
			Size:             sizeByPath[tr.Path],
			TrackKind:        kind,
			GroupName:        tr.GroupName,
			Language:         tr.Language,
			ExtractedTitle:   tr.Title,
			ExtractedSeason:  tr.Season,
			ExtractedEpisode: tr.Episode,
			EpisodeNumber:    tr.EpisodeNum,
			HasEpisode:       true,
		}
		if _, ok := activeSet[tr.EpisodeNum]; ok {
			entry.Role = matchedRole
			entry.RoleReason = matchedReason
			*matchedOut = append(*matchedOut, tr)
			*matchedEntries = append(*matchedEntries, entry)
			if byEpisode[tr.EpisodeNum] == nil {
				byEpisode[tr.EpisodeNum] = make(map[string][]mediaparse.AnimeMediaMatch)
			}
			byEpisode[tr.EpisodeNum][tr.GroupName] = append(byEpisode[tr.EpisodeNum][tr.GroupName], tr)
			continue
		}

		entry.Role = domain.AnimeFileRoleUnmatchedTrack
		entry.RoleReason = "Дорожка без подходящего основного видеоэпизода (выпадает из плана)"
		*unmatchedOut = append(*unmatchedOut, tr)
		*unmatchedEntries = append(*unmatchedEntries, entry)
	}
}

func buildGroupSummaries(
	kind domain.AnimeTrackKind,
	matched []mediaparse.AnimeMediaMatch,
	unmatched []mediaparse.AnimeMediaMatch,
	activeEpisodes []int,
) []domain.AnimeGroupSummary {
	coveredByGroup := make(map[string]map[int]struct{})
	unmatchedCountByGroup := make(map[string]int)
	groupSet := make(map[string]struct{})

	for _, tr := range matched {
		groupSet[tr.GroupName] = struct{}{}
		if coveredByGroup[tr.GroupName] == nil {
			coveredByGroup[tr.GroupName] = make(map[int]struct{})
		}
		coveredByGroup[tr.GroupName][tr.EpisodeNum] = struct{}{}
	}
	for _, tr := range unmatched {
		groupSet[tr.GroupName] = struct{}{}
		unmatchedCountByGroup[tr.GroupName]++
	}

	if len(groupSet) == 0 {
		return nil
	}

	names := make([]string, 0, len(groupSet))
	for name := range groupSet {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		li := strings.ToLower(names[i])
		lj := strings.ToLower(names[j])
		if li != lj {
			return li < lj
		}
		return names[i] < names[j]
	})

	totalEpisodes := len(activeEpisodes)
	summaries := make([]domain.AnimeGroupSummary, 0, len(names))
	for idx, name := range names {
		covered := coveredByGroup[name]
		var missing []int
		coverageCount := 0
		for _, ep := range activeEpisodes {
			if _, ok := covered[ep]; ok {
				coverageCount++
			} else {
				missing = append(missing, ep)
			}
		}
		summaries = append(summaries, domain.AnimeGroupSummary{
			Kind:                  kind,
			Name:                  name,
			Enabled:               true,
			Order:                 idx + 1,
			CoverageCount:         coverageCount,
			TotalEpisodes:         totalEpisodes,
			MissingEpisodeNumbers: missing,
			UnmatchedTrackCount:   unmatchedCountByGroup[name],
		})
	}
	return summaries
}

func applyGroupPreferences(groups []domain.AnimeGroupSummary, prefs []domain.AnimeGroupPreference) []domain.AnimeGroupSummary {
	if len(groups) == 0 || len(prefs) == 0 {
		return groups
	}

	prefByName := make(map[string]domain.AnimeGroupPreference, len(prefs))
	maxOrder := 0
	for _, pref := range prefs {
		prefByName[pref.Name] = pref
		if pref.Order > maxOrder {
			maxOrder = pref.Order
		}
	}

	type orderedGroup struct {
		summary      domain.AnimeGroupSummary
		sortOrder    int
		defaultOrder int
	}

	ordered := make([]orderedGroup, 0, len(groups))
	for _, g := range groups {
		sortOrder := maxOrder + g.Order
		if pref, ok := prefByName[g.Name]; ok {
			g.Enabled = pref.Enabled
			sortOrder = pref.Order
		}
		ordered = append(ordered, orderedGroup{
			summary:      g,
			sortOrder:    sortOrder,
			defaultOrder: g.Order,
		})
	}

	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].sortOrder != ordered[j].sortOrder {
			return ordered[i].sortOrder < ordered[j].sortOrder
		}
		return ordered[i].defaultOrder < ordered[j].defaultOrder
	})

	out := make([]domain.AnimeGroupSummary, len(ordered))
	for idx, item := range ordered {
		item.summary.Order = idx + 1
		out[idx] = item.summary
	}
	return out
}

func disabledGroupSet(groups []domain.AnimeGroupSummary) map[string]struct{} {
	if len(groups) == 0 {
		return nil
	}
	disabled := make(map[string]struct{})
	for _, g := range groups {
		if !g.Enabled {
			disabled[g.Name] = struct{}{}
		}
	}
	return disabled
}

func markDisabledGroupTracks(entries []domain.AnimeFileEntry, groups []domain.AnimeGroupSummary) []string {
	if len(entries) == 0 || len(groups) == 0 {
		return nil
	}
	disabled := disabledGroupSet(groups)
	if len(disabled) == 0 {
		return nil
	}

	var skipped []string
	for i := range entries {
		if _, isDisabled := disabled[entries[i].GroupName]; isDisabled {
			entries[i].Role = domain.AnimeFileRoleSkip
			entries[i].RoleReason = "Дорожка отключённой группы (будет пропущена)"
			skipped = append(skipped, entries[i].Path)
		}
	}
	return skipped
}

func partitionExtraTracksByGroups(
	entries []domain.AnimeFileEntry,
	voiceGroups, subtitleGroups []domain.AnimeGroupSummary,
) (active []domain.AnimeFileEntry, skipped []string) {
	if len(entries) == 0 {
		return nil, nil
	}
	disabledVoice := disabledGroupSet(voiceGroups)
	disabledSub := disabledGroupSet(subtitleGroups)
	if len(disabledVoice) == 0 && len(disabledSub) == 0 {
		return entries, nil
	}

	active = make([]domain.AnimeFileEntry, 0, len(entries))
	for i := range entries {
		e := &entries[i]
		isDisabled := false
		if e.GroupName != "" {
			switch e.TrackKind {
			case domain.AnimeTrackKindAudio:
				_, isDisabled = disabledVoice[e.GroupName]
			case domain.AnimeTrackKindSubtitles:
				_, isDisabled = disabledSub[e.GroupName]
			}
		}
		if isDisabled {
			e.Role = domain.AnimeFileRoleSkip
			e.RoleReason = "Бонусная дорожка отключённой группы (будет пропущена)"
			skipped = append(skipped, e.Path)
			continue
		}
		active = append(active, *e)
	}
	return active, skipped
}

func collectAnimeIssues(
	episodeGroups []domain.AnimeEpisodeConflictGroup,
	missingEpisodes []int,
	voiceGroups []domain.AnimeGroupSummary,
	subtitleGroups []domain.AnimeGroupSummary,
	unmatchedTracks []domain.AnimeFileEntry,
	unrecognizedMedia []domain.AnimeFileEntry,
	title, season string,
	mixedSeasons, hasEpisodeConflict bool,
) (warnings, conflicts []string) {
	if mixedSeasons {
		conflicts = append(conflicts, "Обнаружены файлы разных сезонов — укажите номер сезона вручную.")
	}
	if hasEpisodeConflict {
		conflicts = append(conflicts, "Для некоторых эпизодов найдено несколько видеофайлов — выберите по одному основному файлу или назначьте роль лишним.")
	}
	if len(missingEpisodes) > 0 {
		conflicts = append(conflicts, "Обнаружены пропуски в нумерации эпизодов.")
	}
	conflicts = appendIncompleteGroupConflicts(conflicts, voiceGroups, "озвучка")
	conflicts = appendIncompleteGroupConflicts(conflicts, subtitleGroups, "субтитры")

	if strings.TrimSpace(title) == "" {
		conflicts = append(conflicts, "Не удалось определить название аниме.")
	}
	if strings.TrimSpace(season) == "" && !mixedSeasons {
		conflicts = append(conflicts, "Не удалось определить номер сезона.")
	}
	if len(episodeGroups) == 0 {
		conflicts = append(conflicts, "Не осталось ни одного основного эпизода для сборки.")
	}

	if len(unmatchedTracks) > 0 {
		warnings = append(warnings, "Обнаружены внешние дорожки без подходящего основного видеоэпизода — они исключены из плана.")
	}
	if len(unrecognizedMedia) > 0 {
		warnings = append(warnings, "Обнаружены нераспознанные медиафайлы, не подходящие под текущий паттерн — они исключены из плана.")
	}
	for _, g := range episodeGroups {
		if g.SelectedMain == "" {
			warnings = append(warnings, fmt.Sprintf("Эпизод %s пропущен (не выбран основной видеофайл).", g.EpisodeCode))
		}
	}
	return warnings, conflicts
}

func appendIncompleteGroupConflicts(conflicts []string, groups []domain.AnimeGroupSummary, label string) []string {
	for _, g := range groups {
		if g.Enabled && len(g.MissingEpisodeNumbers) > 0 {
			conflicts = append(conflicts, fmt.Sprintf("Группа %q (%s) покрывает не все эпизоды (%d из %d).", g.Name, label, g.CoverageCount, g.TotalEpisodes))
		}
	}
	return conflicts
}
