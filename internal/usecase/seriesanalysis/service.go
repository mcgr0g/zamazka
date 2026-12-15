package seriesanalysis

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const skipAllSentinel = "__none__"

// TorrentDownload описывает метаданные раздачи, необходимые для анализа сериала.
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

// Service выполняет анализ загрузки сериала, проверку непрерывности и подготовку плана без побочных эффектов.
type Service struct {
	reader TorrentReader
	parser *mediaparse.SeriesParser
	now    func() time.Time
}

// NewService создаёт сервис анализа сериала.
func NewService(reader TorrentReader, parser *mediaparse.SeriesParser) *Service {
	if parser == nil {
		parser = mediaparse.NewSeriesParser(nil, mediaparse.MediaExtensions{})
	}
	return &Service{
		reader: reader,
		parser: parser,
		now:    time.Now,
	}
}

// AnalyzeSeries анализирует выбранную загрузку сериала (первично или после ручного пересчёта) без мутаций.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) AnalyzeSeries(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesAnalysisResult, error) {
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
		return domain.SeriesAnalysisResult{}, domain.ErrAnalysisEmptyPattern
	}
	for _, sel := range req.EpisodeSelections {
		if len(sel.SelectedFiles) > 1 {
			return domain.SeriesAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
		}
	}
	if s.reader == nil {
		return domain.SeriesAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	hash := strings.TrimSpace(req.TorrentHash)
	dl, err := s.reader.GetDownload(ctx, hash)
	if err != nil {
		return domain.SeriesAnalysisResult{}, err
	}
	files, err := s.reader.GetFiles(ctx, hash)
	if err != nil {
		return domain.SeriesAnalysisResult{}, err
	}

	paths, sizeByPath, totalFileSize := indexFiles(files)
	totalSize := dl.Size
	if totalSize == 0 {
		totalSize = totalFileSize
	}

	classified := s.parser.ClassifyFiles(paths)
	outcome := s.parseVideos(classified.VideoFiles, &req)
	editablePattern := resolveEditablePattern(&req, &outcome, s.parser.DefaultSeriesPattern())
	sampleFile := pickSampleFile(classified.VideoFiles, paths, dl.Name)

	result := domain.SeriesAnalysisResult{
		TorrentHash:         dl.Hash,
		TorrentName:         dl.Name,
		Category:            dl.Category,
		TotalSize:           totalSize,
		TotalFiles:          len(files),
		MatchedStrategyName: outcome.MatchedStrategyName,
		MatchedPattern:      outcome.MatchedPattern,
		EditablePattern:     editablePattern,
		SampleFile:          sampleFile,
	}

	if dl.Progress < 1 {
		result.IsIncomplete = true
		result.Warnings = append(result.Warnings, "Загрузка ещё не завершена (неполный прогресс) — план сформирован по текущему составу файлов.")
	}

	auxEntries := buildSimpleEntries(classified.AuxiliaryMedia, sizeByPath, domain.SeriesFileRoleAuxiliaryMedia, "Вспомогательный медиафайл")
	nonMediaEntries := buildSimpleEntries(classified.NonMediaFiles, sizeByPath, domain.SeriesFileRoleIgnoredNonMedia, "Немедийный файл (игнорируется)")
	unrecEntries := buildSimpleEntries(outcome.UnrecognizedVideos, sizeByPath, domain.SeriesFileRoleUnrecognized, "Не подходит под паттерн")

	result.AuxiliaryMediaFiles = auxEntries
	result.IgnoredNonMediaFiles = nonMediaEntries
	result.UnrecognizedVideos = unrecEntries

	if len(classified.VideoFiles) == 0 || len(outcome.MatchedVideos) == 0 {
		populateUnrecognizedResult(&result, &req, &classified, &outcome, unrecEntries, auxEntries, nonMediaEntries)
		return result, nil
	}

	mixedSeasons := hasMixedExtractedSeasons(outcome.MatchedVideos) && (!req.ManualSubmitted || strings.TrimSpace(req.Season) == "")
	title, season := resolveSeriesMetadata(&req, outcome.MatchedVideos, mixedSeasons)
	seasonCode := formatSeasonCode(season)

	result.Title = title
	result.Season = season
	result.SeasonCode = seasonCode

	selectionByEp := indexEpisodeSelections(req.EpisodeSelections)
	groups, recognizedEntries, hasEpisodeConflict := buildEpisodeGroups(outcome.MatchedVideos, sizeByPath, selectionByEp, title, season)
	missingEpisodes := findMissingEpisodes(groups)

	result.EpisodeGroups = groups
	result.MissingEpisodes = missingEpisodes
	result.AllFiles = collectAllFiles(recognizedEntries, unrecEntries, auxEntries, nonMediaEntries)

	warnings, conflicts := collectSeriesIssues(&outcome, groups, missingEpisodes, title, season, mixedSeasons, hasEpisodeConflict)
	result.Warnings = append(result.Warnings, warnings...)
	result.Conflicts = conflicts

	plan, unavailableReason := buildSeriesRenamePlan(dl.Hash, title, season, seasonCode, editablePattern, groups, missingEpisodes, outcome.UnrecognizedVideos, mixedSeasons)
	result.Plan = plan
	result.PlanUnavailableReason = unavailableReason

	if isCleanSeriesSuccess(hasEpisodeConflict, missingEpisodes, outcome.UnrecognizedVideos, mixedSeasons, title, season, plan) {
		result.State = domain.SeriesAnalysisStateSuccess
	} else {
		result.State = domain.SeriesAnalysisStateConflicts
	}

	return result, nil
}

// BuildSeriesSnapshot формирует санитизированный диагностический снимок загрузки сериала без секретов qBittorrent.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) BuildSeriesSnapshot(ctx context.Context, req domain.SeriesAnalysisRequest) (domain.SeriesDiagnosticSnapshot, error) {
	analysis, err := s.AnalyzeSeries(ctx, req)
	if err != nil {
		return domain.SeriesDiagnosticSnapshot{}, err
	}

	snapshotFiles := make([]domain.SeriesSnapshotFile, 0, len(analysis.AllFiles))
	for _, f := range analysis.AllFiles {
		snapshotFiles = append(snapshotFiles, domain.SeriesSnapshotFile{
			Path: f.Path,
			Size: f.Size,
			Role: f.Role,
		})
	}

	strategies := s.parser.Strategies()
	snapshotStrategies := make([]domain.SeriesSnapshotStrategy, 0, len(strategies))
	for _, st := range strategies {
		snapshotStrategies = append(snapshotStrategies, domain.SeriesSnapshotStrategy{
			Name:          st.Name,
			HasRootFolder: st.HasRootFolder,
			FolderPattern: st.FolderPattern,
			FilePattern:   st.FilePattern,
		})
	}

	ext := s.parser.Extensions()
	return domain.SeriesDiagnosticSnapshot{
		GeneratedAt: s.now().UTC(),
		TorrentHash: analysis.TorrentHash,
		TorrentName: analysis.TorrentName,
		Category:    analysis.Category,
		State:       analysis.State,
		Files:       snapshotFiles,
		Rules: domain.SeriesSnapshotRules{
			Strategies: snapshotStrategies,
			Extensions: domain.SeriesSnapshotExtensions{
				Video:     append([]string(nil), ext.Video...),
				Audio:     append([]string(nil), ext.Audio...),
				Subtitles: append([]string(nil), ext.Subtitles...),
			},
			ActivePattern:  analysis.EditablePattern,
			MatchedPattern: analysis.MatchedPattern,
		},
		Warnings:              append([]string(nil), analysis.Warnings...),
		Conflicts:             append([]string(nil), analysis.Conflicts...),
		MissingEpisodes:       append([]int(nil), analysis.MissingEpisodes...),
		PlanUnavailableReason: analysis.PlanUnavailableReason,
	}, nil
}

func (s *Service) parseVideos(videoFiles []string, req *domain.SeriesAnalysisRequest) mediaparse.SeriesParseOutcome {
	if req.ManualSubmitted {
		return s.parser.ParseSeriesWithPattern(videoFiles, req.Pattern)
	}
	return s.parser.ParseSeriesWithStrategies(videoFiles)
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

func resolveEditablePattern(req *domain.SeriesAnalysisRequest, outcome *mediaparse.SeriesParseOutcome, defaultPattern string) string {
	if req.ManualSubmitted {
		return strings.TrimSpace(req.Pattern)
	}
	if outcome.MatchedPattern != "" {
		return outcome.MatchedPattern
	}
	return defaultPattern
}

func pickSampleFile(videoFiles, allPaths []string, fallback string) string {
	if len(videoFiles) > 0 {
		return videoFiles[0]
	}
	if len(allPaths) > 0 {
		return allPaths[0]
	}
	return fallback
}

func populateUnrecognizedResult(
	result *domain.SeriesAnalysisResult,
	req *domain.SeriesAnalysisRequest,
	classified *mediaparse.FileClassification,
	outcome *mediaparse.SeriesParseOutcome,
	unrecEntries, auxEntries, nonMediaEntries []domain.SeriesFileEntry,
) {
	result.State = domain.SeriesAnalysisStateUnrecognized
	if req.ManualSubmitted {
		result.Title = strings.TrimSpace(req.Title)
		result.Season = strings.TrimSpace(req.Season)
		result.SeasonCode = formatSeasonCode(result.Season)
	}

	if len(classified.VideoFiles) == 0 {
		result.Warnings = append(result.Warnings, "В загрузке не найдено ни одного видеофайла по настроенным расширениям.")
		result.PlanUnavailableReason = "Нет видеофайлов для формирования плана переименования."
	} else {
		if outcome.MissingEpisodeToken {
			result.Warnings = append(result.Warnings, "Паттерн сериала должен содержать плейсхолдер номера серии %e.")
		} else if req.ManualSubmitted {
			result.Warnings = append(result.Warnings, "Заданный ручной паттерн не совпал ни с одним видеофайлом.")
		} else {
			result.Warnings = append(result.Warnings, "Ни одна стратегия разбора сериала не смогла распознать видеофайлы.")
		}
		result.PlanUnavailableReason = "План недоступен, пока не распознан хотя бы один видеофайл."
	}

	result.AllFiles = collectAllFiles(nil, unrecEntries, auxEntries, nonMediaEntries)
}

func hasMixedExtractedSeasons(matched []mediaparse.SeriesVideoMatch) bool {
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

func resolveSeriesMetadata(req *domain.SeriesAnalysisRequest, matched []mediaparse.SeriesVideoMatch, mixedSeasons bool) (title, season string) {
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

	if req.ManualSubmitted {
		if v := strings.TrimSpace(req.Title); v != "" {
			title = v
		}
		if v := strings.TrimSpace(req.Season); v != "" {
			season = v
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

func indexEpisodeSelections(selections []domain.SeriesEpisodeSelection) map[int]string {
	if len(selections) == 0 {
		return nil
	}
	out := make(map[int]string, len(selections))
	for _, sel := range selections {
		if len(sel.SelectedFiles) == 1 {
			out[sel.EpisodeNumber] = strings.TrimSpace(sel.SelectedFiles[0])
			continue
		}
		if trimmed := strings.TrimSpace(sel.SelectedFile); trimmed != "" {
			out[sel.EpisodeNumber] = trimmed
		}
	}
	return out
}

func buildEpisodeGroups(
	matched []mediaparse.SeriesVideoMatch,
	sizeByPath map[string]int64,
	selectionByEp map[int]string,
	title, season string,
) (groups []domain.SeriesEpisodeGroup, recognizedEntries []domain.SeriesFileEntry, hasAnyConflict bool) {
	byEp := make(map[int][]mediaparse.SeriesVideoMatch)
	epNumbers := make([]int, 0)
	for _, m := range matched {
		if _, exists := byEp[m.EpisodeNum]; !exists {
			epNumbers = append(epNumbers, m.EpisodeNum)
		}
		byEp[m.EpisodeNum] = append(byEp[m.EpisodeNum], m)
	}
	sort.Ints(epNumbers)

	groups = make([]domain.SeriesEpisodeGroup, 0, len(epNumbers))
	recognizedEntries = make([]domain.SeriesFileEntry, 0, len(matched))

	for _, epNum := range epNumbers {
		videos := byEp[epNum]
		hasConflict := len(videos) >= 2
		if hasConflict {
			hasAnyConflict = true
		}

		selectedFile := resolveEpisodeSelectedFile(epNum, videos, sizeByPath, selectionByEp)

		var targetName string
		if selectedFile != "" && selectedFile != skipAllSentinel && title != "" && season != "" {
			ext := path.Ext(strings.ReplaceAll(selectedFile, "\\", "/"))
			if formatted, ok := mediaparse.FormatSeriesTargetName(title, season, strconv.Itoa(epNum), ext); ok {
				targetName = formatted
			}
		}

		groupEntries := make([]domain.SeriesFileEntry, 0, len(videos))
		for _, v := range videos {
			role := domain.SeriesFileRoleSkip
			reason := "Лишний видеофайл эпизода (будет пропущен)"
			if v.Path == selectedFile {
				role = domain.SeriesFileRoleMain
				reason = "Основной видеофайл эпизода"
			}
			entry := domain.SeriesFileEntry{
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
			recognizedEntries = append(recognizedEntries, entry)
		}

		groups = append(groups, domain.SeriesEpisodeGroup{
			EpisodeNumber: epNum,
			EpisodeCode:   fmt.Sprintf("E%02d", epNum),
			SelectedFile:  selectedFile,
			TargetName:    targetName,
			HasConflict:   hasConflict,
			Videos:        groupEntries,
		})
	}

	return groups, recognizedEntries, hasAnyConflict
}

func resolveEpisodeSelectedFile(epNum int, videos []mediaparse.SeriesVideoMatch, sizeByPath map[string]int64, selectionByEp map[int]string) string {
	if requested, ok := selectionByEp[epNum]; ok && requested != "" {
		if requested == skipAllSentinel {
			return skipAllSentinel
		}
		for _, v := range videos {
			if v.Path == requested {
				return requested
			}
		}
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

func findMissingEpisodes(groups []domain.SeriesEpisodeGroup) []int {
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

func collectSeriesIssues(
	outcome *mediaparse.SeriesParseOutcome,
	groups []domain.SeriesEpisodeGroup,
	missingEpisodes []int,
	title, season string,
	mixedSeasons, hasEpisodeConflict bool,
) (warnings, conflicts []string) {
	if mixedSeasons {
		conflicts = append(conflicts, "Обнаружены файлы разных сезонов — укажите номер сезона вручную.")
	}
	if hasEpisodeConflict {
		conflicts = append(conflicts, "Для некоторых эпизодов найдено несколько видеофайлов — выберите по одному основному файлу или пропустите спорный эпизод.")
	}
	if len(missingEpisodes) > 0 {
		conflicts = append(conflicts, "Обнаружены пропуски в нумерации эпизодов.")
	}
	if len(outcome.UnrecognizedVideos) > 0 {
		warnings = append(warnings, "Обнаружены нераспознанные видеофайлы, не подходящие под текущий паттерн; они будут пропущены.")
	}
	if title == "" {
		conflicts = append(conflicts, "Не удалось определить название сериала.")
	}
	if season == "" && !mixedSeasons {
		conflicts = append(conflicts, "Не удалось определить номер сезона.")
	}
	for _, g := range groups {
		if g.SelectedFile == skipAllSentinel {
			warnings = append(warnings, fmt.Sprintf("Эпизод %s пропущен пользователем.", g.EpisodeCode))
		}
	}
	return warnings, conflicts
}

func buildSeriesRenamePlan(
	hash, title, season, seasonCode, matchedPattern string,
	groups []domain.SeriesEpisodeGroup,
	missingEpisodes []int,
	unrecognizedVideos []string,
	mixedSeasons bool,
) (plan *domain.SeriesRenamePlan, unavailableReason string) {
	if mixedSeasons {
		return nil, "Уточните номер сезона, чтобы сформировать план переименования."
	}
	if strings.TrimSpace(title) == "" {
		return nil, "Укажите название сериала, чтобы сформировать итоговые имена Jellyfin."
	}
	if strings.TrimSpace(season) == "" || seasonCode == "" {
		return nil, "Укажите корректный номер сезона, чтобы сформировать итоговые имена Jellyfin."
	}

	changes := make([]domain.SeriesRenameChange, 0, len(groups))
	skipped := make([]string, 0, len(unrecognizedVideos))
	partial := len(missingEpisodes) > 0 || len(unrecognizedVideos) > 0

	for _, g := range groups {
		if g.SelectedFile == "" || g.SelectedFile == skipAllSentinel {
			partial = true
			for _, v := range g.Videos {
				skipped = append(skipped, v.Path)
			}
			continue
		}
		if g.TargetName == "" {
			return nil, "Не удалось сформировать итоговые имена эпизодов в конвенции Jellyfin."
		}
		changes = append(changes, domain.SeriesRenameChange{
			EpisodeNumber: g.EpisodeNumber,
			SourcePath:    g.SelectedFile,
			TargetPath:    buildTargetPath(g.SelectedFile, g.TargetName),
			TargetName:    g.TargetName,
		})
		for _, v := range g.Videos {
			if v.Path != g.SelectedFile {
				partial = true
				skipped = append(skipped, v.Path)
			}
		}
	}

	skipped = append(skipped, unrecognizedVideos...)
	if len(changes) == 0 {
		return nil, "Не выбран ни один эпизод для переименования."
	}

	firstTarget := changes[0].TargetName
	lastTarget := changes[len(changes)-1].TargetName
	rangeSummary := firstTarget
	if len(changes) > 1 {
		rangeSummary = fmt.Sprintf("%s ... %s", firstTarget, lastTarget)
	}

	return &domain.SeriesRenamePlan{
		TorrentHash:     hash,
		Title:           title,
		SeasonCode:      seasonCode,
		MatchedPattern:  matchedPattern,
		FirstTargetName: firstTarget,
		LastTargetName:  lastTarget,
		RangeSummary:    rangeSummary,
		PartialAssembly: partial,
		MissingEpisodes: append([]int(nil), missingEpisodes...),
		Changes:         changes,
		SkippedFiles:    skipped,
	}, ""
}

func buildTargetPath(sourcePath, targetName string) string {
	slashSrc := strings.ReplaceAll(sourcePath, "\\", "/")
	dir := path.Dir(slashSrc)
	if dir != "." && dir != "" {
		return path.Join(dir, targetName)
	}
	return targetName
}

func isCleanSeriesSuccess(
	hasEpisodeConflict bool,
	missingEpisodes []int,
	unrecognizedVideos []string,
	mixedSeasons bool,
	title, season string,
	plan *domain.SeriesRenamePlan,
) bool {
	return !hasEpisodeConflict &&
		len(missingEpisodes) == 0 &&
		len(unrecognizedVideos) == 0 &&
		!mixedSeasons &&
		title != "" &&
		season != "" &&
		plan != nil
}

func buildSimpleEntries(paths []string, sizeByPath map[string]int64, role domain.SeriesFileRole, reason string) []domain.SeriesFileEntry {
	entries := make([]domain.SeriesFileEntry, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, domain.SeriesFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       role,
			RoleReason: reason,
		})
	}
	return entries
}

func collectAllFiles(groups ...[]domain.SeriesFileEntry) []domain.SeriesFileEntry {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	all := make([]domain.SeriesFileEntry, 0, total)
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}
