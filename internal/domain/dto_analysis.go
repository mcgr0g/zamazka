package domain

// SerialAnalysisResult описывает структуру данных для формы fix_serial.jet
type SerialAnalysisResult struct {
	TorrentHash string `json:"torrent_hash"`
	Title       string `json:"title"`
	Season      string `json:"season"`
	Episode     string `json:"episode"`
}

// KinoAnalysisResult описывает структуру данных для формы fix_kino.jet
type KinoAnalysisResult struct {
	TorrentHash string `json:"torrent_hash"`
	Title       string `json:"title"`
	Year        string `json:"year"`
	Version     string `json:"version"`
}

// AnimeAnalysisResult описывает структуру данных для формы fix_anime.jet
type AnimeAnalysisResult struct {
	TorrentHash string `json:"torrent_hash"`
	Title       string `json:"title"`
	Season      string `json:"season"`
}
