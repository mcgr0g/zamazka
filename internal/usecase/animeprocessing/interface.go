package animeprocessing

import (
	"context"
	"time"

	"zamazka/internal/domain"
)

// TorrentDownload описывает метаданные загрузки в qBittorrent для обработки аниме.
type TorrentDownload struct {
	Hash        string
	Name        string
	Category    string
	SavePath    string
	ContentPath string
	State       string
	AutoTMM     bool
	Tags        []string
}

// TorrentClient определяет минимальный потребительский интерфейс торрент-клиента для обработки аниме.
type TorrentClient interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
	EnsureTagAndAssign(ctx context.Context, hash, tag string) error
}

// HistoryStore определяет минимальный потребительский интерфейс хранилища истории обработки аниме.
type HistoryStore interface {
	GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error)
	SaveAnime(ctx context.Context, anime *domain.Anime) error
	SaveCompletedFlatRename(
		ctx context.Context,
		row *domain.Anime,
		fact *domain.EnrichmentFact,
		artifacts []domain.ExternalArtifact,
	) (domain.HistoryKey, error)
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
	ReplaceCompletedFlatRenameHash(
		ctx context.Context,
		target *domain.HistoryReplaceTarget,
		row *domain.Anime,
		fact *domain.EnrichmentFact,
		newArtifacts []domain.ExternalArtifact,
	) (domain.HistoryKey, []domain.HistoryScope, error)
	UpdateAnimeProcessingStatus(ctx context.Context, hash, status, errText string, applied bool) error
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
	UpsertRemuxEpisode(ctx context.Context, hash string, rec domain.AnimeCompletedEpisodeRecord) error
	DeleteRemuxEpisodes(ctx context.Context, hash string) error
	UpsertExternalArtifact(ctx context.Context, artifact domain.ExternalArtifact) error
	ReplaceExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string, artifacts []domain.ExternalArtifact) error
	ListExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error)
	ListAnimeTargetPathOwners(ctx context.Context, excludeHash string) (map[string]string, error)
	RecoverStaleAnimeProcessing(ctx context.Context) (int64, error)
	StageRemuxCompletion(ctx context.Context, completion *domain.RemuxCompletion) (domain.RemuxFinalizationID, error)
	PublishRemuxCompletion(ctx context.Context, id domain.RemuxFinalizationID, tag domain.RemuxTagOutcome) (domain.HistoryKey, error)
	ResetRemuxCompletion(ctx context.Context, id domain.RemuxFinalizationID) (domain.RemuxResetResult, error)
	GetRemuxFinalization(ctx context.Context, hash string) (*domain.RemuxCompletion, error)
	ListRemuxFinalizations(ctx context.Context) ([]domain.RemuxCompletion, error)
}

// RemuxStageCheckOutcome классифицирует результат проверки подготовленных артефактов переупаковки.
type RemuxStageCheckOutcome string

const (
	RemuxStageCheckOK                 RemuxStageCheckOutcome = "ok"
	RemuxStageCheckMissingOrCorrupted RemuxStageCheckOutcome = "missing_or_corrupted"
	RemuxStageCheckTransientError     RemuxStageCheckOutcome = "transient_error"
)

// RemuxStageChecker проверяет подготовленные артефакты переупаковки перед публикацией.
type RemuxStageChecker interface {
	CheckStagedArtifacts(ctx context.Context, completion *domain.RemuxCompletion) (RemuxStageCheckOutcome, string, error)
}

// ScopeCapturer фиксирует идентичность созданных приложением внешних файлов.
type ScopeCapturer interface {
	Capture(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error)
}

// ScopeCleaner безопасно удаляет подтверждённо принадлежащие загрузке замещённые внешние файлы и пустые частные каталоги.
type ScopeCleaner interface {
	Cleanup(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

// RemuxEpisodeInput задаёт параметры сборки одного эпизода через внешнюю утилиту переупаковки.
type RemuxEpisodeInput struct {
	SourceDir  string
	TargetDir  string
	TargetName string
	VideoPath  string
	Tracks     []domain.AnimeEpisodeTrackPlan
	FontPaths  []string
	TempSubDir string
}

// RemuxEpisodeOutput возвращает путь и размер собранного итогового MKV-файла.
type RemuxEpisodeOutput struct {
	FinalPath string
	FileSize  int64
}

// RemuxRunner определяет потребительский интерфейс запуска сборки MKV-файлов.
type RemuxRunner interface {
	CheckAvailable() error
	RemuxEpisode(ctx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error)
}

// RemuxArtifactChecker определяет read-only интерфейс проверки доступности каталога и целостности MKV-файла.
type RemuxArtifactChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

// DiskSpaceChecker определяет интерфейс проверки свободного места и индексных дескрипторов.
type DiskSpaceChecker interface {
	CheckTargetSpace(ctx context.Context, targetDir string, requiredBytes, requiredInodes uint64) error
}

// MutationGuard задаёт потребительский интерфейс взаимного исключения мутаций одной загрузки внутри процесса.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (release func(), err error)
}

// Options задаёт настройки прикладного сервиса обработки аниме.
type Options struct {
	PendingCategory     string
	EnrichedCategory    string
	DefaultStrategy     domain.AnimeStrategy
	RemuxTag            string
	SyncMutationTimeout time.Duration
	MaxConcurrentRemux  int
}
