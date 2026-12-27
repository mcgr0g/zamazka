package domain

import (
	"errors"
	"math"
	"strings"
)

const completeDownloadProgress = 1.0

// HistoryReplaceTarget адресует существующую завершённую запись истории,
// чей хеш атомарно заменяется при успешном применении перезагрузки.
type HistoryReplaceTarget struct {
	Key              HistoryKey      `json:"key"`
	OldHash          string          `json:"old_hash"`
	ExpectedRevision HistoryRevision `json:"expected_revision"`
}

// Valid сообщает, что цель замены содержит корректный ключ, прежний хеш и ревизию.
func (t *HistoryReplaceTarget) Valid() bool {
	return t != nil &&
		t.Key.Valid() &&
		strings.TrimSpace(t.OldHash) != "" &&
		!t.ExpectedRevision.Empty()
}

// RedownloadChangeKind классифицирует характер различий между прежней и новой загрузками.
type RedownloadChangeKind string

const (
	RedownloadChangeSizeChanged  RedownloadChangeKind = "size_changed"
	RedownloadChangeFilesAdded   RedownloadChangeKind = "files_added"
	RedownloadChangeFilesRenamed RedownloadChangeKind = "files_renamed"
	RedownloadChangeIdentical    RedownloadChangeKind = "identical_files"
)

// RedownloadMatchStatus отражает итог проверки загрузки на перезагрузку.
type RedownloadMatchStatus string

const (
	RedownloadStatusNone     RedownloadMatchStatus = "none"
	RedownloadStatusNotReady RedownloadMatchStatus = "not_ready"
	RedownloadStatusReady    RedownloadMatchStatus = "ready"
	RedownloadStatusBlocked  RedownloadMatchStatus = "blocked"
)

// RedownloadBlockReason указывает причину остановки переноса прежних исправлений.
type RedownloadBlockReason string

const (
	BlockNotComplete            RedownloadBlockReason = "not_complete"
	BlockLiveOldTorrent         RedownloadBlockReason = "live_old_torrent"
	BlockInsufficientSimilarity RedownloadBlockReason = "insufficient_similarity"
	BlockAmbiguousMatch         RedownloadBlockReason = "ambiguous_match"
	BlockMovieMultipleVideos    RedownloadBlockReason = "movie_multiple_videos"
	BlockPatternMismatch        RedownloadBlockReason = "pattern_mismatch"
	BlockMissingAnimeGroup      RedownloadBlockReason = "missing_anime_group"
	BlockRemuxTargetOverlap     RedownloadBlockReason = "remux_target_overlap"
	BlockPresetInvalid          RedownloadBlockReason = "preset_invalid"
)

// RedownloadFileDiff содержит простой машинный diff по файлам без парсинга номеров серий.
type RedownloadFileDiff struct {
	OldFileCount     int                    `json:"old_file_count"`
	NewFileCount     int                    `json:"new_file_count"`
	AddedCount       int                    `json:"added_count"`
	RemovedCount     int                    `json:"removed_count"`
	SizeChangedCount int                    `json:"size_changed_count"`
	RenamedCount     int                    `json:"renamed_count"`
	UnchangedCount   int                    `json:"unchanged_count"`
	ChangeKinds      []RedownloadChangeKind `json:"change_kinds,omitempty"`
}

// RedownloadTorrentInput описывает метаданные загрузки qBittorrent для оценки перезагрузки.
type RedownloadTorrentInput struct {
	Hash        string
	Name        string
	Category    string
	SavePath    string
	ContentPath string
	Size        int64
	NumFiles    int
	AddedOn     int64
	State       string
	Progress    float64
}

// RedownloadHistoryCandidate содержит постоянные данные завершённой записи истории,
// используемые при поиске совпадений и сборке плана перезагрузки.
type RedownloadHistoryCandidate struct {
	Key            HistoryKey
	TorrentHash    string
	Revision       HistoryRevision
	Orphaned       bool
	Title          string
	Year           string
	Season         int
	CustomPattern  string
	PosterURL      string
	SavePath       string
	TargetPath     string
	Strategy       AnimeStrategy
	VoiceGroups    []string
	SubtitleGroups []string
	PlanJSON       string
	Snapshot       InputSnapshot
	Fact           EnrichmentFact
	Artifacts      []ExternalArtifact
}

// RedownloadMatchResult содержит результат чистого сопоставления файлов загрузки с историей.
type RedownloadMatchResult struct {
	Status          RedownloadMatchStatus
	BlockReason     RedownloadBlockReason
	Candidate       *RedownloadHistoryCandidate
	AmbiguousTitles []string
	Diff            RedownloadFileDiff
	PathMatch       bool
	Detail          string
}

// RedownloadBadge описывает компактную пометку перезагрузки для карточки в списке «Загрузки».
type RedownloadBadge struct {
	Status         RedownloadMatchStatus
	BlockReason    RedownloadBlockReason
	HistoryKey     HistoryKey
	HistoryTitle   string
	HistorySub     string
	OldHash        string
	OldOrphaned    bool
	SourceCategory string
	Diff           RedownloadFileDiff
	SummaryText    string
	ReuseCount     int
	RebuildCount   int
	IsRemux        bool
}

// TargetRedownloadItem описывает обнаруженную перезагрузку из целевой категории после обогащения.
type TargetRedownloadItem struct {
	Hash     string
	Name     string
	Category string
	SavePath string
	Size     int64
	NumFiles int
	AddedOn  int64
	State    string
	Progress float64
	Badge    RedownloadBadge
}

// RedownloadSectionResult объединяет пометки для категории ожидания и обнаруженные перезагрузки из целевой категории.
type RedownloadSectionResult struct {
	Badges      map[string]RedownloadBadge
	TargetItems []TargetRedownloadItem
}

// RedownloadEvaluation содержит полную оценку перезагрузки для экрана 10 и автоприменения.
type RedownloadEvaluation struct {
	ContentType      DownloadCategory
	Torrent          RedownloadTorrentInput
	Status           RedownloadMatchStatus
	BlockReason      RedownloadBlockReason
	BlockDetail      string
	Candidate        *RedownloadHistoryCandidate
	AmbiguousTitles  []string
	OldTorrentLive   bool
	OldTorrentCat    string
	Diff             RedownloadFileDiff
	FilesFingerprint string
	MoviePlan        *MovieRenamePlan
	SeriesPlan       *SeriesRenamePlan
	AnimePlan        *AnimeEnrichmentPlan
	RemuxReuseCount  int
	RemuxBuildCount  int
	RemuxSizeChanged int
	RemuxNewEpisodes int
	Warnings         []string
}

// RedownloadApplyRequest задаёт параметры ручного подтверждения или DryRun применения перезагрузки.
type RedownloadApplyRequest struct {
	ContentType      DownloadCategory
	TorrentHash      string
	OldID            string
	OldHash          string
	ExpectedRevision HistoryRevision
	DryRun           bool
	PlanJSON         string
}

// RedownloadApplyOutcome возвращает результат DryRun или реального применения перезагрузки.
type RedownloadApplyOutcome struct {
	ContentType DownloadCategory
	ApplyResult *ApplyResult
	AnimeResult *AnimeProcessResult
	Replace     *HistoryReplaceTarget
	PlanJSON    string
}

// RedownloadScanSummary отражает статистику одного прохода автопроверки по расписанию.
type RedownloadScanSummary struct {
	Checked       int
	Applied       int
	Blocked       int
	SkippedFailed int
	Errors        int
}

// IsDownloadCompleteForRedownload проверяет, что загрузка завершена на 100%
// и находится в одном из безопасных неактивных состояний qBittorrent 5.
func IsDownloadCompleteForRedownload(progress float64, state string) bool {
	if math.IsNaN(progress) || progress < completeDownloadProgress {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "uploading", "stalledup", "queuedup", "forcedup", "pausedup", "stoppedup":
		return true
	default:
		return false
	}
}

// Sentinel-ошибки сценариев обработки перезагрузок.
var (
	ErrRedownloadNotFound         = errors.New("redownload torrent not found")
	ErrRedownloadNotReady         = errors.New("redownload torrent is not complete")
	ErrRedownloadBlocked          = errors.New("redownload blocked by safeguard")
	ErrRedownloadNoMatch          = errors.New("redownload history match not found")
	ErrRedownloadSnapshotMismatch = errors.New("redownload snapshot mismatch")
	ErrRedownloadRevisionConflict = errors.New("redownload history revision conflict")
	ErrRedownloadQBUnavailable    = errors.New("redownload qbittorrent unavailable")
	ErrRedownloadQBAuthFailed     = errors.New("redownload qbittorrent authentication failed")
	ErrRedownloadQBRejected       = errors.New("redownload qbittorrent rejected request")
	ErrRedownloadQBTimeout        = errors.New("redownload qbittorrent timeout")
)
