package domain

import "errors"

// Общие ошибки анализа загрузки. Объявлены в домене, чтобы их могли проверять через errors.Is
// все слои (прикладной сервис, веб-слой, адаптер qBittorrent) без взаимных импортов.
var (
	// ErrAnalysisQBittorrentUnavailable означает, что клиент qBittorrent недоступен или сессия недействительна.
	ErrAnalysisQBittorrentUnavailable = errors.New("qbittorrent unavailable")
	// ErrAnalysisQBittorrentRejected означает отказ сервера qBittorrent (HTTP 4xx/5xx) при чтении данных анализа.
	ErrAnalysisQBittorrentRejected = errors.New("qbittorrent rejected request")
	// ErrAnalysisDownloadNotFound означает, что загрузка с указанным хешем не найдена в qBittorrent.
	ErrAnalysisDownloadNotFound = errors.New("download not found")
	// ErrAnalysisEmptyPattern означает попытку ручного пересчёта с пустым паттерном имён файлов.
	ErrAnalysisEmptyPattern = errors.New("pattern is required")
	// ErrAnalysisMultipleMainVideos означает выбор более одного основного видеофайла.
	ErrAnalysisMultipleMainVideos = errors.New("multiple main video files selected")
	// ErrAnalysisTargetCategoryNotSet означает, что целевая категория аниме или её путь сохранения не заданы в qBittorrent.
	ErrAnalysisTargetCategoryNotSet = errors.New("target category save path not set")
)
