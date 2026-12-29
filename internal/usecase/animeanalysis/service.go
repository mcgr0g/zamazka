package animeanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const animeParserVersion = "anime-parser/v1"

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

// TorrentReader задаёт минимальный read-only интерфейс чтения раздачи, её файлов и путей категорий из торрент-клиента.
type TorrentReader interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
}

// RemuxHistoryReader задаёт read-only чтение контрольной точки сбойной или незавершённой переупаковки.
type RemuxHistoryReader interface {
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
	GetRemuxFinalization(ctx context.Context, hash string) (*domain.RemuxCompletion, error)
	ListExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error)
}

// RemuxArtifactChecker задаёт read-only проверку доступности целевого каталога и целостности готового MKV-файла на диске.
type RemuxArtifactChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

// Options задаёт параметры прикладного сервиса анализа аниме.
type Options struct {
	DefaultStrategy  domain.AnimeStrategy
	EnrichedCategory string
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
