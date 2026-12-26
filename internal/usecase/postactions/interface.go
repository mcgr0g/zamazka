package postactions

import (
	"context"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// Repository определяет минимальный потребительский интерфейс чтения и транзакционного обновления истории.
type Repository interface {
	GetCompletedForPostActions(ctx context.Context, key domain.HistoryKey) (*domain.PostActionRecord, error)
	UpdateCompletedPostActions(ctx context.Context, update *domain.PostActionDBUpdate) error
	ListForeignExternalPaths(ctx context.Context, excludeHash, root string) (map[string]string, error)
}

// TorrentOperations определяет операции проверки и переименования файлов загрузки в qBittorrent.
type TorrentOperations interface {
	InspectWithFiles(ctx context.Context, hash string) (domain.PostActionTorrentView, error)
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
}

// PosterFetcher загружает и проверяет байты изображения постера по ссылке.
type PosterFetcher interface {
	FetchPoster(ctx context.Context, rawURL string) (*domain.DownloadedPoster, error)
}

// FileOperations определяет безопасные локальные операции над файлами и каталогами.
type FileOperations interface {
	CheckFilesExist(ctx context.Context, root string, paths []string) (missing []string, err error)
	PathExists(ctx context.Context, root, targetPath string) (exists bool, err error)
	WriteFileAtomic(ctx context.Context, root, targetPath string, content []byte) (domain.FileIdentity, error)
	WriteEpisodeNFO(ctx context.Context, root, targetPath string, nfo *domain.EpisodeNFO) (domain.FileIdentity, error)
	RemoveFile(ctx context.Context, root, targetPath string) (alreadyAbsent bool, err error)
	RenameFiles(ctx context.Context, root string, moves []domain.PostActionFileMove) (results []domain.PostActionMovedFile, err error)
	RemoveEmptyDirs(ctx context.Context, root string, dirs []string) []domain.PostActionDirCleanupResult
}

// MutationGuard координирует взаимное исключение мутаций по хешу загрузки.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (func(), error)
}

// MovieParser разбирает исходные имена видеофайлов фильма по заданному паттерну.
type MovieParser interface {
	ParseMovieWithPattern(videoFiles []string, pattern string) mediaparse.MovieParseOutcome
}

// SeriesParser разбирает исходные имена видеофайлов сериала по заданному паттерну.
type SeriesParser interface {
	ParseSeriesWithPattern(videoFiles []string, pattern string) mediaparse.SeriesParseOutcome
}

// AnimeParser разбирает исходные имена файлов аниме по заданному паттерну.
type AnimeParser interface {
	ParseAnimeWithPattern(classified mediaparse.AnimeClassification, torrentName, pattern string) mediaparse.AnimeParseOutcome
}
