package domain

// DownloadCategory определяет строго типизированный бизнес-тип раздачи.
// Использован строковый тип (вместо int/iota) для упрощения логирования и сериализации.
type DownloadCategory string

const (
	CategorySerial DownloadCategory = "serial"
	CategoryKino   DownloadCategory = "kino"
	CategoryAnime  DownloadCategory = "anime"
)

// String возвращает строковое значение константы (удовлетворяет стандартным интерфейсам Go)
func (c DownloadCategory) String() string {
	return string(c)
}

// QBitCategory определяет тип для технических категорий qBittorrent (имена полок).
type QBitCategory string

// Фиксируем структуру констант по умолчанию для конвейера Zamazka.
// Эти константы отражают эталонную структуру категорий qBittorrent "из коробки".
const (
	// Категории стадии ожидания (Pending)
	QBitSeriesPending QBitCategory = "series-pending"
	QBitMoviePending  QBitCategory = "movie-pending"
	QBitAnimePending  QBitCategory = "ani-raw"

	// Категории стадии готовности/обогащения (Enriched)
	QBitSeriesEnriched QBitCategory = "series-enriched"
	QBitMovieEnriched  QBitCategory = "movie-enriched"
	QBitAnimeEnriched  QBitCategory = "ani-ready"
)

// String возвращает строковое значение технической категории для qBit API.
func (q QBitCategory) String() string {
	return string(q)
}
