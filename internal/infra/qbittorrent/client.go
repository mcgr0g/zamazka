package qbittorrent

import (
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
//
//	включая совместимость с qBittorrent 5.2+ (ответы 200/204 без тела и cookie QBT_SID_<port>)
func New(cfg *config.QBittorrentConfig, logger *slog.Logger) (qbtypes.Client, error) {
	switch cfg.ApiVersion {
	case "v2":
		return v3.New(cfg, logger)
	case "v3":
		return v3.New(cfg, logger)
	default:
		return nil, &qbtypes.AdapterError{Message: "unsupported API adapter"}
	}
}
