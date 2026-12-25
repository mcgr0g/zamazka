package downloads

import "errors"

var (
	// ErrQBittorrentUnavailable означает недоступность клиента qBittorrent (не подключён, сеть, TLS, таймаут).
	ErrQBittorrentUnavailable = errors.New("qbittorrent unavailable")

	// ErrQBittorrentAuth означает отказ авторизации или истёкшую сессию qBittorrent.
	ErrQBittorrentAuth = errors.New("qbittorrent authentication required")

	// ErrCategoryNotConfigured означает, что для выбранного типа контента не задана категория анализа.
	ErrCategoryNotConfigured = errors.New("download category is not configured")

	// ErrInvalidContentType означает неизвестный тип контента.
	ErrInvalidContentType = errors.New("invalid content type")

	// ErrDownloadNotFound означает, что загрузка не найдена в списке необработанных выбранного типа.
	ErrDownloadNotFound = errors.New("download not found")

	// ErrAnimeProcessingActive означает, что для аниме-загрузки сейчас выполняется фоновая переупаковка.
	ErrAnimeProcessingActive = errors.New("anime processing is active")

	// ErrDeleteFailed означает ошибку API qBittorrent при удалении загрузки.
	ErrDeleteFailed = errors.New("failed to delete download")

	// ErrExternalCleanupBlocked означает, что предварительная проверка внешних артефактов
	// выявила отказ доступа, символическую ссылку или выход за корень до удаления торрента.
	ErrExternalCleanupBlocked = errors.New("external artifact cleanup blocked")

	// ErrExternalCleanupFailed означает сбой удаления внешних артефактов на диске
	// до удаления торрента в qBittorrent; торрент и записи учёта сохранены для повторной попытки.
	ErrExternalCleanupFailed = errors.New("external artifact cleanup failed")
)
