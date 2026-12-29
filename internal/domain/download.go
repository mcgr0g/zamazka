package domain

// DownloadSelection фиксирует выбор загрузки для передачи из списка в анализ.
type DownloadSelection struct {
	ContentType DownloadCategory
	Hash        string
}

// AnimeHistoryState содержит минимальный снимок состояния фоновой переупаковки аниме из истории.
type AnimeHistoryState struct {
	TorrentHash             string
	ProcessingStatus        AnimeProcessingStatus
	ProcessingError         string
	Applied                 bool
	HasPreparedFinalization bool
	RemuxCompletedEpisodes  int
	RemuxTotalEpisodes      int
}
