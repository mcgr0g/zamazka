package movieanalysis

import "errors"

var (
	// ErrQBittorrentUnavailable означает, что клиент qBittorrent недоступен или сессия недействительна.
	ErrQBittorrentUnavailable = errors.New("qbittorrent unavailable")
	// ErrDownloadNotFound означает, что загрузка с указанным хешем не найдена в qBittorrent.
	ErrDownloadNotFound = errors.New("download not found")
	// ErrEmptyPattern означает попытку ручного пересчёта с пустым паттерном имён файлов.
	ErrEmptyPattern = errors.New("pattern is required")
	// ErrMultipleMainVideos означает выбор более одного основного видеофайла.
	ErrMultipleMainVideos = errors.New("multiple main video files selected")
)
