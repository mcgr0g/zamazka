package domain

import "errors"

// Sentinel-ошибки обработки сложных аниме. Объявлены в домене, чтобы веб-слой мог
// транслировать их через errors.Is без импорта прикладного и инфраструктурных пакетов.
var (
	// ErrAnimeProcQBittorrentUnavailable означает, что клиент qBittorrent недоступен или сессия недействительна.
	ErrAnimeProcQBittorrentUnavailable = errors.New("qbittorrent unavailable")
	// ErrAnimeProcDownloadNotFound означает, что исходная загрузка с указанным хешем не найдена в qBittorrent.
	ErrAnimeProcDownloadNotFound = errors.New("download not found")
	// ErrAnimeProcAlreadyActive означает, что фоновая переупаковка для этого торрента уже выполняется.
	ErrAnimeProcAlreadyActive = errors.New("anime processing already active")
	// ErrAnimeProcSourcePathMissing означает отсутствие исходного каталога загрузки в qBittorrent.
	ErrAnimeProcSourcePathMissing = errors.New("download source path missing")
	// ErrAnimeProcTargetCategoryNotSet означает, что путь сохранения целевой категории не задан в qBittorrent.
	ErrAnimeProcTargetCategoryNotSet = errors.New("target category save path not set")
	// ErrAnimeProcTargetOverlapsSource означает совпадение или взаимную вложенность исходного и целевого каталогов.
	ErrAnimeProcTargetOverlapsSource = errors.New("target directory overlaps source directory")
	// ErrAnimeProcTargetPathConflict означает конфликт целевого пути с другой загрузкой или существующим файлом на диске.
	ErrAnimeProcTargetPathConflict = errors.New("target path conflicts with existing or active artifact")
	// ErrAnimeProcMKVMergeUnavailable означает, что внешняя утилита mkvmerge недоступна для запуска.
	ErrAnimeProcMKVMergeUnavailable = errors.New("mkvmerge unavailable")
	// ErrAnimeProcInsufficientDiskSpace означает нехватку свободного места на томе целевого каталога.
	ErrAnimeProcInsufficientDiskSpace = errors.New("insufficient disk space")
	// ErrAnimeProcInsufficientInodes означает нехватку свободных индексных дескрипторов на томе целевого каталога.
	ErrAnimeProcInsufficientInodes = errors.New("insufficient inodes")
	// ErrAnimeProcNoRetryPlan означает отсутствие сохранённого плана обогащения для повторной попытки переупаковки.
	ErrAnimeProcNoRetryPlan = errors.New("retry enrichment plan not found")
	// ErrAnimeProcInvalidStrategy означает передачу неизвестной или неподдерживаемой стратегии обработки.
	ErrAnimeProcInvalidStrategy = errors.New("invalid anime processing strategy")
)
