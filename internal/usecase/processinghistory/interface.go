package processinghistory

import (
	"context"

	"zamazka/internal/domain"
)

// Repository — потребительский интерфейс хранилища завершённых обогащений.
type Repository interface {
	ListCompleted(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error)
	GetCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error)
	RemoveCompleted(ctx context.Context, key domain.HistoryKey, revision domain.HistoryRevision) error
}

// TorrentOperations — потребительский интерфейс операций истории над qBittorrent.
type TorrentOperations interface {
	Inspect(ctx context.Context, hash string) (domain.HistoryTorrentView, error)
	DeleteWithFiles(ctx context.Context, hash string) error
	RemoveTag(ctx context.Context, hash, tag string) error
}

// CleanupOperations — потребительский интерфейс проверки области и очистки зарегистрированных файлов.
// Используется явное подтверждённое удаление без строгой сверки FileIdentity,
// с сохранением защиты от отказа доступа, символических ссылок, общих путей и выхода за корень.
type CleanupOperations interface {
	InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error
	CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

// MutationGuard — потребительский интерфейс взаимного исключения мутаций одной загрузки внутри процесса.
// Блокировка действует только на время операции изменения.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (release func(), err error)
}
