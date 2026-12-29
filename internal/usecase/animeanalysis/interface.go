package animeanalysis

import (
	"context"

	"zamazka/internal/domain"
)

// TorrentDownload описывает метаданные раздачи, необходимые для анализа сложного аниме.
type TorrentDownload struct {
	Hash     string
	Name     string
	Category string
	Size     int64
	Progress float64
	State    string
}

// TorrentFile описывает один файл раздачи с относительным путём и размером.
type TorrentFile struct {
	Name string
	Size int64
}

// TorrentReader задаёт минимальный read-only интерфейс чтения раздачи, её файлов и путей категорий из торрент-клиента.
type TorrentReader interface {
	GetDownload(ctx context.Context, hash string) (TorrentDownload, error)
	GetFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	GetCategorySavePath(ctx context.Context, category string) (string, error)
}

// RemuxHistoryReader задаёт read-only чтение контрольной точки сбойной или незавершённой переупаковки.
type RemuxHistoryReader interface {
	GetIncompleteRemux(ctx context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error)
	GetRemuxFinalization(ctx context.Context, hash string) (*domain.RemuxCompletion, error)
	ListExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error)
}

// RemuxArtifactChecker задаёт read-only проверку доступности целевого каталога и целостности готового MKV-файла на диске.
type RemuxArtifactChecker interface {
	CheckDir(ctx context.Context, path string) error
	CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
}

// Options задаёт параметры прикладного сервиса анализа аниме.
type Options struct {
	DefaultStrategy  domain.AnimeStrategy
	EnrichedCategory string
}
