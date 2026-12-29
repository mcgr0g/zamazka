package animeanalysis

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const animeParserVersion = "anime-parser/v1"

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
	opts.EnrichedCategory = strings.TrimSpace(opts.EnrichedCategory)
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
	if err := validateAnimeRequest(&req); err != nil {
		return domain.AnimeAnalysisResult{}, err
	}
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
	outcome := s.parseAnime(&classified, dl.Name, &req)
	editablePattern := resolveEditablePattern(&req, &outcome, s.parser.DefaultAnimePattern())

	result := initAnimeResult(&dl, len(files), totalSize, s.opts.DefaultStrategy, &classified, &outcome, editablePattern)
	s.applyPreparedFinalizationState(ctx, dl.Hash, &result)
	extraVideoEntries, extraTrackEntries := buildExtraEntries(s.parser, &classified, sizeByPath)
	fontEntries := buildSimpleEntries(classified.FontFiles, sizeByPath, domain.AnimeFileRoleFont, "Файл шрифта субтитров")
	nonMediaEntries := buildSimpleEntries(classified.NonMediaFiles, sizeByPath, domain.AnimeFileRoleIgnoredNonMedia, "Немедийный файл (игнорируется)")
	posterEntries := buildPosterEntries(classified.PosterFile, sizeByPath)

	allParserExtraEntries := mergeExtraEntries(extraVideoEntries, extraTrackEntries)
	result.ExtraFiles = allParserExtraEntries
	result.FontFiles = fontEntries
	result.IgnoredNonMediaFiles = nonMediaEntries

	unrecEntries := buildSimpleEntries(outcome.UnrecognizedMedia, sizeByPath, domain.AnimeFileRoleUnrecognized, "Не подходит под паттерн")
	result.UnrecognizedMedia = unrecEntries

	if len(classified.VideoFiles) == 0 || len(outcome.MatchedVideos) == 0 {
		populateUnrecognizedResult(&result, &req, &classified, &outcome, unrecEntries, allParserExtraEntries, posterEntries, fontEntries, nonMediaEntries)
		if result.HasPreparedFinalization {
			result.PlanUnavailableReason = preparedFinalizationPlanReason
		}
		return result, nil
	}

	mixedSeasons := hasMixedExtractedSeasons(outcome.MatchedVideos) && strings.TrimSpace(req.Season) == ""
	title, season := resolveAnimeMetadata(&req, outcome.MatchedVideos, mixedSeasons)
	seasonCode := formatSeasonCode(season)
	result.Title = title
	result.Season = season
	result.SeasonCode = seasonCode

	selectionByEp := indexEpisodeSelections(req.EpisodeSelections)
	epBuild := buildEpisodeGroups(
		outcome.MatchedVideos, sizeByPath, selectionByEp, title, season, s.opts.DefaultStrategy,
	)
	episodeGroups := epBuild.groups
	conflictGroups := epBuild.conflictGroups
	videoEntries := epBuild.videoEntries
	userExtraEntries := epBuild.userExtraEntries
	activeEpisodes := epBuild.activeEpisodes
	skippedEpisodesCount := epBuild.skippedEpisodesCount
	hasEpisodeConflict := epBuild.hasAnyConflict

	missingEpisodes := findMissingEpisodes(episodeGroups)

	trackData := analyzeTracks(&outcome, sizeByPath, activeEpisodes)
	voiceGroups := applyGroupPreferences(
		buildGroupSummaries(domain.AnimeTrackKindAudio, trackData.audioMatched, trackData.audioUnmatched, activeEpisodes),
		req.VoiceGroups,
	)
	subtitleGroups := applyGroupPreferences(
		buildGroupSummaries(domain.AnimeTrackKindSubtitles, trackData.subMatched, trackData.subUnmatched, activeEpisodes),
		req.SubtitleGroups,
	)

	disabledTrackPaths := make([]string, 0)
	disabledTrackPaths = append(disabledTrackPaths, markDisabledGroupTracks(trackData.audioEntries, voiceGroups)...)
	disabledTrackPaths = append(disabledTrackPaths, markDisabledGroupTracks(trackData.subEntries, subtitleGroups)...)
	activeExtraTrackEntries, skippedExtraTrackPaths := partitionExtraTracksByGroups(extraTrackEntries, voiceGroups, subtitleGroups)
	disabledTrackPaths = append(disabledTrackPaths, skippedExtraTrackPaths...)

	allExtraEntries := make([]domain.AnimeFileEntry, 0, len(extraVideoEntries)+len(activeExtraTrackEntries)+len(userExtraEntries))
	allExtraEntries = append(allExtraEntries, extraVideoEntries...)
	allExtraEntries = append(allExtraEntries, activeExtraTrackEntries...)
	allExtraEntries = append(allExtraEntries, userExtraEntries...)
	result.ExtraFiles = allExtraEntries

	allParserExtraEntries = mergeExtraEntries(extraVideoEntries, extraTrackEntries)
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
		allParserExtraEntries,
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
		hash:                 dl.Hash,
		title:                title,
		season:               season,
		seasonCode:           seasonCode,
		mode:                 resolveProcessMode(req.ManualSubmitted),
		defaultStrategy:      s.opts.DefaultStrategy,
		matchedPattern:       result.EditablePattern,
		posterFile:           classified.PosterFile,
		extraFiles:           collectPaths(allExtraEntries),
		fontFiles:            append([]string(nil), classified.FontFiles...),
		episodeGroups:        episodeGroups,
		missingEpisodes:      missingEpisodes,
		voiceGroups:          voiceGroups,
		subtitleGroups:       subtitleGroups,
		audioByEpisode:       trackData.audioByEpisode,
		subsByEpisode:        trackData.subsByEpisode,
		disabledTrackPaths:   disabledTrackPaths,
		unmatchedTracks:      trackData.unmatchedEntries,
		unrecognizedMedia:    unrecEntries,
		mixedSeasons:         mixedSeasons,
		hasEpisodeConflict:   hasEpisodeConflict,
		skippedEpisodesCount: skippedEpisodesCount,
	})
	s.assignAnimeResultPlan(dl.Hash, &result, plan, unavailableReason)

	s.applyRemuxReuseStatus(ctx, dl.Hash, &result)

	if isCleanAnimeSuccess(hasEpisodeConflict, missingEpisodes, trackData.unmatchedEntries, unrecEntries, voiceGroups, subtitleGroups, mixedSeasons, title, season, result.Plan, skippedEpisodesCount) {
		result.State = domain.AnimeAnalysisStateSuccess
	} else {
		result.State = domain.AnimeAnalysisStateConflicts
	}

	return result, nil
}

// BuildAnimeSnapshot формирует санитизированный диагностический снимок аниме-загрузки по белому списку полей без секретов qBittorrent.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) BuildAnimeSnapshot(ctx context.Context, req domain.AnimeAnalysisRequest) (domain.AnimeDiagnosticSnapshot, error) {
	analysis, err := s.AnalyzeAnime(ctx, req)
	if err != nil {
		return domain.AnimeDiagnosticSnapshot{}, err
	}

	allPaths := collectPaths(analysis.AllFiles)
	commonRoot := domain.DetectSnapshotCommonRoot(allPaths)

	snapshotFiles := make([]domain.AnimeSnapshotFile, 0, len(analysis.AllFiles))
	sampleInputs := make([]domain.SnapshotSampleInput, 0, len(analysis.AllFiles))
	for i := range analysis.AllFiles {
		f := &analysis.AllFiles[i]
		if f.Role == domain.AnimeFileRoleFont {
			continue
		}
		relPath := domain.RelativeSnapshotPath(f.Path, commonRoot)
		snapshotFiles = append(snapshotFiles, domain.AnimeSnapshotFile{
			Path:      relPath,
			Size:      f.Size,
			Role:      f.Role,
			GroupName: f.GroupName,
		})
		sampleInputs = append(sampleInputs, domain.SnapshotSampleInput{
			Path: relPath,
			Role: string(f.Role),
		})
	}

	strategies := s.parser.Strategies()
	snapshotStrategies := make([]domain.AnimeSnapshotStrategy, 0, len(strategies))
	for _, st := range strategies {
		snapshotStrategies = append(snapshotStrategies, domain.AnimeSnapshotStrategy{
			Name:          st.Name,
			FolderPattern: st.FolderPattern,
			FilePattern:   st.FilePattern,
		})
	}

	ext := s.parser.Extensions()
	extras := s.parser.ExtrasRules()

	return domain.AnimeDiagnosticSnapshot{
		SchemaVersion:         domain.DiagnosticSnapshotSchemaVersion,
		GeneratedAt:           s.now().UTC(),
		TorrentHash:           analysis.TorrentHash,
		TorrentName:           analysis.TorrentName,
		Category:              analysis.Category,
		State:                 analysis.State,
		CommonRoot:            commonRoot,
		PlanUnavailableReason: analysis.PlanUnavailableReason,
		Warnings:              append([]string(nil), analysis.Warnings...),
		Conflicts:             append([]string(nil), analysis.Conflicts...),
		MissingEpisodes:       append([]int(nil), analysis.MissingEpisodes...),
		Rules: domain.AnimeSnapshotRules{
			ActivePattern:  analysis.EditablePattern,
			MatchedPattern: analysis.MatchedPattern,
			Strategies:     snapshotStrategies,
			Extensions: domain.AnimeSnapshotExtensions{
				Video:     append([]string(nil), ext.Video...),
				Audio:     append([]string(nil), ext.Audio...),
				Subtitles: append([]string(nil), ext.Subtitles...),
			},
			Extras: domain.AnimeSnapshotExtras{
				Directories: append([]string(nil), extras.Directories...),
				Markers:     append([]string(nil), extras.Markers...),
			},
			Placeholders: domain.AnimeSnapshotPlaceholders(),
			PatternNotes: domain.AnimeSnapshotPatternNotes(),
		},
		VoiceGroups:      toSnapshotGroups(analysis.VoiceGroups),
		SubtitleGroups:   toSnapshotGroups(analysis.SubtitleGroups),
		PosterFile:       domain.RelativeSnapshotPath(analysis.PosterFile, commonRoot),
		Fonts:            domain.BuildSnapshotFontsSummary(collectPaths(analysis.FontFiles), commonRoot),
		DirectorySamples: domain.BuildSnapshotDirectorySamples(sampleInputs, ""),
		Files:            snapshotFiles,
	}, nil
}

func toSnapshotGroups(groups []domain.AnimeGroupSummary) []domain.AnimeSnapshotGroup {
	if len(groups) == 0 {
		return nil
	}
	out := make([]domain.AnimeSnapshotGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, domain.AnimeSnapshotGroup{
			Kind:                  g.Kind,
			Name:                  g.Name,
			Enabled:               g.Enabled,
			Order:                 g.Order,
			CoverageCount:         g.CoverageCount,
			TotalEpisodes:         g.TotalEpisodes,
			MissingEpisodeNumbers: append([]int(nil), g.MissingEpisodeNumbers...),
		})
	}
	return out
}

func validateAnimeRequest(req *domain.AnimeAnalysisRequest) error {
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
		return domain.ErrAnalysisEmptyPattern
	}
	mainCountByEp := make(map[int]int)
	for _, sel := range req.EpisodeSelections {
		for _, v := range sel.Videos {
			if v.Role == domain.AnimeVideoRoleMain {
				mainCountByEp[sel.EpisodeNumber]++
				if mainCountByEp[sel.EpisodeNumber] > 1 {
					return domain.ErrAnalysisMultipleMainVideos
				}
			}
		}
	}
	return nil
}

func (s *Service) parseAnime(classified *mediaparse.AnimeClassification, torrentName string, req *domain.AnimeAnalysisRequest) mediaparse.AnimeParseOutcome {
	if req.ManualSubmitted {
		return s.parser.ParseAnimeWithPattern(*classified, torrentName, req.Pattern)
	}
	return s.parser.ParseAnimeWithStrategies(*classified, torrentName)
}

func resolveEditablePattern(req *domain.AnimeAnalysisRequest, outcome *mediaparse.AnimeParseOutcome, defaultPattern string) string {
	if req.ManualSubmitted {
		return strings.TrimSpace(req.Pattern)
	}
	if outcome.MatchedPattern != "" {
		return outcome.MatchedPattern
	}
	return defaultPattern
}

func initAnimeResult(
	dl *TorrentDownload,
	totalFiles int,
	totalSize int64,
	defaultStrategy domain.AnimeStrategy,
	classified *mediaparse.AnimeClassification,
	outcome *mediaparse.AnimeParseOutcome,
	editablePattern string,
) domain.AnimeAnalysisResult {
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
	req *domain.AnimeAnalysisRequest,
	classified *mediaparse.AnimeClassification,
	outcome *mediaparse.AnimeParseOutcome,
	unrecEntries, extraEntries, posterEntries, fontEntries, nonMediaEntries []domain.AnimeFileEntry,
) {
	result.State = domain.AnimeAnalysisStateUnrecognized
	if req.ManualSubmitted {
		result.Title = strings.TrimSpace(req.Title)
		result.Season = strings.TrimSpace(req.Season)
		result.SeasonCode = formatSeasonCode(result.Season)
	}

	if len(classified.VideoFiles) == 0 {
		result.Warnings = append(result.Warnings, "В загрузке не найдено ни одного видеофайла по настроенным расширениям.")
		result.PlanUnavailableReason = "Нет видеофайлов для формирования плана обогащения."
	} else {
		switch {
		case outcome.MissingEpisodeToken:
			result.Warnings = append(result.Warnings, "Паттерн аниме должен содержать плейсхолдер номера серии %e.")
		case req.ManualSubmitted:
			result.Warnings = append(result.Warnings, "Заданный ручной паттерн не совпал ни с одним видеофайлом.")
		default:
			result.Warnings = append(result.Warnings, "Ни одна настроенная стратегия аниме не распознала ни один видеофайл — ни один настроенный паттерн имён файлов не подошёл.")
		}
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

func resolveAnimeMetadata(req *domain.AnimeAnalysisRequest, matched []mediaparse.AnimeMediaMatch, mixedSeasons bool) (title, season string) {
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

	if v := strings.TrimSpace(req.Title); v != "" {
		title = v
	}
	if v := strings.TrimSpace(req.Season); v != "" {
		season = v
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

func buildExtraEntries(
	parser *mediaparse.AnimeParser,
	classified *mediaparse.AnimeClassification,
	sizeByPath map[string]int64,
) (videoEntries, trackEntries []domain.AnimeFileEntry) {
	videoEntries = make([]domain.AnimeFileEntry, 0, len(classified.ExtraVideos))
	for _, p := range classified.ExtraVideos {
		videoEntries = append(videoEntries, domain.AnimeFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       domain.AnimeFileRoleExtra,
			RoleReason: "Бонусное видео (extra)",
		})
	}

	commonRoot := mediaparse.DetectAnimeCommonRoot(classified)
	trackEntries = make([]domain.AnimeFileEntry, 0, len(classified.ExtraTracks))
	for _, p := range classified.ExtraTracks {
		var kind domain.AnimeTrackKind
		var group string
		if parser != nil {
			kind, group = parser.ClassifyExtraTrack(p, commonRoot)
		}
		trackEntries = append(trackEntries, domain.AnimeFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       domain.AnimeFileRoleExtra,
			RoleReason: "Бонусная дорожка (extra)",
			TrackKind:  kind,
			GroupName:  group,
		})
	}
	return videoEntries, trackEntries
}

func mergeExtraEntries(videoEntries, trackEntries []domain.AnimeFileEntry) []domain.AnimeFileEntry {
	total := len(videoEntries) + len(trackEntries)
	if total == 0 {
		return nil
	}
	merged := make([]domain.AnimeFileEntry, 0, total)
	merged = append(merged, videoEntries...)
	merged = append(merged, trackEntries...)
	return merged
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
	return strings.ToLower(path.Ext(strings.ReplaceAll(rawPath, "\\", "/")))
}
