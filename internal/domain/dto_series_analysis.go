package domain

import "time"

// SeriesAnalysisState задаёт одно из трёх состояний анализа сериала.
type SeriesAnalysisState string

const (
	SeriesAnalysisStateSuccess      SeriesAnalysisState = "success"
	SeriesAnalysisStateConflicts    SeriesAnalysisState = "conflicts"
	SeriesAnalysisStateUnrecognized SeriesAnalysisState = "unrecognized"
)

// SeriesFileRole описывает роль файла раздачи сериала после классификации и разбора.
type SeriesFileRole string

const (
	SeriesFileRoleMain            SeriesFileRole = "main"
	SeriesFileRoleSkip            SeriesFileRole = "skip"
	SeriesFileRoleUnrecognized    SeriesFileRole = "unrecognized"
	SeriesFileRoleIgnoredNonMedia SeriesFileRole = "ignored_non_media"
	SeriesFileRoleAuxiliaryMedia  SeriesFileRole = "auxiliary_media"
)

// SeriesEpisodeSelection задаёт по-эпизодный выбор основного видеофайла.
type SeriesEpisodeSelection struct {
	EpisodeNumber int
	SelectedFile  string // "__none__" чтобы пропустить весь спорный эпизод
	SelectedFiles []string
}

// SeriesAnalysisRequest содержит входные параметры первичного анализа или ручного пересчёта сериала.
type SeriesAnalysisRequest struct {
	TorrentHash       string
	ManualSubmitted   bool
	Pattern           string
	Title             string
	Season            string
	EpisodeSelections []SeriesEpisodeSelection
}

// SeriesFileEntry описывает отдельный файл раздачи сериала с его ролью и извлечёнными сведениями.
type SeriesFileEntry struct {
	Path             string
	Size             int64
	Role             SeriesFileRole
	RoleReason       string
	ExtractedTitle   string
	ExtractedSeason  string
	ExtractedEpisode string
	EpisodeNumber    int
	HasEpisode       bool
}

// SeriesEpisodeGroup группирует распознанные видеофайлы по номеру эпизода.
type SeriesEpisodeGroup struct {
	EpisodeNumber int
	EpisodeCode   string // Например, "E01"
	SelectedFile  string
	TargetName    string
	HasConflict   bool
	Videos        []SeriesFileEntry
}

// SeriesRenameChange задаёт одно переименование файла эпизода в предварительном плане.
type SeriesRenameChange struct {
	EpisodeNumber int
	SourcePath    string
	TargetPath    string // Относительный каталог + TargetName
	TargetName    string // Базовое имя Jellyfin без каталога
}

// SeriesRenamePlan содержит подготовленный план переименования сериала без побочных эффектов.
type SeriesRenamePlan struct {
	TorrentHash     string
	Title           string
	Season          string
	SeasonCode      string // Например, "S05"
	Mode            ProcessMode
	MatchedPattern  string
	DetectedParts   []string
	FirstTargetName string
	LastTargetName  string
	RangeSummary    string
	PartialAssembly bool
	MissingEpisodes []int
	Snapshot        InputSnapshot
	Changes         []SeriesRenameChange
	SkippedFiles    []string
	ReplaceHistory  *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// SeriesAnalysisResult представляет полный результат анализа загрузки сериала для UI.
type SeriesAnalysisResult struct {
	State                    SeriesAnalysisState
	TorrentHash              string
	TorrentName              string
	Category                 string
	TotalSize                int64
	TotalFiles               int
	IsIncomplete             bool
	Title                    string
	Season                   string
	SeasonCode               string
	MatchedStrategyName      string
	MatchedPattern           string
	EditablePattern          string
	SampleFile               string
	Warnings                 []string
	Conflicts                []string
	MissingEpisodes          []int
	MissingEpisodesCount     int
	MissingEpisodesTruncated bool
	EpisodeGroups            []SeriesEpisodeGroup
	UnrecognizedVideos       []SeriesFileEntry
	AuxiliaryMediaFiles      []SeriesFileEntry
	IgnoredNonMediaFiles     []SeriesFileEntry
	AllFiles                 []SeriesFileEntry
	Plan                     *SeriesRenamePlan
	PlanUnavailableReason    string
}

// SeriesSnapshotStrategy описывает правило разбора сериала в диагностическом снимке.
type SeriesSnapshotStrategy struct {
	Name          string `json:"name"`
	FolderPattern string `json:"folder_pattern,omitempty"`
	FilePattern   string `json:"file_pattern"`
}

// SeriesSnapshotExtensions описывает настроенные расширения медиафайлов в снимке.
type SeriesSnapshotExtensions struct {
	Video     []string `json:"video"`
	Audio     []string `json:"audio"`
	Subtitles []string `json:"subtitles"`
}

// SeriesSnapshotRules фиксирует действующие правила разбора без секретных полей.
type SeriesSnapshotRules struct {
	ActivePattern  string                    `json:"active_pattern,omitempty"`
	MatchedPattern string                    `json:"matched_pattern,omitempty"`
	Strategies     []SeriesSnapshotStrategy  `json:"strategies"`
	Extensions     SeriesSnapshotExtensions  `json:"extensions"`
	Placeholders   []SnapshotPlaceholderRule `json:"placeholders,omitempty"`
	PatternNotes   string                    `json:"pattern_notes,omitempty"`
}

// SeriesSnapshotFile описывает файл загрузки в диагностическом снимке.
type SeriesSnapshotFile struct {
	Path string         `json:"path"`
	Size int64          `json:"size"`
	Role SeriesFileRole `json:"role"`
}

// SeriesDiagnosticSnapshot представляет санитизированный диагностический снимок загрузки сериала.
type SeriesDiagnosticSnapshot struct {
	SchemaVersion         int                       `json:"schema_version"`
	GeneratedAt           time.Time                 `json:"generated_at"`
	TorrentHash           string                    `json:"torrent_hash"`
	TorrentName           string                    `json:"torrent_name"`
	Category              string                    `json:"category"`
	State                 SeriesAnalysisState       `json:"state"`
	CommonRoot            string                    `json:"common_root,omitempty"`
	PlanUnavailableReason string                    `json:"plan_unavailable_reason,omitempty"`
	Warnings              []string                  `json:"warnings,omitempty"`
	Conflicts             []string                  `json:"conflicts,omitempty"`
	Errors                []string                  `json:"errors,omitempty"`
	MissingEpisodes       []int                     `json:"missing_episodes,omitempty"`
	MissingEpisodesCount  int                       `json:"missing_episodes_count,omitempty"`
	Rules                 SeriesSnapshotRules       `json:"rules"`
	DirectorySamples      []SnapshotDirectorySample `json:"directory_samples,omitempty"`
	Files                 []SeriesSnapshotFile      `json:"files"`
}
