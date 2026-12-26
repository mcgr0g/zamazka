package revision

import (
	"context"

	"zamazka/internal/domain"
)

// Repository — потребительский интерфейс хранилища для ревизии и очистки потеряшек.
type Repository interface {
	ListCompletedForRevision(ctx context.Context) ([]domain.RevisionTarget, error)
	ApplyOrphanStatusDiff(ctx context.Context, markOrphan, restoreActive []domain.HistoryKey) error
	ListOrphanedCompleted(ctx context.Context) ([]domain.CompletedEnrichment, error)
	GetOrphanedCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error)
	RemoveCompleted(ctx context.Context, key domain.HistoryKey, revision domain.HistoryRevision) error
}

// TorrentLister — потребительский интерфейс получения полного множества активных хешей загрузок.
type TorrentLister interface {
	ListAllTorrentHashes(ctx context.Context) (map[string]struct{}, error)
}

// DiskInspectorCleaner — потребительский интерфейс проверки и очистки зарегистрированных файлов на диске.
type DiskInspectorCleaner interface {
	Capture(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error)
	InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error
	CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

// MutationGuard — потребительский интерфейс взаимного исключения мутаций одной загрузки внутри процесса.
type MutationGuard interface {
	Lock(ctx context.Context, torrentHash string) (func(), error)
}
