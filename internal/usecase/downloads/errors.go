package downloads

import "errors"

var (
	// ErrQBittorrentUnavailable означает недоступность клиента qBittorrent (не подключён, сеть, TLS, таймаут).
	ErrQBittorrentUnavailable = errors.New("qbittorrent unavailable")

	// ErrQBittorrentAuth означает отказ авторизации или истёкшую сессию qBittorrent.
	ErrQBittorrentAuth = errors.New("qbittorrent authentication required")

	// ErrQBittorrentRejected означает отказ сервера qBittorrent (HTTP 4xx/5xx) без потери связи.
	ErrQBittorrentRejected = errors.New("qbittorrent rejected request")

	// ErrCategoryNotConfigured означает, что для выбранного типа контента не задана категория анализа.
	ErrCategoryNotConfigured = errors.New("download category is not configured")

	// ErrInvalidContentType означает неизвестный тип контента.
	ErrInvalidContentType = errors.New("invalid content type")

	// ErrDownloadNotFound означает, что загрузка не найдена в списке необработанных выбранного типа.
	ErrDownloadNotFound = errors.New("download not found")

	// ErrDeleteCompletedForbidden означает, что загрузка уже находится в завершённой истории
	// и не может быть удалена через список необработанных загрузок.
	ErrDeleteCompletedForbidden = errors.New("cannot delete download that is in completed history")

	// ErrAnimeProcessingActive означает, что для аниме-загрузки сейчас выполняется фоновая переупаковка.
	ErrAnimeProcessingActive = errors.New("anime processing is active")

	// ErrDeleteFailed означает ошибку API qBittorrent при удалении загрузки.
	ErrDeleteFailed = errors.New("failed to delete download")

	// ErrDeleteOutcomeUnknown означает таймаут при удалении загрузки: сервер мог уже удалить торрент и файлы.
	ErrDeleteOutcomeUnknown = errors.New("delete outcome unknown due to timeout")

	// ErrHistoryCleanupFailed означает, что торрент в qBittorrent уже удалён, но очистка записи попытки в БД завершилась ошибкой.
	ErrHistoryCleanupFailed = errors.New("failed to clean pending history after torrent delete")

	// ErrExternalCleanupBlocked означает, что предварительная проверка внешних артефактов
	// выявила отказ доступа, символическую ссылку или выход за корень до удаления торрента.
	ErrExternalCleanupBlocked = errors.New("external artifact cleanup blocked")

	// ErrExternalCleanupFailed означает сбой удаления внешних артефактов на диске
	// до удаления торрента в qBittorrent; торрент и записи учёта сохранены для повторной попытки.
	ErrExternalCleanupFailed = errors.New("external artifact cleanup failed")
)
