package types

import (
	"context"
)

// Client — интерфейс для работы с qBittorrent API
type Client interface {
	Login(ctx context.Context) error
	GetDownloads(ctx context.Context, category string) ([]Download, error)
	GetDownloadsByHashes(ctx context.Context, hashes []string) ([]Download, error)
	GetFiles(ctx context.Context, hash string) ([]File, error)
	GetProperties(ctx context.Context, hash string) (*Properties, error)
	GetCategories(ctx context.Context) (map[string]Category, error)
	Delete(ctx context.Context, hash string, deleteFiles bool) error
	RenameFile(ctx context.Context, hash, oldPath, newPath string) error
	SetCategory(ctx context.Context, hash, category string) error
	CreateTags(ctx context.Context, tags []string) error
	AddTags(ctx context.Context, hash string, tags []string) error
	RemoveTags(ctx context.Context, hash string, tags []string) error
}
