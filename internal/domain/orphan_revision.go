package domain

import (
	"errors"
	"time"
)

// OrphanAction описывает подтверждённое действие очистки потеряшки.
type OrphanAction string

const (
	OrphanActionDeleteArtifacts   OrphanAction = "delete_artifacts"
	OrphanActionDeleteRemux       OrphanAction = "delete_remux"
	OrphanActionDeleteHistoryOnly OrphanAction = "delete_history_only"
)

// Valid сообщает, что действие очистки потеряшки известно.
func (a OrphanAction) Valid() bool {
	switch a {
	case OrphanActionDeleteArtifacts, OrphanActionDeleteRemux, OrphanActionDeleteHistoryOnly:
		return true
	default:
		return false
	}
}

// RevisionTarget содержит минимальную проекцию завершённой записи для сверки с qBittorrent.
type RevisionTarget struct {
	Key         HistoryKey
	TorrentHash string
	Orphaned    bool
}

// OrphanScanSummary фиксирует итог одного прохода проверки потеряшек.
type OrphanScanSummary struct {
	ScannedAt         time.Time
	CheckedCount      int
	MarkedOrphanCount int
	RestoredCount     int
}

// OrphanScanStatus описывает настройки расписания и результат последней проверки потеряшек.
type OrphanScanStatus struct {
	BackgroundEnabled bool
	IntervalMinutes   int
	HasLastScan       bool
	LastScan          OrphanScanSummary
	LastError         string
}

// OrphanFileEntry описывает фактическое состояние одного зарегистрированного файла приложения на диске.
type OrphanFileEntry struct {
	Path         string
	RelativePath string
	Kind         ExternalArtifactKind
	State        HistoryPathState
}

// OrphanItem объединяет метаданные потеряшки, классификацию действия и результат инвентаризации файлов.
type OrphanItem struct {
	Key                HistoryKey
	Revision           HistoryRevision
	ContentType        DownloadCategory
	Strategy           AnimeStrategy
	Title              string
	Subtitle           string
	CompletedAt        time.Time
	Action             OrphanAction
	IsRemuxWithContent bool
	BaseDir            string
	PresentFiles       []OrphanFileEntry
	AbsentCount        int
	InspectionWarning  string
}

// OrphanCleanupCommand содержит ключ, версию публикации и подтверждённое действие очистки потеряшки.
type OrphanCleanupCommand struct {
	Key      HistoryKey
	Revision HistoryRevision
	Action   OrphanAction
}

// OrphanCleanupOutcome накапливает фактический исход подтверждённой очистки потеряшки.
type OrphanCleanupOutcome struct {
	Key            HistoryKey    `json:"key"`
	Action         OrphanAction  `json:"action"`
	Steps          []HistoryStep `json:"steps,omitempty"`
	Warnings       []string      `json:"warnings,omitempty"`
	ProblemPaths   []string      `json:"problem_paths,omitempty"`
	HistoryRemoved bool          `json:"history_removed"`
}

// AddStep добавляет шаг к накопленному исходу очистки потеряшки.
func (o *OrphanCleanupOutcome) AddStep(step HistoryStep) {
	o.Steps = append(o.Steps, step)
}

// Sentinel-ошибки ревизии и очистки потеряшек. Объявлены в домене, чтобы Web UI и адаптеры
// различали причины через errors.Is без импорта прикладного пакета.
var (
	ErrOrphanNotFound          = errors.New("orphan entry not found")
	ErrOrphanNotOrphaned       = errors.New("entry is not orphaned")
	ErrOrphanInvalidRequest    = errors.New("invalid orphan request")
	ErrOrphanRevisionConflict  = errors.New("orphan revision conflict")
	ErrOrphanActionMismatch    = errors.New("orphan action mismatch")
	ErrOrphanScanQBUnavailable = errors.New("orphan scan qbittorrent unavailable")
	ErrOrphanScanQBAuthFailed  = errors.New("orphan scan qbittorrent authentication failed")
	ErrOrphanCleanupFailed     = errors.New("orphan cleanup failed")
)
