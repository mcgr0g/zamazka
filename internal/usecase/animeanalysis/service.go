package animeanalysis

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// TorrentDownload описывает метаданные раздачи, необходимые для анализа сложного аниме.
type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	Size     int64
	Progress float64
	State    string
}

// TorrentFile описывает один файл раздачи с относительным путём и размером.
type TorrentFile struct {
	Name string
	Size int64
}

// TorrentReader задаёт минимальный read-only интерфейс чтения раздачи и её файлов из торрент-клиента.
type TorrentReader interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
}

// RemuxHistoryReader задаёт read-only чтение контрольной точки сбойной или незавершённой переупаковки.
type RemuxHistoryReader interface {
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
}

// RemuxArtifactChecker задаёт read-only проверку наличия и целостности готового MKV-файла на диске.
type RemuxArtifactChecker interface {
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

// Options задаёт параметры прикладного сервиса анализа аниме.
type Options struct {
	DefaultStrategy domain.AnimeStrategy
}

// Service выполняет read-only анализ сложной аниме-загрузки, упорядочивание групп и подготовку плана.
type Service struct {
	torrents TorrentReader
	history  RemuxHistoryReader
	checker  RemuxArtifactChecker
	parser   *mediaparse.AnimeParser
	opts     Options
	log      *slog.Logger
	now      func() time.Time
}

// NewService создаёт сервис анализа сложного аниме.
func NewService(
	torrents TorrentReader,
	history RemuxHistoryReader,
	checker RemuxArtifactChecker,
	parser *mediaparse.AnimeParser,
	opts Options,
	log *slog.Logger,
) *Service {
	if parser == nil {
		parser = mediaparse.NewAnimeParser(nil, mediaparse.MediaExtensions{}, mediaparse.DefaultAnimeExtrasRules())
	}
	if opts.DefaultStrategy == "" {
		opts.DefaultStrategy = domain.StrategyFlatRename
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{
		torrents: torrents,
		history:  history,
		checker:  checker,
		parser:   parser,
		opts:     opts,
		log:      log,
		now:      time.Now,
	}
}

// AnalyzeAnime анализирует выбранную сложную аниме-загрузку без изменения торрента, истории и диска.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) AnalyzeAnime(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeAnalysisResult, error) {
	if s.torrents == nil {
		return domain.AnimeAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	hash := strings.TrimSpace(req.TorrentHash)
	s.log.DebugContext(ctx, "analyzing anime download", "hash", hash)

	dl, err := s.torrents.GetDownload(ctx, hash)
	if err != nil {
		return domain.AnimeAnalysisResult{}, err
	}
	files, err := s.torrents.GetFiles(ctx, hash)
	if err != nil {
		return domain.AnimeAnalysisResult{}, err
	}

	paths, sizeByPath, totalFileSize := indexFiles(files)
	totalSize := dl.Size
	if totalSize == 0 {
		totalSize = totalFileSize
	}

	classified := s.parser.ClassifyAnimeFiles(paths)
	outcome := s.parser.ParseAnimeWithStrategies(classified, dl.Name)

	result := initAnimeResult(&dl, len(files), totalSize, s.opts.DefaultStrategy, &classified, &outcome, s.parser.DefaultAnimePattern())
	extraEntries := buildExtraEntries(&classified, sizeByPath)
	fontEntries := buildSimpleEntries(classified.FontFiles, sizeByPath, domain.AnimeFileRoleFont, "Файл шрифта субтитров")
	nonMediaEntries := buildSimpleEntries(classified.NonMediaFiles, sizeByPath, domain.AnimeFileRoleIgnoredNonMedia, "Немедийный файл (игнорируется)")
	posterEntries := buildPosterEntries(classified.PosterFile, sizeByPath)

	result.ExtraFiles = extraEntries
	result.FontFiles = fontEntries
	result.IgnoredNonMediaFiles = nonMediaEntries

	unrecEntries := buildSimpleEntries(outcome.UnrecognizedMedia, sizeByPath, domain.AnimeFileRoleUnrecognized, "Не подходит под паттерн")
	result.UnrecognizedMedia = unrecEntries

	if len(classified.VideoFiles) == 0 || len(outcome.MatchedVideos) == 0 {
		populateUnrecognizedResult(&result, &classified, unrecEntries, extraEntries, posterEntries, fontEntries, nonMediaEntries)
		return result, nil
	}

	mixedSeasons := hasMixedExtractedSeasons(outcome.MatchedVideos)
	title, season := resolveAnimeMetadata(outcome.MatchedVideos, mixedSeasons)
	seasonCode := formatSeasonCode(season)
	result.Title = title
	result.Season = season
	result.SeasonCode = seasonCode

	episodeGroups, conflictGroups, videoEntries, activeEpisodes, hasEpisodeConflict := buildEpisodeGroups(
		outcome.MatchedVideos, sizeByPath, title, season, s.opts.DefaultStrategy,
	)
	missingEpisodes := findMissingEpisodes(episodeGroups)

	trackData := analyzeTracks(&outcome, sizeByPath, activeEpisodes)
	voiceGroups := buildGroupSummaries(domain.AnimeTrackKindAudio, trackData.audioMatched, trackData.audioUnmatched, activeEpisodes)
	subtitleGroups := buildGroupSummaries(domain.AnimeTrackKindSubtitles, trackData.subMatched, trackData.subUnmatched, activeEpisodes)

	result.VoiceGroups = voiceGroups
	result.SubtitleGroups = subtitleGroups
	result.EpisodeGroups = episodeGroups
	result.ConflictGroups = conflictGroups
	result.MissingEpisodes = missingEpisodes
	result.UnmatchedTracks = trackData.unmatchedEntries
	result.AllFiles = collectAllFiles(
		videoEntries,
		trackData.audioEntries,
		trackData.subEntries,
		trackData.unmatchedEntries,
		unrecEntries,
		extraEntries,
		posterEntries,
		fontEntries,
		nonMediaEntries,
	)

	warnings, conflicts := collectAnimeIssues(
		episodeGroups, missingEpisodes, voiceGroups, subtitleGroups,
		trackData.unmatchedEntries, unrecEntries, title, season, mixedSeasons, hasEpisodeConflict,
	)
	result.Warnings = append(result.Warnings, warnings...)
	result.Conflicts = conflicts

	plan, unavailableReason := buildAnimeEnrichmentPlan(&planBuildInput{
		hash:               dl.Hash,
		title:              title,
		season:             season,
		seasonCode:         seasonCode,
		defaultStrategy:    s.opts.DefaultStrategy,
		matchedPattern:     result.EditablePattern,
		posterFile:         classified.PosterFile,
		extraFiles:         collectPaths(extraEntries),
		fontFiles:          append([]string(nil), classified.FontFiles...),
		episodeGroups:      episodeGroups,
		missingEpisodes:    missingEpisodes,
		voiceGroups:        voiceGroups,
		subtitleGroups:     subtitleGroups,
		audioByEpisode:     trackData.audioByEpisode,
		subsByEpisode:      trackData.subsByEpisode,
		unmatchedTracks:    trackData.unmatchedEntries,
		unrecognizedMedia:  unrecEntries,
		mixedSeasons:       mixedSeasons,
		hasEpisodeConflict: hasEpisodeConflict,
	})
	result.Plan = plan
	result.PlanUnavailableReason = unavailableReason
	if plan != nil {
		result.BuildEpisodesCount = plan.BuildEpisodesCount
	}

	if isCleanAnimeSuccess(hasEpisodeConflict, missingEpisodes, trackData.unmatchedEntries, unrecEntries, voiceGroups, subtitleGroups, mixedSeasons, title, season, plan) {
		result.State = domain.AnimeAnalysisStateSuccess
	} else {
		result.State = domain.AnimeAnalysisStateConflicts
	}

	return result, nil
}

func initAnimeResult(
	dl *TorrentDownload,
	totalFiles int,
	totalSize int64,
	defaultStrategy domain.AnimeStrategy,
	classified *mediaparse.AnimeClassification,
	outcome *mediaparse.AnimeParseOutcome,
	defaultPattern string,
) domain.AnimeAnalysisResult {
	editablePattern := outcome.MatchedPattern
	if editablePattern == "" {
		editablePattern = defaultPattern
	}

	res := domain.AnimeAnalysisResult{
		TorrentHash:         dl.Hash,
		TorrentName:         dl.Name,
		Category:            dl.Category,
		TotalSize:           totalSize,
		TotalFiles:          totalFiles,
		DefaultStrategy:     defaultStrategy,
		MatchedStrategyName: outcome.MatchedStrategyName,
		MatchedPattern:      outcome.MatchedPattern,
		EditablePattern:     editablePattern,
		SampleFile:          pickSampleFile(classified, dl.Name),
		PosterFile:          classified.PosterFile,
	}

	if dl.Progress < 1 {
		res.IsIncomplete = true
		res.Warnings = append(res.Warnings, "Загрузка ещё не завершена (неполный прогресс) — план сформирован по текущему составу файлов.")
	}
	return res
}

func indexFiles(files []TorrentFile) (paths []string, sizeByPath map[string]int64, totalSize int64) {
	paths = make([]string, 0, len(files))
	sizeByPath = make(map[string]int64, len(files))
	for _, f := range files {
		paths = append(paths, f.Name)
		sizeByPath[f.Name] = f.Size
		totalSize += f.Size
	}
	return paths, sizeByPath, totalSize
}

func pickSampleFile(classified *mediaparse.AnimeClassification, fallback string) string {
	switch {
	case len(classified.VideoFiles) > 0:
		return classified.VideoFiles[0]
	case len(classified.AudioFiles) > 0:
		return classified.AudioFiles[0]
	case len(classified.SubtitleFiles) > 0:
		return classified.SubtitleFiles[0]
	case len(classified.NonMediaFiles) > 0:
		return classified.NonMediaFiles[0]
	default:
		return fallback
	}
}

func populateUnrecognizedResult(
	result *domain.AnimeAnalysisResult,
	classified *mediaparse.AnimeClassification,
	unrecEntries, extraEntries, posterEntries, fontEntries, nonMediaEntries []domain.AnimeFileEntry,
) {
	result.State = domain.AnimeAnalysisStateUnrecognized
	if len(classified.VideoFiles) == 0 {
		result.Warnings = append(result.Warnings, "В загрузке не найдено ни одного видеофайла по настроенным расширениям.")
		result.PlanUnavailableReason = "Нет видеофайлов для формирования плана обогащения."
	} else {
		result.Warnings = append(result.Warnings, "Ни одна настроенная стратегия аниме не распознала ни один видеофайл — ни один настроенный паттерн имён файлов не подошёл.")
		result.PlanUnavailableReason = "План недоступен, пока не распознан хотя бы один видеофайл."
	}
	result.AllFiles = collectAllFiles(unrecEntries, extraEntries, posterEntries, fontEntries, nonMediaEntries)
}

func hasMixedExtractedSeasons(matched []mediaparse.AnimeMediaMatch) bool {
	seen := make(map[int]struct{})
	for _, m := range matched {
		if !m.HasSeason {
			continue
		}
		seen[m.SeasonNum] = struct{}{}
		if len(seen) > 1 {
			return true
		}
	}
	return false
}

func resolveAnimeMetadata(matched []mediaparse.AnimeMediaMatch, mixedSeasons bool) (title, season string) {
	for _, m := range matched {
		if title == "" && m.Title != "" {
			title = m.Title
		}
		if !mixedSeasons && season == "" && m.HasSeason {
			season = m.Season
		}
		if title != "" && (mixedSeasons || season != "") {
			break
		}
	}
	return title, season
}

func formatSeasonCode(season string) string {
	n, err := strconv.Atoi(strings.TrimSpace(season))
	if err != nil || n < 0 {
		return ""
	}
	return fmt.Sprintf("S%02d", n)
}

func buildEpisodeGroups(
	matched []mediaparse.AnimeMediaMatch,
	sizeByPath map[string]int64,
	title, season string,
	defaultStrategy domain.AnimeStrategy,
) (
	groups []domain.AnimeEpisodeConflictGroup,
	conflictGroups []domain.AnimeEpisodeConflictGroup,
	videoEntries []domain.AnimeFileEntry,
	activeEpisodes []int,
	hasAnyConflict bool,
) {
	byEp := make(map[int][]mediaparse.AnimeMediaMatch)
	epNumbers := make([]int, 0)
	for _, m := range matched {
		if _, exists := byEp[m.EpisodeNum]; !exists {
			epNumbers = append(epNumbers, m.EpisodeNum)
		}
		byEp[m.EpisodeNum] = append(byEp[m.EpisodeNum], m)
	}
	sort.Ints(epNumbers)

	groups = make([]domain.AnimeEpisodeConflictGroup, 0, len(epNumbers))
	videoEntries = make([]domain.AnimeFileEntry, 0, len(matched))
	activeEpisodes = make([]int, 0, len(epNumbers))

	for _, epNum := range epNumbers {
		videos := byEp[epNum]
		hasConflict := len(videos) >= 2
		if hasConflict {
			hasAnyConflict = true
		}

		selectedMain := selectLargestVideo(videos, sizeByPath)
		if selectedMain != "" {
			activeEpisodes = append(activeEpisodes, epNum)
		}

		targetName := formatGroupTargetName(title, season, epNum, selectedMain, defaultStrategy)
		videoRoles := make(map[string]domain.AnimeVideoRole, len(videos))
		groupEntries := make([]domain.AnimeFileEntry, 0, len(videos))

		for _, v := range videos {
			role := domain.AnimeFileRoleSkip
			videoRole := domain.AnimeVideoRoleSkip
			reason := "Лишний видеофайл эпизода (будет пропущен)"
			if v.Path == selectedMain {
				role = domain.AnimeFileRoleMain
				videoRole = domain.AnimeVideoRoleMain
				reason = "Основной видеофайл эпизода"
			}
			videoRoles[v.Path] = videoRole
			entry := domain.AnimeFileEntry{
				Path:             v.Path,
				Size:             sizeByPath[v.Path],
				Role:             role,
				RoleReason:       reason,
				ExtractedTitle:   v.Title,
				ExtractedSeason:  v.Season,
				ExtractedEpisode: v.Episode,
				EpisodeNumber:    v.EpisodeNum,
				HasEpisode:       true,
			}
			groupEntries = append(groupEntries, entry)
			videoEntries = append(videoEntries, entry)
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
		groups = append(groups, group)
		if hasConflict {
			conflictGroups = append(conflictGroups, group)
		}
	}

	return groups, conflictGroups, videoEntries, activeEpisodes, hasAnyConflict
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

type planBuildInput struct {
	hash               string
	title              string
	season             string
	seasonCode         string
	defaultStrategy    domain.AnimeStrategy
	matchedPattern     string
	posterFile         string
	extraFiles         []string
	fontFiles          []string
	episodeGroups      []domain.AnimeEpisodeConflictGroup
	missingEpisodes    []int
	voiceGroups        []domain.AnimeGroupSummary
	subtitleGroups     []domain.AnimeGroupSummary
	audioByEpisode     map[int]map[string][]mediaparse.AnimeMediaMatch
	subsByEpisode      map[int]map[string][]mediaparse.AnimeMediaMatch
	unmatchedTracks    []domain.AnimeFileEntry
	unrecognizedMedia  []domain.AnimeFileEntry
	mixedSeasons       bool
	hasEpisodeConflict bool
}

func buildAnimeEnrichmentPlan(in *planBuildInput) (plan *domain.AnimeEnrichmentPlan, unavailableReason string) {
	if in.mixedSeasons {
		return nil, "Уточните номер сезона, чтобы сформировать план обогащения."
	}
	if strings.TrimSpace(in.title) == "" {
		return nil, "Укажите название аниме, чтобы сформировать итоговые имена Jellyfin."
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
		len(in.missingEpisodes) > 0 ||
		len(in.unmatchedTracks) > 0 ||
		len(in.unrecognizedMedia) > 0 ||
		hasIncompleteGroupCoverage(in.voiceGroups, in.subtitleGroups)

	return &domain.AnimeEnrichmentPlan{
		TorrentHash:            in.hash,
		Title:                  in.title,
		SeasonCode:             in.seasonCode,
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
	skipped = make([]string, 0, len(in.unmatchedTracks)+len(in.unrecognizedMedia))

	for i := range in.episodeGroups {
		g := &in.episodeGroups[i]
		if g.SelectedMain == "" {
			for j := range g.Videos {
				skipped = append(skipped, g.Videos[j].Path)
			}
			continue
		}

		epPlan, built := buildSingleEpisodePlan(g, in.title, in.season, selectedVoices, selectedSubs, in.audioByEpisode, in.subsByEpisode)
		if !built {
			return nil, nil, false
		}
		episodes = append(episodes, epPlan)

		for j := range g.Videos {
			if g.Videos[j].Path != g.SelectedMain {
				skipped = append(skipped, g.Videos[j].Path)
			}
		}
	}

	skipped = append(skipped, collectPaths(in.unmatchedTracks)...)
	skipped = append(skipped, collectPaths(in.unrecognizedMedia)...)
	return episodes, skipped, true
}

func buildSingleEpisodePlan(
	g *domain.AnimeEpisodeConflictGroup,
	title, season string,
	selectedVoices, selectedSubs []string,
	audioByEpisode, subsByEpisode map[int]map[string][]mediaparse.AnimeMediaMatch,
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

	return domain.AnimeEpisodePlan{
		EpisodeNumber:   g.EpisodeNumber,
		EpisodeCode:     g.EpisodeCode,
		VideoSourcePath: g.SelectedMain,
		BaseTargetName:  baseName,
		RemuxTargetName: remuxName,
		FlatVideoTarget: baseName + normalizedSourceExt(g.SelectedMain),
		Tracks:          tracks,
		RemuxStatus:     domain.AnimeEpisodeRemuxStatusNeedsBuild,
		ReuseReady:      false,
	}, true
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
) bool {
	return !hasEpisodeConflict &&
		len(missingEpisodes) == 0 &&
		len(unmatchedTracks) == 0 &&
		len(unrecognizedMedia) == 0 &&
		!hasIncompleteGroupCoverage(voiceGroups, subtitleGroups) &&
		!mixedSeasons &&
		strings.TrimSpace(title) != "" &&
		strings.TrimSpace(season) != "" &&
		plan != nil
}

func buildExtraEntries(classified *mediaparse.AnimeClassification, sizeByPath map[string]int64) []domain.AnimeFileEntry {
	total := len(classified.ExtraVideos) + len(classified.ExtraTracks)
	entries := make([]domain.AnimeFileEntry, 0, total)
	for _, p := range classified.ExtraVideos {
		entries = append(entries, domain.AnimeFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       domain.AnimeFileRoleExtra,
			RoleReason: "Бонусное видео (extra)",
		})
	}
	for _, p := range classified.ExtraTracks {
		entries = append(entries, domain.AnimeFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       domain.AnimeFileRoleExtra,
			RoleReason: "Бонусная дорожка (extra)",
		})
	}
	return entries
}

func buildPosterEntries(posterPath string, sizeByPath map[string]int64) []domain.AnimeFileEntry {
	if posterPath == "" {
		return nil
	}
	return []domain.AnimeFileEntry{
		{
			Path:       posterPath,
			Size:       sizeByPath[posterPath],
			Role:       domain.AnimeFileRolePoster,
			RoleReason: "Постер релиза",
		},
	}
}

func buildSimpleEntries(paths []string, sizeByPath map[string]int64, role domain.AnimeFileRole, reason string) []domain.AnimeFileEntry {
	entries := make([]domain.AnimeFileEntry, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, domain.AnimeFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       role,
			RoleReason: reason,
		})
	}
	return entries
}

func collectAllFiles(groups ...[]domain.AnimeFileEntry) []domain.AnimeFileEntry {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	all := make([]domain.AnimeFileEntry, 0, total)
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

func collectPaths(entries []domain.AnimeFileEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	paths := make([]string, 0, len(entries))
	for i := range entries {
		paths = append(paths, entries[i].Path)
	}
	return paths
}

func normalizedSourceExt(rawPath string) string {
	return path.Ext(strings.ReplaceAll(rawPath, "\\", "/"))
}
