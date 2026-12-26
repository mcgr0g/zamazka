package domain

import "errors"

// PostActionBlockedCode классифицирует причину блокировки пост-действий для записи истории.
type PostActionBlockedCode string

const (
	PostActionBlockedNone          PostActionBlockedCode = ""
	PostActionBlockedQBUnavailable PostActionBlockedCode = "qb_unavailable"
	PostActionBlockedTorrentAbsent PostActionBlockedCode = "torrent_absent"
	PostActionBlockedFilesDiverged PostActionBlockedCode = "files_diverged"
	PostActionBlockedRemuxMissing  PostActionBlockedCode = "remux_missing"
)

// PostActionCardState описывает состояние доступности пост-действий, постера и nfo-файла для карточки истории.
type PostActionCardState struct {
	Available           bool
	BlockedCode         PostActionBlockedCode
	BlockedReason       string
	Revision            HistoryRevision
	CustomPattern       string
	PosterURL           string
	HasPoster           bool
	PosterFileName      string
	NFOEligible         bool
	NFOIneligibleReason string
	HasNFO              bool
	NFOFileName         string
	IsRemux             bool
	IsSingleFileTorrent bool
}

// PostActionPlannedRename описывает одно планируемое или выполненное переименование/перемещение файла.
type PostActionPlannedRename struct {
	SourcePath  string
	CurrentPath string
	TargetPath  string
	Kind        string
	EpisodeCode string
}

// PostActionEditView содержит данные формы правки названия/паттерна и предпросмотра переименований.
type PostActionEditView struct {
	Key                    HistoryKey
	Revision               HistoryRevision
	ContentType            DownloadCategory
	Strategy               AnimeStrategy
	Title                  string
	Subtitle               string
	Season                 string
	Year                   string
	MovieVersion           string
	Pattern                string
	EditablePattern        string
	OriginalNames          []string
	Available              bool
	BlockedCode            PostActionBlockedCode
	BlockedReason          string
	CurrentTargetDir       string
	PlannedTargetDir       string
	DirWillMove            bool
	HasNFO                 bool
	NFOFileName            string
	WillRecreateNFO        bool
	SingleFilePosterRename *PostActionPlannedRename
	PlannedRenames         []PostActionPlannedRename
	HasChanges             bool
	ValidationError        string
	Warnings               []string
}

// PostActionRenameRequest задаёт параметры предпросмотра, пробного запуска или применения переименования.
type PostActionRenameRequest struct {
	Key          HistoryKey
	Revision     HistoryRevision
	Title        string
	Season       string
	Year         string
	MovieVersion string
	Pattern      string
	DryRun       bool
}

// PostActionStepKind различает шаги операции повторного переименования.
type PostActionStepKind string

const (
	PostActionStepRenameFile    PostActionStepKind = "rename_file"
	PostActionStepMoveArtifact  PostActionStepKind = "move_artifact"
	PostActionStepRenamePoster  PostActionStepKind = "rename_poster"
	PostActionStepRecreateNFO   PostActionStepKind = "recreate_nfo"
	PostActionStepRemoveOldNFO  PostActionStepKind = "remove_old_nfo"
	PostActionStepCleanupDir    PostActionStepKind = "cleanup_dir"
	PostActionStepUpdateHistory PostActionStepKind = "update_history"
)

// PostActionStepOutcome описывает исход отдельного шага пост-действия.
type PostActionStepOutcome string

const (
	PostActionStepDone          PostActionStepOutcome = "done"
	PostActionStepAlreadyAbsent PostActionStepOutcome = "already_absent"
	PostActionStepNotPerformed  PostActionStepOutcome = "not_performed"
	PostActionStepError         PostActionStepOutcome = "error"
	PostActionStepUnknown       PostActionStepOutcome = "unknown"
)

// PostActionStep фиксирует результат одного шага операции повторного переименования.
type PostActionStep struct {
	Kind       PostActionStepKind
	Outcome    PostActionStepOutcome
	SourcePath string
	TargetPath string
	Label      string
	Message    string
}

// PostActionRenameOutcome содержит итог пробного запуска или применения повторного переименования.
type PostActionRenameOutcome struct {
	Key               HistoryKey
	NewRevision       HistoryRevision
	DryRun            bool
	Completed         bool
	HistoryUpdated    bool
	ExternalSucceeded bool
	Title             string
	Subtitle          string
	CurrentTargetDir  string
	NewTargetDir      string
	Operations        []PostActionPlannedRename
	ExecutedSteps     []PostActionStep
	RemainingSteps    []PostActionStep
	FailedStepLabel   string
	Warnings          []string
}

// PostActionPosterRequest задаёт параметры скачивания и сохранения постера по ссылке.
type PostActionPosterRequest struct {
	Key       HistoryKey
	Revision  HistoryRevision
	PosterURL string
}

// PostActionPosterOutcome описывает результат сохранения или замены файла постера.
type PostActionPosterOutcome struct {
	Key          HistoryKey
	NewRevision  HistoryRevision
	PosterURL    string
	FilePath     string
	FileName     string
	ReplacedPath string
}

// PostActionNFORequest задаёт параметры операции создания, обновления или удаления nfo-файла.
type PostActionNFORequest struct {
	Key      HistoryKey
	Revision HistoryRevision
}

// PostActionNFOOutcome описывает результат создания, обновления или удаления nfo-файла.
type PostActionNFOOutcome struct {
	Key           HistoryKey
	NewRevision   HistoryRevision
	Action        string
	FilePath      string
	FileName      string
	AlreadyAbsent bool
}

// EpisodeNFO содержит поля XML-документа <episodedetails> для единственной серии.
type EpisodeNFO struct {
	Title     string
	ShowTitle string
	Season    int
	Episode   int
}

// DownloadedPoster содержит проверенные байты, расширение и MIME-тип скачанного постера.
type DownloadedPoster struct {
	Content     []byte
	Extension   string
	ContentType string
}

// PostActionFileMove описывает один локальный перенос или переименование файла через os.Root.
type PostActionFileMove struct {
	SourcePath string
	TargetPath string
	Kind       string
}

// PostActionMovedFile фиксирует выполненный локальный перенос с новой идентичностью объекта.
type PostActionMovedFile struct {
	SourcePath string
	TargetPath string
	Kind       string
	Identity   FileIdentity
}

// PostActionDirCleanupResult фиксирует результат попытки удалить один пустой каталог.
type PostActionDirCleanupResult struct {
	Dir           string
	Removed       bool
	AlreadyAbsent bool
	NotEmpty      bool
	Err           error
}

// PostActionTorrentView описывает наблюдаемое состояние загрузки и списка её файлов в qBittorrent.
type PostActionTorrentView struct {
	Hash        string
	Name        string
	Category    string
	SavePath    string
	ContentPath string
	Present     bool
	Files       []InputSnapshotFile
}

// PostActionRecord объединяет опубликованный факт истории с параметрами записи для пост-действий.
type PostActionRecord struct {
	Completed     CompletedEnrichment
	Title         string
	Year          string
	Season        int
	MovieVersion  string
	Mode          string
	CustomPattern string
	PosterURL     string
	SavePath      string
	TargetPath    string
	Strategy      AnimeStrategy
	PlanJSON      string
	PlanDigest    string
	RemuxEpisodes []AnimeCompletedEpisodeRecord
}

// PostActionDBUpdate описывает атомарное обновление завершённой записи после пост-действия.
type PostActionDBUpdate struct {
	Key                  HistoryKey
	ExpectedRevision     HistoryRevision
	NewRevision          HistoryRevision
	Title                string
	Year                 string
	Season               int
	Mode                 string
	CustomPattern        string
	PosterURL            string
	TargetPath           string
	Fact                 EnrichmentFact
	UpsertArtifacts      []ExternalArtifact
	RemoveArtifactPaths  []string
	ReplaceRemuxEpisodes bool
	RemuxEpisodes        []AnimeCompletedEpisodeRecord
}

// Sentinel-ошибки пост-действий. Объявлены в домене, чтобы Web UI мог различать их
// через errors.Is без импорта прикладного или инфраструктурного пакета.
var (
	ErrPostActionInvalidRequest     = errors.New("invalid post-action request")
	ErrPostActionQBUnavailable      = errors.New("qbittorrent unavailable for post-action")
	ErrPostActionQBOutcomeUnknown   = errors.New("qbittorrent post-action outcome unknown")
	ErrPostActionQBRejected         = errors.New("qbittorrent rejected post-action")
	ErrPostActionTorrentAbsent      = errors.New("torrent absent in qbittorrent")
	ErrPostActionFilesDiverged      = errors.New("torrent files diverged from history")
	ErrPostActionRemuxMissing       = errors.New("remux directory or files missing")
	ErrPostActionInvalidPattern     = errors.New("invalid rename pattern")
	ErrPostActionInvalidInput       = errors.New("invalid post-action input")
	ErrPostActionTargetConflict     = errors.New("target file path conflict")
	ErrPostActionInvalidPosterURL   = errors.New("invalid poster url")
	ErrPostActionPosterURLBlocked   = errors.New("poster url blocked")
	ErrPostActionPosterTooLarge     = errors.New("poster image too large")
	ErrPostActionPosterInvalidImage = errors.New("poster response is not a valid image")
	ErrPostActionPosterFetchFailed  = errors.New("poster download failed")
	ErrPostActionNFONotEligible     = errors.New("nfo is only available for single-episode entries")
	ErrPostActionPartialFailure     = errors.New("post-action partially failed")
	ErrPostActionHistorySaveFailed  = errors.New("post-action history save failed")
	ErrPostActionFilesystemFailed   = errors.New("post-action filesystem operation failed")
)
