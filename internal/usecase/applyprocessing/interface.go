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
	GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error)
	GetRemuxFinalization(ctx context.Context, hash string) (*domain.RemuxCompletion, error)
}

// AnimeProcessor определяет минимальный потребительский интерфейс делегирования сценариев обработки аниме.
type AnimeProcessor interface {
	ProcessAnime(ctx context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error)
	RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error)
}

// MutationGuard задаёт потребительский интерфейс взаимного исключения мутаций одной загрузки внутри процесса.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (release func(), err error)
}

// Options задаёт настройки категорий и ожидания переноса файлов при применении.
type Options struct {
	MoviePendingCategory   string
	MovieEnrichedCategory  string
	SeriesPendingCategory  string
	SeriesEnrichedCategory string
	MoveWaitTimeout        time.Duration
	MovePollInterval       time.Duration
}
