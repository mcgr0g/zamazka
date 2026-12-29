package qbadapter

import (
	"context"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

// CategoryPathsAdapter читает пути сохранения категорий qBittorrent для экрана «Обзор».
type CategoryPathsAdapter struct {
	client qbtypes.Client
}

// NewCategoryPaths создаёт адаптер чтения путей сохранения категорий qBittorrent.
func NewCategoryPaths(client qbtypes.Client) *CategoryPathsAdapter {
	if client == nil {
		return nil
	}
	return &CategoryPathsAdapter{client: client}
}

func (a *CategoryPathsAdapter) GetCategorySavePaths(ctx context.Context) (map[string]string, error) {
	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(categories))
	for name, cat := range categories {
		out[name] = cat.SavePath
	}
	return out, nil
}
