package movieanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"path"
	"strings"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const (
	skipAllSentinel    = "__none__"
	movieParserVersion = "movie-parser/v1"
	configLenBytes     = 4
)

// TorrentDownload описывает метаданные раздачи, необходимые для анализа фильма.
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

// Service выполняет анализ загрузки фильма, ручной пересчёт и сбор диагностического снимка без побочных эффектов.
type Service struct {
	reader TorrentReader
	parser *mediaparse.MovieParser
	now    func() time.Time
}

// NewService создаёт сервис анализа фильма.
func NewService(reader TorrentReader, parser *mediaparse.MovieParser) *Service {
	if parser == nil {
		parser = mediaparse.NewMovieParser(nil, mediaparse.MediaExtensions{})
	}
	return &Service{
		reader: reader,
		parser: parser,
		now:    time.Now,
	}
}

// AnalyzeMovie анализирует выбранную загрузку фильма (первично или после ручного пересчёта) без мутаций.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) AnalyzeMovie(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieAnalysisResult, error) {
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) == "" {
		return domain.MovieAnalysisResult{}, domain.ErrAnalysisEmptyPattern
	}
	if len(req.SelectedMainFiles) > 1 {
		return domain.MovieAnalysisResult{}, domain.ErrAnalysisMultipleMainVideos
	}
	if s.reader == nil {
		return domain.MovieAnalysisResult{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	hash := strings.TrimSpace(req.TorrentHash)
	dl, err := s.reader.GetDownload(ctx, hash)
	if err != nil {
		return domain.MovieAnalysisResult{}, err
	}
	files, err := s.reader.GetFiles(ctx, hash)
	if err != nil {
		return domain.MovieAnalysisResult{}, err
	}

	paths, sizeByPath, totalFileSize := indexFiles(files)
	totalSize := dl.Size
	if totalSize == 0 {
		totalSize = totalFileSize
	}

	classified := s.parser.ClassifyMovieFiles(paths)
	outcome := s.parseVideos(classified.VideoFiles, &req)
	editablePattern := resolveEditablePattern(&req, &outcome, s.parser.DefaultMoviePattern())
	sampleFile := pickSampleFile(classified.VideoFiles, paths, dl.Name)

	result := domain.MovieAnalysisResult{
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

	applyIncompleteWarning(&result, &dl)

	auxEntries := buildSimpleEntries(classified.AuxiliaryMedia, sizeByPath, domain.MovieFileRoleAuxiliaryMedia, "Вспомогательный медиафайл")
	nonMediaEntries := buildSimpleEntries(classified.NonMediaFiles, sizeByPath, domain.MovieFileRoleIgnoredNonMedia, "Немедийный файл (игнорируется)")
	unrecEntries := buildSimpleEntries(outcome.UnrecognizedVideos, sizeByPath, domain.MovieFileRoleUnrecognized, "Не подходит под паттерн")

	result.AuxiliaryMediaFiles = auxEntries
	result.IgnoredNonMediaFiles = nonMediaEntries
	result.UnrecognizedVideos = unrecEntries

	if len(classified.VideoFiles) == 0 || len(outcome.MatchedVideos) == 0 {
		result.State = domain.MovieAnalysisStateUnrecognized
		if req.ManualSubmitted {
			result.Title = strings.TrimSpace(req.Title)
			result.Year = strings.TrimSpace(req.Year)
			result.Version = strings.TrimSpace(req.Version)
		}
		if len(classified.VideoFiles) == 0 {
			result.Warnings = append(result.Warnings, "В загрузке не найдено ни одного видеофайла по настроенным расширениям.")
			result.PlanUnavailableReason = "Нет видеофайлов для формирования плана переименования."
		} else {
			if req.ManualSubmitted {
				result.Warnings = append(result.Warnings, "Заданный ручной паттерн не совпал ни с одним видеофайлом.")
			} else {
				result.Warnings = append(result.Warnings, "Ни одна стратегия разбора фильма не смогла распознать видеофайлы.")
			}
			result.PlanUnavailableReason = "План недоступен, пока не распознан хотя бы один видеофайл."
		}
		result.AllFiles = collectAllFiles(nil, unrecEntries, auxEntries, nonMediaEntries)
		return result, nil
	}

	selectedMain := resolveSelectedMain(&req, outcome.MatchedVideos, sizeByPath)
	result.SelectedMainFile = selectedMain

	title, year, version := resolveMetadata(&req, outcome.MatchedVideos, selectedMain)
	result.Title = title
	result.Year = year
	result.Version = version

	recognizedEntries := buildRecognizedEntries(outcome.MatchedVideos, sizeByPath, selectedMain)
	result.RecognizedVideos = recognizedEntries
	result.AllFiles = collectAllFiles(recognizedEntries, unrecEntries, auxEntries, nonMediaEntries)

	warnings, conflicts := collectIssues(&outcome, title, year, selectedMain)
	result.Warnings = append(result.Warnings, warnings...)
	result.Conflicts = conflicts

	snapshot := s.buildInputSnapshot(dl.Hash, result.AllFiles)
	plan, unavailableReason := buildRenamePlan(
		dl.Hash,
		selectedMain,
		title,
		year,
		version,
		resolveProcessMode(req.ManualSubmitted),
		&outcome,
		&snapshot,
	)
	result.Plan = plan
	result.PlanUnavailableReason = unavailableReason
	appendUnavailableConflict(&result, plan, unavailableReason)

	if isCleanSuccess(&outcome, title, year, selectedMain, plan) {
		result.State = domain.MovieAnalysisStateSuccess
	} else {
		result.State = domain.MovieAnalysisStateConflicts
	}

	return result, nil
}

// BuildMovieSnapshot формирует санитизированный диагностический снимок загрузки фильма без секретов qBittorrent.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) BuildMovieSnapshot(ctx context.Context, req domain.MovieAnalysisRequest) (domain.MovieDiagnosticSnapshot, error) {
	analysis, err := s.AnalyzeMovie(ctx, req)
	if err != nil {
		return domain.MovieDiagnosticSnapshot{}, err
	}

	allPaths := make([]string, 0, len(analysis.AllFiles))
	for i := range analysis.AllFiles {
		allPaths = append(allPaths, analysis.AllFiles[i].Path)
	}
	commonRoot := domain.DetectSnapshotCommonRoot(allPaths)

	snapshotFiles := make([]domain.MovieSnapshotFile, 0, len(analysis.AllFiles))
	for i := range analysis.AllFiles {
		f := &analysis.AllFiles[i]
		snapshotFiles = append(snapshotFiles, domain.MovieSnapshotFile{
			Path: domain.RelativeSnapshotPath(f.Path, commonRoot),
			Size: f.Size,
			Role: f.Role,
		})
	}

	strategies := s.parser.Strategies()
	snapshotStrategies := make([]domain.MovieSnapshotStrategy, 0, len(strategies))
	for _, st := range strategies {
		snapshotStrategies = append(snapshotStrategies, domain.MovieSnapshotStrategy{
			Name:          st.Name,
			FolderPattern: st.FolderPattern,
			FilePattern:   st.FilePattern,
		})
	}

	ext := s.parser.Extensions()
	return domain.MovieDiagnosticSnapshot{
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
		Rules: domain.MovieSnapshotRules{
			ActivePattern:  analysis.EditablePattern,
			MatchedPattern: analysis.MatchedPattern,
			Strategies:     snapshotStrategies,
			Extensions: domain.MovieSnapshotExtensions{
				Video:     ext.Video,
				Audio:     ext.Audio,
				Subtitles: ext.Subtitles,
			},
			Placeholders: domain.MovieSnapshotPlaceholders(),
			PatternNotes: domain.MovieSnapshotPatternNotes(),
		},
		Files: snapshotFiles,
	}, nil
}

func (s *Service) parseVideos(videoFiles []string, req *domain.MovieAnalysisRequest) mediaparse.MovieParseOutcome {
	if req.ManualSubmitted {
		return s.parser.ParseMovieWithPattern(videoFiles, req.Pattern)
	}
	return s.parser.ParseMovieWithStrategies(videoFiles)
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

func resolveEditablePattern(req *domain.MovieAnalysisRequest, outcome *mediaparse.MovieParseOutcome, defaultPattern string) string {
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

func resolveSelectedMain(req *domain.MovieAnalysisRequest, matched []mediaparse.MovieVideoMatch, sizeByPath map[string]int64) string {
	requested := req.SelectedMainFile
	if strings.TrimSpace(requested) == "" && len(req.SelectedMainFiles) == 1 {
		requested = req.SelectedMainFiles[0]
	}
	if strings.TrimSpace(requested) == skipAllSentinel {
		return skipAllSentinel
	}
	if strings.TrimSpace(requested) != "" {
		for _, m := range matched {
			if m.Path == requested {
				return requested
			}
		}
	}

	bestPath := matched[0].Path
	bestSize := sizeByPath[bestPath]
	for _, m := range matched[1:] {
		if sz := sizeByPath[m.Path]; sz > bestSize || (sz == bestSize && m.Path < bestPath) {
			bestSize = sz
			bestPath = m.Path
		}
	}
	return bestPath
}

func resolveMetadata(req *domain.MovieAnalysisRequest, matched []mediaparse.MovieVideoMatch, selectedMain string) (title, year, version string) {
	chosen := matched[0]
	for _, m := range matched {
		if m.Path == selectedMain {
			chosen = m
			break
		}
	}

	title = chosen.Title
	year = chosen.Year
	version = chosen.Version

	if req.MetadataSubmitted || req.ManualSubmitted {
		if req.MetadataSubmitted {
			title = strings.TrimSpace(req.Title)
			year = strings.TrimSpace(req.Year)
			version = strings.TrimSpace(req.Version)
		} else {
			if v := strings.TrimSpace(req.Title); v != "" {
				title = v
			}
			if v := strings.TrimSpace(req.Year); v != "" {
				year = v
			}
			if v := strings.TrimSpace(req.Version); v != "" {
				version = v
			}
		}
	}

	return title, year, version
}

func buildSimpleEntries(paths []string, sizeByPath map[string]int64, role domain.MovieFileRole, reason string) []domain.MovieFileEntry {
	entries := make([]domain.MovieFileEntry, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, domain.MovieFileEntry{
			Path:       p,
			Size:       sizeByPath[p],
			Role:       role,
			RoleReason: reason,
		})
	}
	return entries
}

func buildRecognizedEntries(matched []mediaparse.MovieVideoMatch, sizeByPath map[string]int64, selectedMain string) []domain.MovieFileEntry {
	entries := make([]domain.MovieFileEntry, 0, len(matched))
	for _, m := range matched {
		role := domain.MovieFileRoleSkip
		reason := "Лишний распознанный видеофайл (будет пропущен)"
		if m.Path == selectedMain {
			role = domain.MovieFileRoleMain
			reason = "Основной видеофайл фильма"
		}
		entries = append(entries, domain.MovieFileEntry{
			Path:             m.Path,
			Size:             sizeByPath[m.Path],
			Role:             role,
			RoleReason:       reason,
			ExtractedTitle:   m.Title,
			ExtractedYear:    m.Year,
			ExtractedVersion: m.Version,
		})
	}
	return entries
}

func collectAllFiles(groups ...[]domain.MovieFileEntry) []domain.MovieFileEntry {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	all := make([]domain.MovieFileEntry, 0, total)
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

func collectIssues(outcome *mediaparse.MovieParseOutcome, title, year, selectedMain string) (warnings, conflicts []string) {
	if len(outcome.MatchedVideos) >= 2 {
		conflicts = append(conflicts, "Найдено несколько видеофайлов фильма — выберите один основной файл или пропустите лишние.")
	}
	if len(outcome.UnrecognizedVideos) > 0 {
		warnings = append(warnings, "Обнаружены нераспознанные видеофайлы, не подходящие под текущий паттерн; они будут пропущены.")
	}
	if selectedMain == skipAllSentinel {
		conflicts = append(conflicts, "Основной видеофайл не выбран — план переименования не может быть сформирован.")
	}
	if strings.TrimSpace(title) == "" {
		conflicts = append(conflicts, "Не удалось определить название фильма.")
	} else if domain.SanitizePathComponent(title) == "" {
		conflicts = append(conflicts, "Название фильма содержит только недопустимые для имени файла символы.")
	}
	if year == "" {
		warnings = append(warnings, "Не удалось определить год выхода фильма.")
	} else if !isValidMovieYear(year) {
		conflicts = append(conflicts, "Год выхода фильма должен состоять ровно из 4 цифр.")
	}
	return warnings, conflicts
}

func isValidMovieYear(year string) bool {
	const movieYearDigits = 4
	if len(year) != movieYearDigits {
		return false
	}
	for i := range len(year) {
		if year[i] < '0' || year[i] > '9' {
			return false
		}
	}
	return true
}

func applyIncompleteWarning(result *domain.MovieAnalysisResult, dl *TorrentDownload) {
	if dl.Progress < 1 && (dl.Progress > 0 || strings.TrimSpace(dl.State) != "") {
		result.IsIncomplete = true
		result.Warnings = append(result.Warnings, "Загрузка ещё не завершена (неполный прогресс) — план сформирован по текущему составу файлов.")
	}
}

func appendUnavailableConflict(result *domain.MovieAnalysisResult, plan *domain.MovieRenamePlan, reason string) {
	if plan == nil && reason != "" && len(result.Conflicts) == 0 {
		result.Conflicts = append(result.Conflicts, reason)
	}
}

func resolveProcessMode(manualSubmitted bool) domain.ProcessMode {
	if manualSubmitted {
		return domain.ModeManual
	}
	return domain.ModeAuto
}

func (s *Service) buildInputSnapshot(hash string, allFiles []domain.MovieFileEntry) domain.InputSnapshot {
	snapFiles := make([]domain.InputSnapshotFile, 0, len(allFiles))
	for i := range allFiles {
		snapFiles = append(snapFiles, domain.InputSnapshotFile{
			Path: allFiles[i].Path,
			Size: allFiles[i].Size,
			Kind: string(allFiles[i].Role),
		})
	}
	return domain.BuildInputSnapshot(hash, snapFiles, movieParserVersion, computeMovieConfigVersion(s.parser))
}

func computeMovieConfigVersion(parser *mediaparse.MovieParser) string {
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

func buildMovieDetectedParts(selectedMain, version string) []string {
	base := path.Base(strings.ReplaceAll(selectedMain, "\\", "/"))
	trimmedVersion := strings.TrimSpace(version)
	parts := make([]string, 0, 2)
	if base != "" && base != "." && base != "/" {
		parts = append(parts, base)
	}
	if trimmedVersion != "" && trimmedVersion != base {
		parts = append(parts, trimmedVersion)
	}
	return parts
}

func buildRenamePlan(
	hash, selectedMain, title, year, version string,
	mode domain.ProcessMode,
	outcome *mediaparse.MovieParseOutcome,
	snapshot *domain.InputSnapshot,
) (plan *domain.MovieRenamePlan, unavailableReason string) {
	if selectedMain == "" || selectedMain == skipAllSentinel {
		return nil, "Выберите один основной видеофайл для формирования плана."
	}
	if year != "" && !isValidMovieYear(year) {
		return nil, "Укажите год выхода фильма из 4 цифр (или оставьте поле пустым)."
	}

	ext := path.Ext(strings.ReplaceAll(selectedMain, "\\", "/"))
	targetName, ok := mediaparse.FormatMovieTargetName(title, year, version, ext)
	if !ok {
		return nil, "Укажите название фильма, чтобы сформировать итоговое имя Jellyfin."
	}

	targetPath := buildTargetPath(selectedMain, targetName)
	pairs := []domain.RenamePair{{SourcePath: selectedMain, TargetPath: targetPath}}
	if err := domain.ValidateRenamePairsAgainstSnapshot(pairs, snapshot.Files); err != nil {
		return nil, "Целевой путь фильма конфликтует с существующим файлом в раздаче — измените название, год или версию."
	}

	skipped := make([]string, 0, len(outcome.MatchedVideos)+len(outcome.UnrecognizedVideos))
	for _, m := range outcome.MatchedVideos {
		if m.Path != selectedMain {
			skipped = append(skipped, m.Path)
		}
	}
	skipped = append(skipped, outcome.UnrecognizedVideos...)

	return &domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: selectedMain,
		TargetName:     targetName,
		Title:          title,
		Year:           year,
		Mode:           mode,
		MatchedPattern: outcome.MatchedPattern,
		DetectedParts:  buildMovieDetectedParts(selectedMain, version),
		Snapshot:       *snapshot,
		Changes: []domain.MovieRenameChange{
			{
				SourcePath: selectedMain,
				TargetPath: targetPath,
			},
		},
		SkippedFiles: skipped,
	}, ""
}

func buildTargetPath(sourcePath, targetName string) string {
	slashSrc := domain.NormalizeSnapshotPath(sourcePath)
	dir := path.Dir(slashSrc)
	if dir != "." && dir != "" && dir != "/" {
		return path.Join(dir, targetName)
	}
	return targetName
}

func isCleanSuccess(outcome *mediaparse.MovieParseOutcome, title, year, selectedMain string, plan *domain.MovieRenamePlan) bool {
	return len(outcome.MatchedVideos) == 1 &&
		len(outcome.UnrecognizedVideos) == 0 &&
		title != "" &&
		year != "" &&
		selectedMain != "" &&
		selectedMain != skipAllSentinel &&
		plan != nil
}
