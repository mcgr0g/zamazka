package externallookup

import (
	"context"

	"zamazka/internal/domain"
)

// Provider определяет минимальный адаптер внешнего источника подбора названий.
type Provider interface {
	Search(ctx context.Context, req *domain.ExternalLookupProviderRequest) (*domain.ExternalLookupProviderResult, error)
	CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult
}

// TorrentLookupReader читает минимальные сведения о загрузке из qBittorrent для построения запроса.
type TorrentLookupReader interface {
	GetLookupInput(ctx context.Context, hash string) (domain.ExternalLookupTorrentInput, error)
}

// PostActionLookupReader читает состояние доступности записи истории и исходные пути файлов.
type PostActionLookupReader interface {
	GetLookupInput(ctx context.Context, key domain.HistoryKey) (domain.ExternalLookupPostActionInput, error)
}
