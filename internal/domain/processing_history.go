package domain

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// История завершённых обогащений: общие доменные контракты публикации, чтения,
// подготовки страницы подтверждения и подтверждённого удаления.

// HistoryKey однозначно адресует завершённое обогащение типом контента и UUID.
type HistoryKey struct {
	ContentType DownloadCategory `json:"content_type"`
	ID          string           `json:"id"`
}

// Valid сообщает, что ключ содержит известный тип контента и непустой UUID.
func (k HistoryKey) Valid() bool {
	if k.ID == "" {
		return false
	}
	switch k.ContentType {
	case CategorySerial, CategoryKino, CategoryAnime:
		return true
	default:
		return false
	}
}

func (k HistoryKey) String() string {
	return string(k.ContentType) + "/" + k.ID
}

// HistoryRevision идентифицирует конкретную публикацию факта завершения.
// Версия не выводится из времени или дайджеста плана.
type HistoryRevision string

// Empty сообщает, что ревизия отсутствует.
func (r HistoryRevision) Empty() bool { return r == "" }

// HistoryAction описывает действие пользователя над записью истории.
type HistoryAction string

const (
	HistoryActionDelete           HistoryAction = "delete"
	HistoryActionDeleteRemuxFiles HistoryAction = "delete-remux-files"
	HistoryActionForget           HistoryAction = "forget"
)

// Valid сообщает, что действие известно.
func (a HistoryAction) Valid() bool {
	switch a {
	case HistoryActionDelete, HistoryActionDeleteRemuxFiles, HistoryActionForget:
		return true
	default:
		return false
	}
}

// RemuxOnly сообщает, что действие удаляет только результаты переупаковки.
func (a HistoryAction) RemuxOnly() bool { return a == HistoryActionDeleteRemuxFiles }

// TouchesExternalSystems сообщает, что действие требует qBittorrent или файловой системы.
func (a HistoryAction) TouchesExternalSystems() bool {
	return a == HistoryActionDelete || a == HistoryActionDeleteRemuxFiles
}

// ParseHistoryAction разбирает действие из маршрута.
func ParseHistoryAction(raw string) (HistoryAction, error) {
	action := HistoryAction(raw)
	if !action.Valid() {
		return "", fmt.Errorf("%w: %q", ErrHistoryActionNotAllowed, raw)
	}
	return action, nil
}

// HistoryCommand содержит ключ, непрозрачную версию публикации и выбранное действие.
type HistoryCommand struct {
	Key      HistoryKey
	Revision HistoryRevision
	Action   HistoryAction
}

// HistoryStepKind различает шаги операции удаления.
type HistoryStepKind string

const (
	HistoryStepTorrentInspect HistoryStepKind = "torrent_inspect"
	HistoryStepTorrentDelete  HistoryStepKind = "torrent_delete"
	HistoryStepTagRemove      HistoryStepKind = "tag_remove"
	HistoryStepFileCleanup    HistoryStepKind = "file_cleanup"
	HistoryStepDirCleanup     HistoryStepKind = "directory_cleanup"
	HistoryStepHistoryDelete  HistoryStepKind = "history_delete"
)

// HistoryStepOutcome описывает исход отдельного шага.
type HistoryStepOutcome string

const (
	HistoryStepDone          HistoryStepOutcome = "done"
	HistoryStepAlreadyAbsent HistoryStepOutcome = "already_absent"
	HistoryStepNotPerformed  HistoryStepOutcome = "not_performed"
	HistoryStepError         HistoryStepOutcome = "error"
	HistoryStepUnknown       HistoryStepOutcome = "unknown"
)

// HistoryStep фиксирует исход одного шага операции.
type HistoryStep struct {
	Kind    HistoryStepKind    `json:"kind"`
	Outcome HistoryStepOutcome `json:"outcome"`
	Target  string             `json:"target,omitempty"`
	Message string             `json:"message,omitempty"`
}

// HistoryOutcome накапливает фактический исход операции удаления.
// Запись истории остаётся, пока HistoryRemoved ложно.
type HistoryOutcome struct {
	Key            HistoryKey    `json:"key"`
	Action         HistoryAction `json:"action"`
	HistoryRemoved bool          `json:"history_removed"`
	Steps          []HistoryStep `json:"steps,omitempty"`
	ProblemPaths   []string      `json:"problem_paths,omitempty"`
	Warnings       []string      `json:"warnings,omitempty"`
}

// AddStep добавляет шаг к накопленному исходу.
func (o *HistoryOutcome) AddStep(step HistoryStep) {
	o.Steps = append(o.Steps, step)
}

// Failed сообщает, что хотя бы один шаг завершился ошибкой или неизвестным исходом.
func (o *HistoryOutcome) Failed() bool {
	for i := range o.Steps {
		switch o.Steps[i].Outcome {
		case HistoryStepError, HistoryStepUnknown:
			return true
		}
	}
	return false
}

// HistorySummaryData содержит компактную проекцию факта для списка и карточки.
type HistorySummaryData struct {
	Title           string        `json:"title"`
	Subtitle        string        `json:"subtitle,omitempty"`
	Strategy        AnimeStrategy `json:"strategy,omitempty"`
	Category        string        `json:"category,omitempty"`
	RemuxTag        string        `json:"remux_tag,omitempty"`
	TagAssigned     bool          `json:"tag_assigned,omitempty"`
	BasePath        string        `json:"base_path,omitempty"`
	EpisodeCount    int           `json:"episode_count,omitempty"`
	FirstTargetName string        `json:"first_target_name,omitempty"`
	LastTargetName  string        `json:"last_target_name,omitempty"`
	HasPoster       bool          `json:"has_poster,omitempty"`
	HasExtra        bool          `json:"has_extra,omitempty"`
	HasNFO          bool          `json:"has_nfo,omitempty"`
}

// HistorySummary объединяет ключ публикации с компактной проекцией.
type HistorySummary struct {
	HistorySummaryData
	Key         HistoryKey      `json:"key"`
	TorrentHash string          `json:"torrent_hash,omitempty"`
	Revision    HistoryRevision `json:"revision"`
	CompletedAt time.Time       `json:"completed_at"`
}

// HistoryRename описывает соответствие исходного и итогового имени файла.
type HistoryRename struct {
	SourceName string `json:"source_name"`
	TargetName string `json:"target_name"`
}

// HistoryFactFile описывает созданный приложением материал с полным путём.
type HistoryFactFile struct {
	Kind       ExternalArtifactKind `json:"kind"`
	Path       string               `json:"path"`
	SourcePath string               `json:"source_path,omitempty"`
	Identity   FileIdentity         `json:"identity"`
}

// FileIdentity фиксирует наблюдаемые признаки объекта файловой системы.
// На платформах без device/inode сравниваются размер и время изменения.
type FileIdentity struct {
	DeviceID        uint64 `json:"device_id,omitempty"`
	Inode           uint64 `json:"inode,omitempty"`
	Size            int64  `json:"size"`
	ModTimeUnixNano int64  `json:"mtime_unix_nano"`
}

// HasNodeIdentity сообщает, что платформа предоставила устройство и inode.
func (f FileIdentity) HasNodeIdentity() bool { return f.DeviceID != 0 || f.Inode != 0 }

// IsZero сообщает, что идентичность объекта не фиксировалась.
func (f FileIdentity) IsZero() bool {
	return f.DeviceID == 0 && f.Inode == 0 && f.Size == 0 && f.ModTimeUnixNano == 0
}

// IsComplete сообщает, что идентичность достаточна для безопасного сравнения и автоочистки.
func (f FileIdentity) IsComplete() bool {
	return !f.IsZero() && f.ModTimeUnixNano != 0
}

// Matches сравнивает зафиксированную и наблюдаемую идентичность объекта.
// При доступной с одной стороны паре device/inode она обязательна с обеих.
func (f FileIdentity) Matches(other FileIdentity) bool {
	if f.Size != other.Size || f.ModTimeUnixNano != other.ModTimeUnixNano {
		return false
	}
	if f.HasNodeIdentity() != other.HasNodeIdentity() {
		return false
	}
	if f.HasNodeIdentity() {
		return f.DeviceID == other.DeviceID && f.Inode == other.Inode
	}
	return true
}

// HistoryPath описывает зарегистрированный внешний файл и его зафиксированную идентичность.
type HistoryPath struct {
	Path     string               `json:"path"`
	Kind     ExternalArtifactKind `json:"kind"`
	Identity FileIdentity         `json:"identity"`
}

// HistoryScope задаёт подтверждённый корень и принадлежащие записи пути очистки.
type HistoryScope struct {
	Root        string        `json:"root"`
	MediaRoot   string        `json:"media_root,omitempty"`
	Paths       []HistoryPath `json:"paths"`
	PrivateDirs []string      `json:"private_dirs,omitempty"`
	SharedPaths []string      `json:"shared_paths,omitempty"`
}

// HistoryPathState классифицирует результат проверки отдельного пути.
type HistoryPathState string

const (
	HistoryPathPresent      HistoryPathState = "present"
	HistoryPathAbsent       HistoryPathState = "absent"
	HistoryPathMismatch     HistoryPathState = "mismatch"
	HistoryPathOutsideRoot  HistoryPathState = "outside_root"
	HistoryPathAccessDenied HistoryPathState = "access_denied"
	HistoryPathShared       HistoryPathState = "shared"
)

// HistoryPathEvidence описывает наблюдаемое состояние одного пути.
type HistoryPathEvidence struct {
	Path     string               `json:"path"`
	Kind     ExternalArtifactKind `json:"kind"`
	State    HistoryPathState     `json:"state"`
	Identity FileIdentity         `json:"identity"`
	Detail   string               `json:"detail,omitempty"`
}

// HistoryPathEvidenceSet содержит проверку всей области.
type HistoryPathEvidenceSet struct {
	Root  string                `json:"root"`
	Items []HistoryPathEvidence `json:"items"`
}

// EnrichmentFact содержит публикуемый факт завершённого обогащения.
// Внешние файлы хранятся в реестре external_files; здесь фиксируются
// сводка, отчёт и зарегистрированные частные каталоги очистки.
type EnrichmentFact struct {
	ReportVersion int                `json:"report_version"`
	Revision      HistoryRevision    `json:"revision"`
	CompletedAt   time.Time          `json:"completed_at"`
	Category      string             `json:"category,omitempty"`
	Tag           string             `json:"tag,omitempty"`
	TagOutcome    RemuxTagOutcome    `json:"tag_outcome,omitempty"`
	Steps         []string           `json:"steps,omitempty"`
	SourcePath    string             `json:"source_path,omitempty"`
	TargetPath    string             `json:"target_path,omitempty"`
	MovieVersion  string             `json:"movie_version,omitempty"`
	Summary       HistorySummaryData `json:"summary"`
	Renames       []HistoryRename    `json:"renames,omitempty"`
	Files         []HistoryFactFile  `json:"files,omitempty"`
	Scopes        []HistoryScope     `json:"scopes,omitempty"`
}

// HistoryReportVersion — текущая версия формата выгружаемого отчёта.
const HistoryReportVersion = 1

// HistoryReportFile описывает материал в выгружаемом отчёте.
type HistoryReportFile struct {
	Kind       ExternalArtifactKind `json:"kind"`
	Path       string               `json:"path"`
	SourcePath string               `json:"source_path,omitempty"`
	Size       int64                `json:"size,omitempty"`
}

// HistoryReportSource описывает исходный компонент сборки.
type HistoryReportSource struct {
	Path string `json:"path"`
	Role string `json:"role,omitempty"`
}

// HistoryReport — отдельный JSON DTO версии 1 без учётных данных, секретов и плана.
type HistoryReport struct {
	Version     int                   `json:"version"`
	Key         HistoryKey            `json:"key"`
	TorrentHash string                `json:"torrent_hash,omitempty"`
	Title       string                `json:"title"`
	Subtitle    string                `json:"subtitle,omitempty"`
	Strategy    AnimeStrategy         `json:"strategy,omitempty"`
	CompletedAt time.Time             `json:"completed_at"`
	Category    string                `json:"category,omitempty"`
	Tag         string                `json:"tag,omitempty"`
	TagOutcome  RemuxTagOutcome       `json:"tag_outcome,omitempty"`
	Steps       []string              `json:"steps,omitempty"`
	Renames     []HistoryRename       `json:"renames,omitempty"`
	Files       []HistoryReportFile   `json:"files,omitempty"`
	Sources     []HistoryReportSource `json:"sources,omitempty"`
	SourcePath  string                `json:"source_path,omitempty"`
	TargetPath  string                `json:"target_path,omitempty"`
}

// Validate проверяет поддерживаемую версию отчёта.
func (r *HistoryReport) Validate() error {
	if r == nil {
		return ErrHistoryReportCorrupted
	}
	if r.Version != HistoryReportVersion {
		return fmt.Errorf("%w: version %d", ErrHistoryReportVersionUnsupported, r.Version)
	}
	return nil
}

// HistoryConfirmation описывает последствия действия и актуальную версию публикации.
type HistoryConfirmation struct {
	Key      HistoryKey      `json:"key"`
	Action   HistoryAction   `json:"action"`
	Revision HistoryRevision `json:"revision"`
	Summary  HistorySummary  `json:"summary"`
}

// CompletedEnrichment объединяет опубликованный факт с текущим реестром внешних файлов.
type CompletedEnrichment struct {
	Summary   HistorySummary
	Fact      EnrichmentFact
	Artifacts []ExternalArtifact
}

// RemuxFinalizationID идентифицирует подготовленную попытку финализации переупаковки.
type RemuxFinalizationID string

// Empty сообщает, что идентификатор отсутствует.
func (id RemuxFinalizationID) Empty() bool { return id == "" }

// RemuxTagOutcome описывает исход назначения служебного тега.
type RemuxTagOutcome string

const (
	RemuxTagAssigned    RemuxTagOutcome = "assigned"
	RemuxTagNotAssigned RemuxTagOutcome = "not_assigned"
	RemuxTagUnknown     RemuxTagOutcome = "unknown"
)

// Valid сообщает, что исход тега известен.
func (o RemuxTagOutcome) Valid() bool {
	switch o {
	case RemuxTagAssigned, RemuxTagNotAssigned, RemuxTagUnknown:
		return true
	default:
		return false
	}
}

// RemuxCompletion описывает подготовленный результат переупаковки до публикации.
type RemuxCompletion struct {
	ID               RemuxFinalizationID   `json:"id"`
	TorrentHash      string                `json:"torrent_hash"`
	Tag              string                `json:"tag,omitempty"`
	Fact             EnrichmentFact        `json:"fact"`
	SupersededScopes []HistoryScope        `json:"superseded_scopes,omitempty"`
	ReplaceHistory   *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// RemuxResetOutcome описывает типизированный исход сброса подготовленной стадии.
type RemuxResetOutcome string

const (
	RemuxResetCompleted RemuxResetOutcome = "reset"
	RemuxResetStale     RemuxResetOutcome = "stale"
	RemuxResetMissing   RemuxResetOutcome = "missing"
)

// RemuxResetResult возвращает исход сброса подготовленной стадии.
type RemuxResetResult struct {
	ID      RemuxFinalizationID `json:"id"`
	Outcome RemuxResetOutcome   `json:"outcome"`
}

// HistoryCleanupError объединяет проблемные пути и причину частичного сбоя очистки.
type HistoryCleanupError struct {
	ProblemPaths []string `json:"problem_paths,omitempty"`
	Err          error
}

// Error возвращает описание частичного сбоя очистки с проблемными путями.
func (e *HistoryCleanupError) Error() string {
	if len(e.ProblemPaths) == 0 {
		return fmt.Sprintf("history cleanup failed: %v", e.Err)
	}
	return fmt.Sprintf("history cleanup failed for %s: %v", strings.Join(e.ProblemPaths, ", "), e.Err)
}

// Unwrap возвращает исходную причину сбоя для errors.Is и errors.As.
func (e *HistoryCleanupError) Unwrap() error { return e.Err }

// HistoryTorrentView описывает наблюдаемое состояние загрузки qBittorrent для истории.
type HistoryTorrentView struct {
	Hash        string
	Name        string
	Category    string
	SavePath    string
	ContentPath string
	Tags        []string
	Present     bool
}

// Sentinel-ошибки истории. Объявлены в домене, чтобы Web UI мог их различать
// через errors.Is без импорта прикладного или инфраструктурного пакета.
var (
	ErrHistoryNotFound                 = errors.New("history entry not found")
	ErrHistoryInvalidRequest           = errors.New("invalid history request")
	ErrHistoryRevisionConflict         = errors.New("history revision conflict")
	ErrHistoryActionNotAllowed         = errors.New("history action not allowed")
	ErrHistoryReportCorrupted          = errors.New("history report corrupted")
	ErrHistoryReportVersionUnsupported = errors.New("history report version unsupported")
	ErrHistoryScopeConflict            = errors.New("history cleanup scope conflict")
	ErrHistoryScopeOutsideRoot         = errors.New("history cleanup path outside root")
	ErrHistoryTorrentUnavailable       = errors.New("qbittorrent unavailable")
	ErrHistoryTorrentAbsent            = errors.New("qbittorrent torrent absent")
	ErrHistoryTorrentRejected          = errors.New("qbittorrent rejected operation")
	ErrHistoryTorrentOutcomeUnknown    = errors.New("qbittorrent outcome unknown")
	ErrHistoryTagRemoveFailed          = errors.New("qbittorrent tag removal failed")
	ErrHistoryCleanupFailed            = errors.New("filesystem cleanup failed")
	ErrHistoryPublishFailed            = errors.New("history publication failed")
	ErrHistoryRemuxStageConflict       = errors.New("remux finalization stage conflict")
)

// BuildHistoryCleanupScopes группирует зарегистрированные внешние файлы по подтверждённым
// корням из факта. Артефакт, не покрытый областью факта, блокирует операцию:
// владение объектом не доказано.
func BuildHistoryCleanupScopes(agg *CompletedEnrichment) ([]HistoryScope, error) {
	scopes := make([]HistoryScope, 0, len(agg.Fact.Scopes))
	for i := range agg.Fact.Scopes {
		factScope := &agg.Fact.Scopes[i]
		if factScope.Root == "" {
			return nil, fmt.Errorf("%w: fact scope with empty root", ErrHistoryScopeConflict)
		}
		scope := HistoryScope{
			Root:        factScope.Root,
			MediaRoot:   factScope.MediaRoot,
			PrivateDirs: factScope.PrivateDirs,
			SharedPaths: factScope.SharedPaths,
		}
		scopes = append(scopes, scope)
	}

	var uncovered []string
	for i := range agg.Artifacts {
		artifact := &agg.Artifacts[i]
		if artifact.FilePath == "" {
			continue
		}
		idx, ok := scopeForPath(scopes, artifact.FilePath)
		if !ok {
			uncovered = append(uncovered, artifact.FilePath)
			continue
		}
		scope := &scopes[idx]
		scope.Paths = append(scope.Paths, HistoryPath{
			Path:     artifact.FilePath,
			Kind:     artifact.Kind,
			Identity: artifact.Identity,
		})
	}
	if len(uncovered) > 0 {
		return nil, fmt.Errorf("%w: artifacts outside confirmed scopes: %s",
			ErrHistoryScopeConflict, strings.Join(uncovered, ", "))
	}
	return scopes, nil
}

// BuildRemuxCleanupScope строит область очистки только результатов переупаковки:
// выборка включает remux-артефакты, а также созданные пост-действиями poster_file
// и nfo_file внутри подтверждённого корня медиатеки. Поддерживаются области с
// Root != MediaRoot; сохраняются частные каталоги внутри MediaRoot и общие пути,
// не смешивая пути из Root.
func BuildRemuxCleanupScope(agg *CompletedEnrichment) (*HistoryScope, error) {
	mediaRoot := ""
	for i := range agg.Fact.Scopes {
		if scope := &agg.Fact.Scopes[i]; scope.MediaRoot != "" {
			mediaRoot = scope.MediaRoot
			break
		}
	}
	if mediaRoot == "" {
		return nil, fmt.Errorf("%w: fact has no confirmed media root", ErrHistoryScopeConflict)
	}

	scope := HistoryScope{Root: mediaRoot, MediaRoot: mediaRoot}
	scope.PrivateDirs, scope.SharedPaths = collectMediaRootDirs(agg.Fact.Scopes, mediaRoot)

	var uncovered []string
	for i := range agg.Artifacts {
		artifact := &agg.Artifacts[i]
		isRemux := IsRemuxArtifact(artifact.Kind)
		isPostArtifact := artifact.Kind == ArtifactPosterFile || artifact.Kind == ArtifactNFOFile
		if !isRemux && !isPostArtifact {
			continue
		}
		if !withinRoot(mediaRoot, artifact.FilePath) {
			if isRemux {
				uncovered = append(uncovered, artifact.FilePath)
			}
			continue
		}
		scope.Paths = append(scope.Paths, HistoryPath{
			Path:     artifact.FilePath,
			Kind:     artifact.Kind,
			Identity: artifact.Identity,
		})
	}
	if len(scope.Paths) == 0 && len(uncovered) == 0 {
		return nil, fmt.Errorf("%w: no remux artifacts for %s", ErrHistoryScopeConflict, agg.Summary.Key)
	}
	if len(uncovered) > 0 {
		return nil, fmt.Errorf("%w: remux artifacts outside confirmed media root: %s",
			ErrHistoryScopeConflict, strings.Join(uncovered, ", "))
	}
	return &scope, nil
}

// collectMediaRootDirs собирает уникальные частные каталоги строго внутри mediaRoot
// и общие пути внутри (или равные) mediaRoot из matching-областей факта.
func collectMediaRootDirs(scopes []HistoryScope, mediaRoot string) (privateDirs, sharedPaths []string) {
	cleanMediaRoot := filepath.Clean(mediaRoot)
	seenPrivate := make(map[string]struct{})
	seenShared := make(map[string]struct{})
	for i := range scopes {
		fs := &scopes[i]
		if fs.MediaRoot == "" || filepath.Clean(fs.MediaRoot) != cleanMediaRoot {
			continue
		}
		privateDirs = appendFilteredUnique(privateDirs, seenPrivate, fs.PrivateDirs, func(p string) bool {
			return withinRoot(mediaRoot, p)
		})
		sharedPaths = appendFilteredUnique(sharedPaths, seenShared, fs.SharedPaths, func(p string) bool {
			return withinRoot(mediaRoot, p) || filepath.Clean(p) == cleanMediaRoot
		})
	}
	return privateDirs, sharedPaths
}

func appendFilteredUnique(dst []string, seen map[string]struct{}, items []string, keep func(string) bool) []string {
	for _, item := range items {
		if !keep(item) {
			continue
		}
		clean := filepath.Clean(item)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		dst = append(dst, item)
	}
	return dst
}

// scopeForPath находит область, чей подтверждённый корень содержит путь.
func scopeForPath(scopes []HistoryScope, path string) (int, bool) {
	best := -1
	bestLen := 0
	for i := range scopes {
		if withinRoot(scopes[i].Root, path) {
			if l := len(scopes[i].Root); l > bestLen {
				best = i
				bestLen = l
			}
		}
	}
	return best, best >= 0
}

// withinRoot сообщает, что путь находится строго внутри корня без выхода за его границы.
func withinRoot(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." || rel == parentDirSegment || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, parentDirSegment+string(filepath.Separator))
}
