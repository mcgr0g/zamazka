package domain

// AnimeProcessState описывает итоговое состояние запуска или завершения обработки аниме.
type AnimeProcessState string

const (
	AnimeProcessStateDryRun          AnimeProcessState = "dry_run"
	AnimeProcessStateCompleted       AnimeProcessState = "completed"
	AnimeProcessStateStarted         AnimeProcessState = "started"
	AnimeProcessStateRemuxStageReset AnimeProcessState = "remux_stage_reset"
)

// AnimePlannedFileOp описывает планируемую или выполненную операцию над файлом при обработке аниме.
type AnimePlannedFileOp struct {
	Kind       string // "episode" | "track" | "poster" | "extra" | "ignore" | "font"
	SourcePath string
	TargetPath string
	Language   string
	Group      string
	ReuseReady bool
}

// AnimeProcessRequest содержит подтверждённый план обогащения и параметры запуска обработки аниме.
type AnimeProcessRequest struct {
	Plan           AnimeEnrichmentPlan
	Strategy       AnimeStrategy
	DryRun         bool
	ReplaceHistory *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// AnimeProcessResult описывает результат пробного запуска, постановки в фон или завершения обработки аниме.
type AnimeProcessResult struct {
	TorrentHash         string
	Title               string
	SeasonCode          string
	Strategy            AnimeStrategy
	State               AnimeProcessState
	DryRun              bool
	SourcePath          string
	TargetPath          string
	TargetCategory      string
	RemuxTag            string
	ReusedEpisodesCount int
	BuildEpisodesCount  int
	Operations          []AnimePlannedFileOp
	Warnings            []string
	HistoryID           string // UUID опубликованного результата истории
}
