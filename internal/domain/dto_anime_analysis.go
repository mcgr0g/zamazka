package domain

import "time"

// AnimeAnalysisState задаёт одно из трёх состояний анализа сложной аниме-загрузки.
type AnimeAnalysisState string

const (
	AnimeAnalysisStateSuccess      AnimeAnalysisState = "success"
	AnimeAnalysisStateConflicts    AnimeAnalysisState = "conflicts"
	AnimeAnalysisStateUnrecognized AnimeAnalysisState = "unrecognized"
)

// AnimeVideoRole описывает роль спорного видеофайла в эпизоде аниме.
type AnimeVideoRole string

const (
	AnimeVideoRoleMain  AnimeVideoRole = "main"
	AnimeVideoRoleExtra AnimeVideoRole = "extra"
	AnimeVideoRoleSkip  AnimeVideoRole = "skip"
)

// AnimeFileRole описывает итоговую роль файла раздачи аниме после классификации и разбора.
type AnimeFileRole string

const (
	AnimeFileRoleMain            AnimeFileRole = "main"
	AnimeFileRoleExtra           AnimeFileRole = "extra"
	AnimeFileRoleAudio           AnimeFileRole = "audio"
	AnimeFileRoleSubtitles       AnimeFileRole = "subtitles"
	AnimeFileRolePoster          AnimeFileRole = "poster"
	AnimeFileRoleFont            AnimeFileRole = "font"
	AnimeFileRoleIgnoredNonMedia AnimeFileRole = "ignored_non_media"
	AnimeFileRoleUnrecognized    AnimeFileRole = "unrecognized"
	AnimeFileRoleUnmatchedTrack  AnimeFileRole = "unmatched_track"
	AnimeFileRoleSkip            AnimeFileRole = "skip"
)

// AnimeTrackKind различает тип внешней дорожки (озвучка или субтитры).
type AnimeTrackKind string

const (
	AnimeTrackKindAudio     AnimeTrackKind = "audio"
	AnimeTrackKindSubtitles AnimeTrackKind = "subtitles"
)

// AnimeEpisodeRemuxStatus описывает статус переиспользования эпизода при повторном анализе после сбойного remux.
type AnimeEpisodeRemuxStatus string

const (
	AnimeEpisodeRemuxStatusNeedsBuild   AnimeEpisodeRemuxStatus = "needs_build"
	AnimeEpisodeRemuxStatusReuseReady   AnimeEpisodeRemuxStatus = "reuse_ready"
	AnimeEpisodeRemuxStatusNeedsRebuild AnimeEpisodeRemuxStatus = "needs_rebuild"
)

// RemuxFileStatus отражает результат read-only проверки готового MKV-файла на диске.
type RemuxFileStatus string

const (
	RemuxFileIntact    RemuxFileStatus = "intact"
	RemuxFileMissing   RemuxFileStatus = "missing"
	RemuxFileCorrupted RemuxFileStatus = "corrupted"
)

// AnimeVideoSelection задаёт выбранную пользователем роль конкретного видеофайла в конфликтном эпизоде.
type AnimeVideoSelection struct {
	Path string
	Role AnimeVideoRole
}

// AnimeEpisodeSelection хранит выбор ролей видеофайлов для одного спорного эпизода.
type AnimeEpisodeSelection struct {
	EpisodeNumber int
	Videos        []AnimeVideoSelection
}

// AnimeGroupPreference передаёт пользовательский выбор активности и приоритета группы озвучки или субтитров.
type AnimeGroupPreference struct {
	Name    string
	Enabled bool
	Order   int
}

// AnimeAnalysisRequest содержит входные параметры первичного анализа или ручного пересчёта аниме-загрузки.
type AnimeAnalysisRequest struct {
	TorrentHash       string
	ManualSubmitted   bool
	Pattern           string
	Title             string
	Season            string
	EpisodeSelections []AnimeEpisodeSelection
	VoiceGroups       []AnimeGroupPreference
	SubtitleGroups    []AnimeGroupPreference
}

// AnimeGroupSummary описывает сводку по найденной группе озвучки или субтитров и её покрытию по эпизодам.
type AnimeGroupSummary struct {
	Kind                  AnimeTrackKind
	Name                  string
	Enabled               bool
	Order                 int
	CoverageCount         int
	TotalEpisodes         int
	MissingEpisodeNumbers []int
	UnmatchedTrackCount   int
}

// AnimeEpisodeTrackPlan описывает одну внешнюю аудио- или субтитровую дорожку в плане сборки эпизода.
type AnimeEpisodeTrackPlan struct {
	Kind           AnimeTrackKind
	Group          string
	Language       string
	SourcePath     string
	FlatTargetName string
}

// AnimeEpisodePlan задаёт план сборки и целевые имена Jellyfin для одного эпизода аниме.
type AnimeEpisodePlan struct {
	EpisodeNumber      int
	EpisodeCode        string
	VideoSourcePath    string
	BaseTargetName     string // Например, "One Punch Man - S02E01"
	RemuxTargetName    string // Например, "One Punch Man - S02E01.mkv"
	FlatVideoTarget    string // Например, "One Punch Man - S02E01.mkv"
	Tracks             []AnimeEpisodeTrackPlan
	RemuxStatus        AnimeEpisodeRemuxStatus
	ReuseReady         bool
	ExistingTargetPath string
	BuildFingerprint   string
}

// AnimeEnrichmentPlan содержит согласованный план обогащения сложной аниме-загрузки для подтверждения до обработки.
type AnimeEnrichmentPlan struct {
	TorrentHash               string
	Title                     string
	SeasonCode                string
	Mode                      ProcessMode
	DefaultStrategy           AnimeStrategy
	SelectedStrategy          AnimeStrategy
	MatchedPattern            string
	FirstTargetName           string
	LastTargetName            string
	RangeSummary              string
	PartialAssembly           bool
	HasIncompleteRemuxHistory bool
	ReusableEpisodesCount     int
	BuildEpisodesCount        int
	PosterFile                string
	ExtraFiles                []string
	FontFiles                 []string
	SelectedVoiceGroups       []string
	SelectedSubtitleGroups    []string
	MissingEpisodes           []int
	Episodes                  []AnimeEpisodePlan
	SkippedFiles              []string
	Snapshot                  InputSnapshot
	ReplaceHistory            *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// EffectiveStrategy возвращает явно выбранную пользователем стратегию либо стратегию по умолчанию плана.
func (p *AnimeEnrichmentPlan) EffectiveStrategy() AnimeStrategy {
	if p == nil {
		return ""
	}
	if p.SelectedStrategy != "" {
		return p.SelectedStrategy
	}
	return p.DefaultStrategy
}

// AnimeCompletedEpisodeRecord хранит параметры ранее завершённого эпизода из контрольной точки переупаковки.
type AnimeCompletedEpisodeRecord struct {
	EpisodeNumber    int
	TargetName       string
	TargetFilePath   string
	VideoPath        string
	AudioPaths       []string
	SubtitlePaths    []string
	FontPaths        []string
	BuildFingerprint string
	FileSize         int64
}

// AnimeRemuxCheckpoint описывает read-only снимок незавершённой или сбойной переупаковки из истории.
type AnimeRemuxCheckpoint struct {
	TorrentHash       string
	ProcessingStatus  AnimeProcessingStatus
	TargetPath        string
	CompletedEpisodes []AnimeCompletedEpisodeRecord
}

// AnimeFileEntry описывает отдельный файл аниме-раздачи с ролью и извлечёнными метаданными.
type AnimeFileEntry struct {
	Path             string
	Size             int64
	Role             AnimeFileRole
	RoleReason       string
	TrackKind        AnimeTrackKind
	GroupName        string
	Language         string
	ExtractedTitle   string
	ExtractedSeason  string
	ExtractedEpisode string
	EpisodeNumber    int
	HasEpisode       bool
}

// AnimeEpisodeConflictGroup группирует видеофайлы эпизода и текущие роли для разрешения конфликтов.
type AnimeEpisodeConflictGroup struct {
	EpisodeNumber int
	EpisodeCode   string
	SelectedMain  string
	TargetName    string
	HasConflict   bool
	Videos        []AnimeFileEntry
	VideoRoles    map[string]AnimeVideoRole
}

// AnimeAnalysisResult представляет полный результат анализа сложной аниме-загрузки для UI и последующих этапов.
type AnimeAnalysisResult struct {
	State                     AnimeAnalysisState
	TorrentHash               string
	TorrentName               string
	Category                  string
	TotalSize                 int64
	TotalFiles                int
	IsIncomplete              bool
	DefaultStrategy           AnimeStrategy
	Title                     string
	Season                    string
	SeasonCode                string
	MatchedStrategyName       string
	MatchedPattern            string
	EditablePattern           string
	SampleFile                string
	PosterFile                string
	ExtraFiles                []AnimeFileEntry
	FontFiles                 []AnimeFileEntry
	VoiceGroups               []AnimeGroupSummary
	SubtitleGroups            []AnimeGroupSummary
	EpisodeGroups             []AnimeEpisodeConflictGroup
	ConflictGroups            []AnimeEpisodeConflictGroup
	MissingEpisodes           []int
	UnmatchedTracks           []AnimeFileEntry
	UnrecognizedMedia         []AnimeFileEntry
	IgnoredNonMediaFiles      []AnimeFileEntry
	AllFiles                  []AnimeFileEntry
	Warnings                  []string
	Conflicts                 []string
	HasIncompleteRemuxHistory bool
	HasPreparedFinalization   bool
	ReusableEpisodesCount     int
	BuildEpisodesCount        int
	Plan                      *AnimeEnrichmentPlan
	PlanUnavailableReason     string
}

// AnimeSnapshotStrategy описывает правило разбора аниме в диагностическом снимке.
type AnimeSnapshotStrategy struct {
	Name          string `json:"name"`
	FolderPattern string `json:"folder_pattern,omitempty"`
	FilePattern   string `json:"file_pattern"`
}

// AnimeSnapshotExtensions описывает настроенные расширения медиафайлов в диагностическом снимке.
type AnimeSnapshotExtensions struct {
	Video     []string `json:"video"`
	Audio     []string `json:"audio"`
	Subtitles []string `json:"subtitles"`
}

// AnimeSnapshotExtras описывает правила определения бонусов в диагностическом снимке.
type AnimeSnapshotExtras struct {
	Directories []string `json:"directories"`
	Markers     []string `json:"markers"`
}

// AnimeSnapshotRules фиксирует действующие правила разбора без секретных полей.
type AnimeSnapshotRules struct {
	ActivePattern  string                    `json:"active_pattern,omitempty"`
	MatchedPattern string                    `json:"matched_pattern,omitempty"`
	Strategies     []AnimeSnapshotStrategy   `json:"strategies"`
	Extensions     AnimeSnapshotExtensions   `json:"extensions"`
	Extras         AnimeSnapshotExtras       `json:"extras"`
	Placeholders   []SnapshotPlaceholderRule `json:"placeholders,omitempty"`
	PatternNotes   string                    `json:"pattern_notes,omitempty"`
}

// AnimeSnapshotFile описывает файл загрузки в диагностическом снимке.
type AnimeSnapshotFile struct {
	Path      string        `json:"path"`
	Size      int64         `json:"size"`
	Role      AnimeFileRole `json:"role"`
	GroupName string        `json:"group_name,omitempty"`
}

// AnimeSnapshotGroup описывает группу озвучки или субтитров в диагностическом снимке.
type AnimeSnapshotGroup struct {
	Kind                  AnimeTrackKind `json:"kind"`
	Name                  string         `json:"name"`
	Enabled               bool           `json:"enabled"`
	Order                 int            `json:"order"`
	CoverageCount         int            `json:"coverage_count"`
	TotalEpisodes         int            `json:"total_episodes"`
	MissingEpisodeNumbers []int          `json:"missing_episode_numbers,omitempty"`
}

// AnimeDiagnosticSnapshot представляет санитизированный диагностический снимок аниме-загрузки без секретов.
type AnimeDiagnosticSnapshot struct {
	SchemaVersion         int                       `json:"schema_version"`
	GeneratedAt           time.Time                 `json:"generated_at"`
	TorrentHash           string                    `json:"torrent_hash"`
	TorrentName           string                    `json:"torrent_name"`
	Category              string                    `json:"category"`
	State                 AnimeAnalysisState        `json:"state"`
	CommonRoot            string                    `json:"common_root,omitempty"`
	PlanUnavailableReason string                    `json:"plan_unavailable_reason,omitempty"`
	Warnings              []string                  `json:"warnings,omitempty"`
	Conflicts             []string                  `json:"conflicts,omitempty"`
	MissingEpisodes       []int                     `json:"missing_episodes,omitempty"`
	Rules                 AnimeSnapshotRules        `json:"rules"`
	VoiceGroups           []AnimeSnapshotGroup      `json:"voice_groups,omitempty"`
	SubtitleGroups        []AnimeSnapshotGroup      `json:"subtitle_groups,omitempty"`
	PosterFile            string                    `json:"poster_file,omitempty"`
	Fonts                 *SnapshotFontsSummary     `json:"fonts,omitempty"`
	DirectorySamples      []SnapshotDirectorySample `json:"directory_samples,omitempty"`
	Files                 []AnimeSnapshotFile       `json:"files"`
}
