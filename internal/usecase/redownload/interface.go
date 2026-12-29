package redownload

import (
	"context"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// TorrentDownload описывает метаданные загрузки qBittorrent для оценки и планирования перезагрузки.
type TorrentDownload struct {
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
	AutoTMM     bool
	Tags        []string
}

// Categories задаёт пары категорий ожидания и целевых категорий для всех типов контента.
type Categories struct {
	SeriesPending  string
	SeriesEnriched string
	MoviePending   string
	MovieEnriched  string
	AnimePending   string
	AnimeEnriched  string
}

// Options задаёт параметры прикладного сервиса и планировщика перезагрузок.
type Options struct {
	Strategy        domain.RedownloadStrategy
	ScanIntervalMin int
	FilesCacheTTL   time.Duration
	Categories      Categories
	RemuxTag        string
	ParserVersion   string
	ConfigVersion   string
}

// Parsers объединяет переиспользуемые парсеры имён файлов для фильмов, сериалов и аниме.
type Parsers struct {
	Movie  *mediaparse.MovieParser
	Series *mediaparse.SeriesParser
	Anime  *mediaparse.AnimeParser
}

// TorrentReader определяет минимальный потребительский интерфейс чтения qBittorrent.
type TorrentReader interface {
	GetAllDownloads(ctx context.Context) ([]TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]domain.InputSnapshotFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
}

// HistoryStore определяет минимальный потребительский интерфейс чтения истории для перезагрузок.
type HistoryStore interface {
	ListCompletedForRedownload(ctx context.Context, contentType domain.DownloadCategory) ([]domain.RedownloadHistoryCandidate, error)
	ListCompletedHashes(ctx context.Context) (map[string]struct{}, error)
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
}

// PlanApplier делегирует исполнение плана (включая DryRun) штатному сервису применения.
type PlanApplier interface {
	ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
}

// MKVChecker выполняет read-only проверку каталога и целостности готового MKV-файла.
type MKVChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}
