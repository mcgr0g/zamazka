package qbittorrent

import (
	"fmt"
	"log/slog"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	v3 "zamazka/internal/infra/qbittorrent/v3"
)

// New создаёт клиент для указанной версии API
// поддерживаемые версии:
// v2 - https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-4.1)
//
//	благодаря частичной обратной совместимости qBittorrent-5.0 с qBittorrent-4.1
//
// v3 - https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)
func New(cfg *config.QBittorrentConfig, logger *slog.Logger) (qbtypes.Client, error) {
	version := cfg.ApiVersion

	switch cfg.ApiVersion {
	case "v2":
		return v3.New(cfg, logger)
	case "v3":
		return v3.New(cfg, logger)
	default:
		return nil, fmt.Errorf("unsupported qBittorrent API version: %s", version)
	}
}
