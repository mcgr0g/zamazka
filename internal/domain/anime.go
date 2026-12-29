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
	StatusIdle       AnimeProcessingStatus = "idle"
	StatusProcessing AnimeProcessingStatus = "processing"
	StatusCompleted  AnimeProcessingStatus = "completed"
	StatusFailed     AnimeProcessingStatus = "failed"
)
