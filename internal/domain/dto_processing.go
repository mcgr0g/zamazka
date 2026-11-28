package domain

// ApplyFixesRequest — DTO формы, прилетающей из Web UI при подтверждении обогащения.
type ApplyFixesRequest struct {
	TorrentHash   string           `json:"torrent_hash"`
	Category      DownloadCategory `json:"category"`
	Title         string           `json:"title"`
	Season        string           `json:"season"` // Используется как строка для подстановки в маску SXX
	DryRun        bool             `json:"dry_run"`
	Mode          ProcessMode      `json:"mode"`
	CustomPattern string           `json:"custom_pattern"`           // Финальная маска файла (утвержденная авто или ручная)
	AnimeStrategy AnimeStrategy    `json:"anime_strategy,omitempty"` // Наше новое доменное перечисление
	TargetPath    string           `json:"target_path,omitempty"`
}

// RenameProposal — единый доменный план к действию, используемый для Dry-Run и сохранения в БД.
type RenameProposal struct {
	TorrentHash       string       `json:"torrent_hash"`
	DryRun            bool         `json:"dry_run"`
	BusinessType      string       `json:"business_type"`
	FromCategory      string       `json:"from_category"`
	ToCategory        string       `json:"to_category"`
	Proposals         []FileChange `json:"proposals"`
	ProcessedEpisodes []string     `json:"processed_episodes,omitempty"` // Для сериалов/аниме
}

// FileChange описывает мутацию конкретного файла.
type FileChange struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}
