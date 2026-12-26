package domain

import "time"

type Serial struct {
	ID            string // UUID v7
	TorrentHash   string
	Title         string
	DetectedBase  string   // Общая неизменяемая часть имени ("Stranger Things S01E")
	DetectedParts []string // Исходные грязные переменные частицы, распарсенные из JSON бд
	CustomPattern string   // Пресет регулярки для ручного режима
	PosterURL     string
	Mode          string // "auto" | "manual"
	Applied       bool
	Orphaned      bool
	SavePath      string
	PlanJSON      string
	PlanDigest    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Kino отображает доменную модель фильма (Кейсы 3, 4, 11.2)
type Kino struct {
	ID            string // UUID v7
	TorrentHash   string
	Title         string
	Year          string
	DetectedBase  string // Общая часть имени файла/каталога
	DetectedParts []string
	CustomPattern string
	PosterURL     string
	Mode          string // "auto" | "manual"
	Applied       bool
	Orphaned      bool
	SavePath      string
	PlanJSON      string
	PlanDigest    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type Anime struct {
	ID               string // UUID v7
	TorrentHash      string
	Title            string
	Season           int
	DetectedBase     string // Общая часть имени видеофайлов
	DetectedParts    []string
	Strategy         string // "remux" | "flat_rename"
	Mode             string // "auto" | "manual"
	ProcessingStatus string // "idle" | "processing" | "completed" | "failed"
	ProcessingError  string
	Applied          bool
	Orphaned         bool
	SavePath         string
	TargetPath       string // Путь к готовой медиатеке
	VoiceGroups      []string
	SubtitleGroups   []string
	CustomPattern    string
	PosterURL        string
	PlanJSON         string
	PlanDigest       string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ExternalArtifactKind описывает тип внешнего файла или артефакта диска, созданного вне qBittorrent.
type ExternalArtifactKind string

const (
	ArtifactRemuxEpisode ExternalArtifactKind = "remux_episode"
	ArtifactRemuxPoster  ExternalArtifactKind = "remux_poster"
	ArtifactRemuxExtra   ExternalArtifactKind = "remux_extra"
	ArtifactIgnoreFile   ExternalArtifactKind = "ignore_file"
	ArtifactPosterFile   ExternalArtifactKind = "poster_file"
	ArtifactNFOFile      ExternalArtifactKind = "nfo_file"
)

// IsRemuxArtifact сообщает, что вид артефакта относится к результатам переупаковки.
// Единый критерий выборки для прикладного сервиса истории и инфраструктуры очистки.
func IsRemuxArtifact(kind ExternalArtifactKind) bool {
	switch kind {
	case ArtifactRemuxEpisode, ArtifactRemuxPoster, ArtifactRemuxExtra:
		return true
	default:
		return false
	}
}

// ExternalArtifact описывает запись реестра внешнего файла диска, связанного с обработкой раздачи.
type ExternalArtifact struct {
	ContentType DownloadCategory
	TorrentHash string
	Kind        ExternalArtifactKind
	FilePath    string
	SourcePath  string
	Identity    FileIdentity
}
