package applyprocessing

import (
	"context"
	"time"

	"zamazka/internal/domain"
)

// TorrentDownload описывает метаданные загрузки в qBittorrent, необходимые для проверки снимка и применения плана.
type TorrentDownload struct {
	Hash        string
	Name        string
	Category    string
	SavePath    string
	ContentPath string
	State       string
	AutoTMM     bool
}

// TorrentFile описывает файл загрузки в qBittorrent с относительным путём и размером.
type TorrentFile struct {
	Name string
	Size int64
}

// TorrentClient определяет минимальный потребительский интерфейс клиента qBittorrent для сервиса применения.
type TorrentClient interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
}

// HistoryStore определяет минимальный потребительский интерфейс хранилища истории обогащений.
type HistoryStore interface {
	SaveCompletedKino(ctx context.Context, row *domain.Kino, fact *domain.EnrichmentFact) (domain.HistoryKey, error)
	SaveCompletedSerial(ctx context.Context, row *domain.Serial, fact *domain.EnrichmentFact) (domain.HistoryKey, error)
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
	ReplaceCompletedKinoHash(
		ctx context.Context,
		target *domain.HistoryReplaceTarget,
		row *domain.Kino,
		fact *domain.EnrichmentFact,
	) (domain.HistoryKey, []domain.HistoryScope, error)
	ReplaceCompletedSerialHash(
		ctx context.Context,
		target *domain.HistoryReplaceTarget,
		row *domain.Serial,
		fact *domain.EnrichmentFact,
	) (domain.HistoryKey, []domain.HistoryScope, error)
}

// ScopeCleaner безопасно удаляет устаревшие собственные внешние файлы и пустые частные каталоги.
type ScopeCleaner interface {
	Cleanup(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

// AnimeProcessor определяет минимальный потребительский интерфейс делегирования сценариев обработки аниме
// с выполнением проверок снимка и плана внутри блокировки мутаций загрузки.
type AnimeProcessor interface {
	ProcessAnimeWithVerifier(
		ctx context.Context,
		req domain.AnimeProcessRequest,
		verify func(ctx context.Context) error,
	) (domain.AnimeProcessResult, error)
	RetryAnimeRemuxWithVerifier(
		ctx context.Context,
		hash string,
		verifyPlan func(ctx context.Context, anime *domain.Anime) error,
	) (domain.AnimeProcessResult, error)
}

// MutationGuard задаёт потребительский интерфейс взаимного исключения мутаций одной загрузки внутри процесса.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (release func(), err error)
}

// Options задаёт настройки категорий, ожидания переноса файлов и таймаута мутации при применении.
type Options struct {
	MoviePendingCategory   string
	MovieEnrichedCategory  string
	SeriesPendingCategory  string
	SeriesEnrichedCategory string
	MoveWaitTimeout        time.Duration
	MovePollInterval       time.Duration
	MutationTimeout        time.Duration
}
