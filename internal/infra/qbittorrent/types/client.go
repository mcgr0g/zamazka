package types

import (
	"context"
)

// Client — интерфейс для работы с qBittorrent API
type Client interface {
	Login(ctx context.Context) error
	GetDownloads(ctx context.Context, category string) ([]Download, error)
	GetFiles(ctx context.Context, hash string) ([]File, error)
	GetProperties(ctx context.Context, hash string) (*Properties, error)
	Delete(ctx context.Context, hash string, deleteFiles bool) error
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
}
