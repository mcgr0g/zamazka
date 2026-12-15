package processor

import (
	"context"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

// MediaRepository описывает контракты к SQLite
type MediaRepository interface {
	// --- Сериалы ---
	GetSerialByHash(ctx context.Context, hash string) (*domain.Serial, error)
	FindSerialByPath(ctx context.Context, savePath string) (*domain.Serial, error)
	SaveSerial(ctx context.Context, serial *domain.Serial) error

	// --- Фильмы ---
	GetKinoByHash(ctx context.Context, hash string) (*domain.Kino, error)
	FindKinoByPath(ctx context.Context, savePath string) (*domain.Kino, error)
	SaveKino(ctx context.Context, kino *domain.Kino) error

	// --- Аниме ---
	GetAnimeByHash(ctx context.Context, hash string) (*domain.Anime, error)
	FindAnimeByPath(ctx context.Context, savePath string) (*domain.Anime, error)
	SaveAnime(ctx context.Context, anime *domain.Anime) error
	UpdateAnimeStatus(ctx context.Context, id string, status string) error
}

// RemuxRunner описывает контракт для mkvmerge
type RemuxRunner interface {
	Execute(ctx context.Context, task *domain.AnimeTask) error
}

// QBitClient расширяется методами мутации состояния торрентов для фазы Processing
type QBitClient interface {
	qbtypes.Client // Наследуем базовые Login, GetFiles, GetDownloads

	// RenameFile отправляет команду в qBit на переименование конкретного файла внутри раздачи
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error

	// SetCategory переводит торрент в чистую категорию после успешного обогащения
	SetCategory(ctx context.Context, hash, category string) error
}
