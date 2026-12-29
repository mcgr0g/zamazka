package domain

import "time"

// MovieAnalysisState задаёт одно из трёх состояний анализа фильма.
type MovieAnalysisState string

const (
	MovieAnalysisStateSuccess      MovieAnalysisState = "success"
	MovieAnalysisStateConflicts    MovieAnalysisState = "conflicts"
	MovieAnalysisStateUnrecognized MovieAnalysisState = "unrecognized"
)

// MovieFileRole описывает роль файла раздачи после классификации и разбора.
type MovieFileRole string

const (
	MovieFileRoleMain            MovieFileRole = "main"
	MovieFileRoleSkip            MovieFileRole = "skip"
	MovieFileRoleUnrecognized    MovieFileRole = "unrecognized"
	MovieFileRoleIgnoredNonMedia MovieFileRole = "ignored_non_media"
	MovieFileRoleAuxiliaryMedia  MovieFileRole = "auxiliary_media"
)

// MovieAnalysisRequest содержит входные параметры первичного анализа или ручного пересчёта.
type MovieAnalysisRequest struct {
	TorrentHash       string
	ManualSubmitted   bool
	MetadataSubmitted bool
	Pattern           string
	Title             string
	Year              string
	Version           string
	SelectedMainFile  string
	SelectedMainFiles []string
}

// MovieFileEntry описывает отдельный файл раздачи с его ролью и извлечёнными сведениями.
type MovieFileEntry struct {
	Path             string
	Size             int64
	Role             MovieFileRole
	RoleReason       string
	ExtractedTitle   string
	ExtractedYear    string
	ExtractedVersion string
}

// MovieRenameChange задаёт одно переименование файла в предварительном плане.
type MovieRenameChange struct {
	SourcePath string
	TargetPath string
}

// MovieRenamePlan содержит подготовленный план переименования фильма без побочных эффектов.
type MovieRenamePlan struct {
	TorrentHash    string
	MainSourceFile string
	TargetName     string
	Title          string
	Year           string
	Mode           ProcessMode
	MatchedPattern string
	DetectedParts  []string
	Snapshot       InputSnapshot
	Changes        []MovieRenameChange
	SkippedFiles   []string
	ReplaceHistory *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// MovieAnalysisResult представляет полный результат анализа загрузки фильма для UI.
type MovieAnalysisResult struct {
	State                 MovieAnalysisState
	TorrentHash           string
	TorrentName           string
	Category              string
	TotalSize             int64
	TotalFiles            int
	IsIncomplete          bool
	Title                 string
	Year                  string
	Version               string
	MatchedStrategyName   string
	MatchedPattern        string
	EditablePattern       string
	SampleFile            string
	Warnings              []string
	Conflicts             []string
	RecognizedVideos      []MovieFileEntry
	UnrecognizedVideos    []MovieFileEntry
	AuxiliaryMediaFiles   []MovieFileEntry
	IgnoredNonMediaFiles  []MovieFileEntry
	AllFiles              []MovieFileEntry
	SelectedMainFile      string
	Plan                  *MovieRenamePlan
	PlanUnavailableReason string
}

// MovieSnapshotStrategy описывает правило разбора фильма в диагностическом снимке.
type MovieSnapshotStrategy struct {
	Name          string `json:"name"`
	FolderPattern string `json:"folder_pattern,omitempty"`
	FilePattern   string `json:"file_pattern"`
}

// MovieSnapshotExtensions описывает настроенные расширения медиафайлов в снимке.
type MovieSnapshotExtensions struct {
	Video     []string `json:"video"`
	Audio     []string `json:"audio"`
	Subtitles []string `json:"subtitles"`
}

// MovieSnapshotRules фиксирует действующие правила разбора без секретных полей.
type MovieSnapshotRules struct {
	ActivePattern  string                    `json:"active_pattern,omitempty"`
	MatchedPattern string                    `json:"matched_pattern,omitempty"`
	Strategies     []MovieSnapshotStrategy   `json:"strategies"`
	Extensions     MovieSnapshotExtensions   `json:"extensions"`
	Placeholders   []SnapshotPlaceholderRule `json:"placeholders,omitempty"`
	PatternNotes   string                    `json:"pattern_notes,omitempty"`
}

// MovieSnapshotFile описывает файл загрузки в диагностическом снимке.
type MovieSnapshotFile struct {
	Path string        `json:"path"`
	Size int64         `json:"size"`
	Role MovieFileRole `json:"role"`
}

// MovieDiagnosticSnapshot представляет санитизированный диагностический снимок загрузки фильма.
type MovieDiagnosticSnapshot struct {
	SchemaVersion         int                 `json:"schema_version"`
	GeneratedAt           time.Time           `json:"generated_at"`
	TorrentHash           string              `json:"torrent_hash"`
	TorrentName           string              `json:"torrent_name"`
	Category              string              `json:"category"`
	State                 MovieAnalysisState  `json:"state"`
	CommonRoot            string              `json:"common_root,omitempty"`
	PlanUnavailableReason string              `json:"plan_unavailable_reason,omitempty"`
	Warnings              []string            `json:"warnings,omitempty"`
	Conflicts             []string            `json:"conflicts,omitempty"`
	Rules                 MovieSnapshotRules  `json:"rules"`
	Files                 []MovieSnapshotFile `json:"files"`
}

// MoviePlaceholderDoc описывает поддерживаемый плейсхолдер паттерна фильма для справки в интерфейсе.
type MoviePlaceholderDoc struct {
	Token       string
	Description string
}

// SupportedMoviePlaceholders возвращает единый список поддерживаемых плейсхолдеров паттерна фильма.
func SupportedMoviePlaceholders() []MoviePlaceholderDoc {
	return []MoviePlaceholderDoc{
		{Token: "%t", Description: "Название фильма"},
		{Token: "%y", Description: "Год выхода (4 цифры)"},
		{Token: "%v", Description: "Версия или издание (например, Director's Cut, 1080p)"},
		{Token: "%*", Description: "Произвольный текст (качество, релиз-группа и прочее)"},
	}
}
