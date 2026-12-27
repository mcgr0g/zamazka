package types

// Download представляет одну загрузку (торрент) в qBittorrent
type Download struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	Category    string  `json:"category"`
	SavePath    string  `json:"save_path"`
	ContentPath string  `json:"content_path"`
	Size        int64   `json:"size"`
	NumFiles    int     `json:"num_files"`
	AddedOn     int64   `json:"added_on"`
	State       string  `json:"state"`
	Progress    float64 `json:"progress"`
	AutoTMM     bool    `json:"auto_tmm"`
	Tags        string  `json:"tags"`
}

// Category представляет настроенную категорию загрузок в qBittorrent.
type Category struct {
	Name     string `json:"name"`
	SavePath string `json:"savePath"`
}

// File представляет файл внутри загрузки
type File struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Properties содержит дополнительные свойства загрузки
type Properties struct {
	SavePath     string `json:"save_path"`
	CreationDate int64  `json:"creation_date"`
	PieceSize    int64  `json:"piece_size"`
	Comment      string `json:"comment"`
}
