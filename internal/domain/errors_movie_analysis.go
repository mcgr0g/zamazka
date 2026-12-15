package domain

import "errors"

// Ошибки анализа фильма. Объявлены в домене, чтобы их могли проверять через errors.Is
// все слои (прикладной сервис, веб-слой, адаптер qBittorrent) без взаимных импортов.
var (
	// ErrMovieQBittorrentUnavailable означает, что клиент qBittorrent недоступен или сессия недействительна.
	ErrMovieQBittorrentUnavailable = errors.New("qbittorrent unavailable")
	// ErrMovieDownloadNotFound означает, что загрузка с указанным хешем не найдена в qBittorrent.
	ErrMovieDownloadNotFound = errors.New("download not found")
	// ErrMovieEmptyPattern означает попытку ручного пересчёта с пустым паттерном имён файлов.
	ErrMovieEmptyPattern = errors.New("pattern is required")
	// ErrMovieMultipleMainVideos означает выбор более одного основного видеофайла.
	ErrMovieMultipleMainVideos = errors.New("multiple main video files selected")
)
