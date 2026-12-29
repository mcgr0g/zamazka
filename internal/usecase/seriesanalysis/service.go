package seriesanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const (
	skipAllSentinel            = "__none__"
	seriesParserVersion        = "series-parser/v1"
	configLenBytes             = 4
	maxDetailedMissingEpisodes = 100
)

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
	if err := validateSeriesRequest(&req); err != nil {
		return domain.SeriesAnalysisResult{}, err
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

	manualSeasonValid := formatSeasonCode(req.Season) != ""
	mixedSeasons := hasMixedExtractedSeasons(outcome.MatchedVideos) && !manualSeasonValid
	title, season := resolveSeriesMetadata(&req, outcome.MatchedVideos, mixedSeasons)
	seasonCode := formatSeasonCode(season)

	result.Title = title
	result.Season = season
	result.SeasonCode = seasonCode

	selectionByEp := indexEpisodeSelections(req.EpisodeSelections)
	groups, recognizedEntries, hasEpisodeConflict := buildEpisodeGroups(outcome.MatchedVideos, sizeByPath, selectionByEp, title, season)
	missingEpisodes, missingCount, missingTruncated := findMissingEpisodes(groups)

	result.EpisodeGroups = groups
	result.MissingEpisodes = missingEpisodes
	result.MissingEpisodesCount = missingCount
	result.MissingEpisodesTruncated = missingTruncated
	result.AllFiles = collectAllFiles(recognizedEntries, unrecEntries, auxEntries, nonMediaEntries)

	warnings, conflicts := collectSeriesIssues(
		&outcome,
		groups,
		missingEpisodes,
		missingCount,
		missingTruncated,
		title,
		season,
		seasonCode,
		mixedSeasons,
		hasEpisodeConflict,
	)
	result.Warnings = append(result.Warnings, warnings...)
	result.Conflicts = conflicts

	snap := s.buildInputSnapshot(dl.Hash, result.AllFiles)
	plan, unavailableReason := buildSeriesRenamePlan(&seriesPlanInput{
		hash:               dl.Hash,
		title:              title,
		season:             season,
		seasonCode:         seasonCode,
		mode:               resolveProcessMode(req.ManualSubmitted),
		matchedPattern:     editablePattern,
		groups:             groups,
		missingEpisodes:    missingEpisodes,
		unrecognizedVideos: outcome.UnrecognizedVideos,
		mixedSeasons:       mixedSeasons,
		snapshotFiles:      snap.Files,
	})
	if plan != nil {
		plan.Snapshot = snap
	}
	result.Plan = plan
	result.PlanUnavailableReason = unavailableReason
	if plan == nil && strings.HasPrefix(unavailableReason, planCollisionReasonPrefix) {
		result.Conflicts = append(result.Conflicts, unavailableReason)
	}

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

	allPaths := make([]string, 0, len(analysis.AllFiles))
	for i := range analysis.AllFiles {
		allPaths = append(allPaths, analysis.AllFiles[i].Path)
	}
	commonRoot := domain.DetectSnapshotCommonRoot(allPaths)

	snapshotFiles := make([]domain.SeriesSnapshotFile, 0, len(analysis.AllFiles))
	sampleInputs := make([]domain.SnapshotSampleInput, 0, len(analysis.AllFiles))
	for i := range analysis.AllFiles {
		f := &analysis.AllFiles[i]
		relPath := domain.RelativeSnapshotPath(f.Path, commonRoot)
		snapshotFiles = append(snapshotFiles, domain.SeriesSnapshotFile{
			Path: relPath,
			Size: f.Size,
			Role: f.Role,
		})
		sampleInputs = append(sampleInputs, domain.SnapshotSampleInput{
			Path: relPath,
			Role: string(f.Role),
		})
	}

	strategies := s.parser.Strategies()
	snapshotStrategies := make([]domain.SeriesSnapshotStrategy, 0, len(strategies))
	for _, st := range strategies {
		snapshotStrategies = append(snapshotStrategies, domain.SeriesSnapshotStrategy{
			Name:          st.Name,
			FolderPattern: st.FolderPattern,
			FilePattern:   st.FilePattern,
		})
	}

	ext := s.parser.Extensions()
	return domain.SeriesDiagnosticSnapshot{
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
		MissingEpisodesCount:  analysis.MissingEpisodesCount,
		Rules: domain.SeriesSnapshotRules{
			ActivePattern:  analysis.EditablePattern,
			MatchedPattern: analysis.MatchedPattern,
			Strategies:     snapshotStrategies,
			Extensions: domain.SeriesSnapshotExtensions{
				Video:     append([]string(nil), ext.Video...),
				Audio:     append([]string(nil), ext.Audio...),
				Subtitles: append([]string(nil), ext.Subtitles...),
			},
			Placeholders: domain.SeriesSnapshotPlaceholders(),
			PatternNotes: domain.SeriesSnapshotPatternNotes(),
		},
		DirectorySamples: domain.BuildSnapshotDirectorySamples(sampleInputs, ""),
		Files:            snapshotFiles,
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

func findMissingEpisodes(groups []domain.SeriesEpisodeGroup) (missing []int, totalMissing int, truncated bool) {
	if len(groups) < 2 {
		return nil, 0, false
	}
	minEp := groups[0].EpisodeNumber
	maxEp := groups[len(groups)-1].EpisodeNumber
	totalMissing = (maxEp - minEp + 1) - len(groups)
	if totalMissing <= 0 {
		return nil, 0, false
	}

	limit := min(totalMissing, maxDetailedMissingEpisodes)
	missing = make([]int, 0, limit)
	for i := 0; i < len(groups)-1 && len(missing) < limit; i++ {
		for ep := groups[i].EpisodeNumber + 1; ep < groups[i+1].EpisodeNumber && len(missing) < limit; ep++ {
			missing = append(missing, ep)
		}
	}
	return missing, totalMissing, totalMissing > maxDetailedMissingEpisodes
}

func collectSeriesIssues(
	outcome *mediaparse.SeriesParseOutcome,
	groups []domain.SeriesEpisodeGroup,
	missingEpisodes []int,
	missingCount int,
	missingTruncated bool,
	title, season, seasonCode string,
	mixedSeasons, hasEpisodeConflict bool,
) (warnings, conflicts []string) {
	if mixedSeasons {
		conflicts = append(conflicts, "Обнаружены файлы разных сезонов — укажите номер сезона вручную.")
	}
	if hasEpisodeConflict {
		conflicts = append(conflicts, "Для некоторых эпизодов найдено несколько видеофайлов — выберите по одному основному файлу или пропустите спорный эпизод.")
	}
	if missingTruncated {
		conflicts = append(conflicts, fmt.Sprintf("Обнаружен большой разрыв в нумерации эпизодов (пропущено %d, показаны первые %d) — проверьте паттерн извлечения номера серии.", missingCount, len(missingEpisodes)))
	} else if len(missingEpisodes) > 0 {
		conflicts = append(conflicts, "Обнаружены пропуски в нумерации эпизодов.")
	}
	if len(outcome.UnrecognizedVideos) > 0 {
		warnings = append(warnings, "Обнаружены нераспознанные видеофайлы, не подходящие под текущий паттерн; они будут пропущены.")
	}
	if title == "" {
		conflicts = append(conflicts, "Не удалось определить название сериала.")
	}
	if season != "" && seasonCode == "" {
		conflicts = append(conflicts, "Указан некорректный номер сезона — введите неотрицательное целое число.")
	} else if season == "" && !mixedSeasons {
		conflicts = append(conflicts, "Не удалось определить номер сезона.")
	}
	for _, g := range groups {
		if g.SelectedFile == skipAllSentinel {
			warnings = append(warnings, fmt.Sprintf("Эпизод %s пропущен пользователем.", g.EpisodeCode))
		}
	}
	return warnings, conflicts
}

const planCollisionReasonPrefix = "Обнаружен конфликт итоговых путей:"
const planCollisionUserMessage = planCollisionReasonPrefix + " несколько файлов претендуют на одно имя или итоговое имя совпадает с существующим файлом раздачи. Уточните название, сезон или выбор файлов."

type seriesPlanInput struct {
	hash               string
	title              string
	season             string
	seasonCode         string
	mode               domain.ProcessMode
	matchedPattern     string
	groups             []domain.SeriesEpisodeGroup
	missingEpisodes    []int
	unrecognizedVideos []string
	mixedSeasons       bool
	snapshotFiles      []domain.InputSnapshotFile
}

func validateSeriesRequest(req *domain.SeriesAnalysisRequest) error {
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
		return domain.ErrAnalysisEmptyPattern
	}
	for i := range req.EpisodeSelections {
		if len(req.EpisodeSelections[i].SelectedFiles) > 1 {
			return domain.ErrAnalysisMultipleMainVideos
		}
	}
	return nil
}

func resolveProcessMode(manualSubmitted bool) domain.ProcessMode {
	if manualSubmitted {
		return domain.ModeManual
	}
	return domain.ModeAuto
}

func (s *Service) buildInputSnapshot(hash string, allFiles []domain.SeriesFileEntry) domain.InputSnapshot {
	snapFiles := make([]domain.InputSnapshotFile, 0, len(allFiles))
	for i := range allFiles {
		snapFiles = append(snapFiles, domain.InputSnapshotFile{
			Path: allFiles[i].Path,
			Size: allFiles[i].Size,
			Kind: string(allFiles[i].Role),
		})
	}
	return domain.BuildInputSnapshot(hash, snapFiles, seriesParserVersion, computeSeriesConfigVersion(s.parser))
}

func computeSeriesConfigVersion(parser *mediaparse.SeriesParser) string {
	h := sha256.New()
	strategies := parser.Strategies()
	writeConfigUint32(h, len(strategies))
	for i := range strategies {
		writeConfigString(h, strategies[i].Name)
		writeConfigString(h, strategies[i].FolderPattern)
		writeConfigString(h, strategies[i].FilePattern)
	}
	ext := parser.Extensions()
	writeConfigStrings(h, ext.Video)
	writeConfigStrings(h, ext.Audio)
	writeConfigStrings(h, ext.Subtitles)
	return hex.EncodeToString(h.Sum(nil))
}

func writeConfigString(h interface{ Write([]byte) (int, error) }, s string) {
	writeConfigUint32(h, len(s))
	_, _ = h.Write([]byte(s))
}

func writeConfigStrings(h interface{ Write([]byte) (int, error) }, items []string) {
	writeConfigUint32(h, len(items))
	for i := range items {
		writeConfigString(h, items[i])
	}
}

func writeConfigUint32(h interface{ Write([]byte) (int, error) }, n int) {
	var lenBuf [configLenBytes]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(n)) //nolint:gosec // G115: длина строк и списков правил конфигурации не превышает uint32
	_, _ = h.Write(lenBuf[:])
}

func seriesPlanPreconditionReason(in *seriesPlanInput) string {
	if in.mixedSeasons {
		return "Уточните номер сезона, чтобы сформировать план переименования."
	}
	if strings.TrimSpace(in.title) == "" {
		return "Укажите название сериала, чтобы сформировать итоговые имена Jellyfin."
	}
	if strings.TrimSpace(in.season) == "" || in.seasonCode == "" {
		return "Укажите корректный номер сезона, чтобы сформировать итоговые имена Jellyfin."
	}
	return ""
}

func buildSeriesRenamePlan(in *seriesPlanInput) (plan *domain.SeriesRenamePlan, unavailableReason string) {
	if reason := seriesPlanPreconditionReason(in); reason != "" {
		return nil, reason
	}

	changes := make([]domain.SeriesRenameChange, 0, len(in.groups))
	detectedParts := make([]string, 0, len(in.groups))
	skipped := make([]string, 0, len(in.unrecognizedVideos))
	partial := len(in.missingEpisodes) > 0 || len(in.unrecognizedVideos) > 0

	for i := range in.groups {
		g := &in.groups[i]
		if g.SelectedFile == "" || g.SelectedFile == skipAllSentinel {
			partial = true
			for j := range g.Videos {
				skipped = append(skipped, g.Videos[j].Path)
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
		detectedParts = append(detectedParts, g.EpisodeCode)
		for j := range g.Videos {
			if g.Videos[j].Path != g.SelectedFile {
				partial = true
				skipped = append(skipped, g.Videos[j].Path)
			}
		}
	}

	skipped = append(skipped, in.unrecognizedVideos...)
	if len(changes) == 0 {
		return nil, "Не выбран ни один эпизод для переименования."
	}

	if err := validateSeriesRenameChanges(changes, in.snapshotFiles); err != nil {
		return nil, planCollisionUserMessage
	}

	firstTarget := changes[0].TargetName
	lastTarget := changes[len(changes)-1].TargetName
	rangeSummary := firstTarget
	if len(changes) > 1 {
		rangeSummary = fmt.Sprintf("%s ... %s", firstTarget, lastTarget)
	}

	return &domain.SeriesRenamePlan{
		TorrentHash:     in.hash,
		Title:           in.title,
		Season:          in.season,
		SeasonCode:      in.seasonCode,
		Mode:            in.mode,
		MatchedPattern:  in.matchedPattern,
		DetectedParts:   detectedParts,
		FirstTargetName: firstTarget,
		LastTargetName:  lastTarget,
		RangeSummary:    rangeSummary,
		PartialAssembly: partial,
		MissingEpisodes: append([]int(nil), in.missingEpisodes...),
		Changes:         changes,
		SkippedFiles:    skipped,
	}, ""
}

func validateSeriesRenameChanges(changes []domain.SeriesRenameChange, snapshotFiles []domain.InputSnapshotFile) error {
	pairs := make([]domain.RenamePair, 0, len(changes))
	for i := range changes {
		pairs = append(pairs, domain.RenamePair{
			SourcePath: changes[i].SourcePath,
			TargetPath: changes[i].TargetPath,
		})
	}
	return domain.ValidateRenamePairsAgainstSnapshot(pairs, snapshotFiles)
}

func buildTargetPath(sourcePath, targetName string) string {
	slashSrc := domain.NormalizeSnapshotPath(sourcePath)
	dir := path.Dir(slashSrc)
	if dir != "." && dir != "" && dir != "/" {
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
