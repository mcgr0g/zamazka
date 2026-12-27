package domain

// MovieApplyRequest содержит подтверждённый план переименования фильма и признак пробного запуска.
type MovieApplyRequest struct {
	Plan           MovieRenamePlan
	DryRun         bool
	ReplaceHistory *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// SeriesApplyRequest содержит подтверждённый план переименования сериала и признак пробного запуска.
type SeriesApplyRequest struct {
	Plan           SeriesRenamePlan
	DryRun         bool
	ReplaceHistory *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// AnimeApplyRequest содержит подтверждённый план обогащения аниме, стратегию и признак пробного запуска.
type AnimeApplyRequest struct {
	Plan           AnimeEnrichmentPlan
	Strategy       AnimeStrategy
	DryRun         bool
	ReplaceHistory *HistoryReplaceTarget `json:"replace_history,omitempty"`
}

// ApplyState описывает итоговое состояние синхронного применения плана обогащения.
type ApplyState string

const (
	ApplyStateDryRun    ApplyState = "dry_run"
	ApplyStateCompleted ApplyState = "completed"
)

// ApplyOperationKind различает тип операции синхронного применения или DryRun.
type ApplyOperationKind string

const (
	ApplyOperationRename   ApplyOperationKind = "rename"
	ApplyOperationCategory ApplyOperationKind = "category"
)

// ApplyOperation описывает отдельную операцию переименования или смены категории в плане применения.
type ApplyOperation struct {
	Kind        ApplyOperationKind
	EpisodeCode string
	SourcePath  string
	TargetPath  string
}

// ApplyResult содержит итог пробного или синхронного применения плана фильма или сериала.
type ApplyResult struct {
	ContentType    DownloadCategory
	TorrentHash    string
	Title          string
	Subtitle       string // Год фильма или SeasonCode сериала
	State          ApplyState
	DryRun         bool
	SourcePath     string
	TargetPath     string
	FromCategory   string
	TargetCategory string
	Operations     []ApplyOperation
	Warnings       []string
	HistoryID      string // UUID опубликованного результата истории
}
