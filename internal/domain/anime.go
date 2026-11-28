package domain

// AnimeStrategy определяет стратегию финальной сборки аниме-релиза.
type AnimeStrategy string

const (
	StrategyRemux      AnimeStrategy = "remux"
	StrategyFlatRename AnimeStrategy = "flat_rename"
)

func (s AnimeStrategy) String() string {
	return string(s)
}

// AnimeProcessingStatus определяет стадию фоновой обработки ремукса на NAS
type AnimeProcessingStatus string

const (
	StatusPending    AnimeProcessingStatus = "pending"
	StatusProcessing AnimeProcessingStatus = "processing"
	StatusCompleted  AnimeProcessingStatus = "completed"
	StatusFailed     AnimeProcessingStatus = "failed"
)

// AnimeTask представляет собой полную "карту сборки" или план обработки
// для конкретной аниме-раздачи (торрента).
type AnimeTask struct {
	TorrentHash string         // Хэш исходного торрента
	Title       string         // Название сериала ("One Punch Man")
	Season      int            // Номер сезона
	Strategy    string         // Выбранная стратегия: "remux" или "flat_rename"
	SavePath    string         // Каталог, куда qBit скачал раздачу
	TargetPath  string         // Каталог готовой чистой медиатеки (для стратегии remux)
	Episodes    []AnimeEpisode // Список сформированных планов для каждого эпизода
}

// AnimeEpisode описывает из каких исходных компонентов (пазлов) собирается
// одна конкретная серия аниме, и как должен называться результирующий файл.
type AnimeEpisode struct {
	EpisodeStr    string   // Исходная переменная частица, например "01" или "01 creditless OP ver"
	EpisodeNum    int      // Нормализованный номер серии (вытащенный регуляркой-маркером), например 1
	IsSpecial     bool     // Флаг технического видео / спешла (например, creditless OP)
	TargetName    string   // Финальное имя по стандартам Jellyfin (например, "One Punch Man - S02E01")
	VideoPath     string   // Относительный или полный исходный путь к видеофайлу .mkv/.mp4
	AudioPaths    []string // Исходные пути к выбранным внешним аудиодорожкам .mka
	SubtitlePaths []string // Исходные пути к выбранным файлам субтитров .ass/.srt
}

// AnimeRenameProposal используется исключительно для генерации красивого,
// плоского JSON-лога на этапе Dry-Run
type AnimeRenameProposal struct {
	TorrentHash string                  `json:"torrent_hash"`
	Strategy    string                  `json:"strategy"`
	DryRun      bool                    `json:"dry_run"`
	Blueprints  []AnimeEpisodeBlueprint `json:"blueprints"`
}

// AnimeEpisodeBlueprint — плоское отображение плана на одну серию для JSON-лога
type AnimeEpisodeBlueprint struct {
	TargetFile string   `json:"target_file"`
	VideoSrc   string   `json:"video_source"`
	AudioSrc   []string `json:"audio_sources,omitempty"`
	SubsSrc    []string `json:"subtitle_sources,omitempty"`
}
