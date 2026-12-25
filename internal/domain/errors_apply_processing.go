package domain

import (
	"errors"
	"fmt"
	"strings"
)

// Sentinel-ошибки применения подтверждённого плана обогащения. Объявлены в домене,
// чтобы веб-слой мог транслировать их через errors.Is без импорта прикладного слоя.
var (
	// ErrApplySnapshotMismatch означает, что состав или размеры файлов загрузки изменились после анализа.
	ErrApplySnapshotMismatch = errors.New("input snapshot mismatch")
	// ErrApplyCategoryMismatch означает, что категория загрузки больше не совпадает с ожидаемой pending-категорией.
	ErrApplyCategoryMismatch = errors.New("download category changed since analysis")
	// ErrApplyPlanCorrupted означает несовпадение сохранённой контрольной суммы плана с его JSON-представлением.
	ErrApplyPlanCorrupted = errors.New("saved plan digest mismatch")
	// ErrApplyInvalidSnapshot означает отсутствие или некорректность снимка входных файлов.
	ErrApplyInvalidSnapshot = errors.New("invalid input snapshot")
	// ErrApplyInvalidPlan означает отсутствие или неполноту подтверждённого плана применения.
	ErrApplyInvalidPlan = errors.New("invalid apply plan")
	// ErrApplyDownloadNotFound означает, что загрузка с указанным хешем не найдена в qBittorrent.
	ErrApplyDownloadNotFound = errors.New("download not found")
	// ErrApplyQBittorrentUnavailable означает, что клиент qBittorrent недоступен или сессия недействительна.
	ErrApplyQBittorrentUnavailable = errors.New("qbittorrent unavailable")
	// ErrApplyQBittorrentRejected означает, что qBittorrent отклонил запрос (HTTP 4xx/5xx кроме 404).
	ErrApplyQBittorrentRejected = errors.New("qbittorrent rejected request")
	// ErrApplyQBittorrentTimeout означает таймаут запроса к qBittorrent с неизвестным исходом мутации.
	ErrApplyQBittorrentTimeout = errors.New("qbittorrent request outcome unknown")
	// ErrApplyTargetCategoryNotSet означает, что целевая категория после обогащения не настроена.
	ErrApplyTargetCategoryNotSet = errors.New("target category not set")
	// ErrApplyPartialExecution означает сбой в процессе применения после начала или частичного выполнения шагов.
	ErrApplyPartialExecution = errors.New("apply partially failed")
	// ErrApplyHistorySaveFailed означает отказ записи истории после успешных изменений в qBittorrent.
	ErrApplyHistorySaveFailed = errors.New("history save failed")
)

// ApplyFailureStage определяет этап применения, на котором произошёл сбой.
type ApplyFailureStage string

const (
	ApplyStageRename      ApplyFailureStage = "rename"
	ApplyStageSetCategory ApplyFailureStage = "set_category"
	ApplyStageWaitMove    ApplyFailureStage = "wait_move"
	ApplyStageWriteIgnore ApplyFailureStage = "write_ignore"
	ApplyStageSaveHistory ApplyFailureStage = "save_history"
)

// Типы шагов в отчёте о частичном выполнении.
const (
	ApplyStepKindRename   = "rename"
	ApplyStepKindCategory = "category"
	ApplyStepKindIgnore   = "ignore"
	ApplyStepKindHistory  = "history"
)

// ApplyExecutedStep описывает выполненный или оставшийся шаг при частичном сбое применения.
type ApplyExecutedStep struct {
	Kind       string // "rename" | "category" | "ignore" | "history"
	Label      string
	SourcePath string
	TargetPath string
}

// ApplyPartialError фиксирует точный этап сбоя, фактически выполненные и оставшиеся шаги применения.
type ApplyPartialError struct {
	ContentType       DownloadCategory
	TorrentHash       string
	FailedStage       ApplyFailureStage
	FailedStepLabel   string
	ExternalSucceeded bool
	ExecutedSteps     []ApplyExecutedStep
	RemainingSteps    []ApplyExecutedStep
	Cause             error
}

// Error возвращает краткое описание частичного сбоя в нижнем регистре без точки в конце.
func (e *ApplyPartialError) Error() string {
	if e == nil {
		return ""
	}
	stage := strings.TrimSpace(string(e.FailedStage))
	if stage == "" {
		stage = "unknown"
	}

	var base string
	if e.ExternalSucceeded {
		base = fmt.Sprintf("apply external changes succeeded at stage %s", stage)
	} else {
		base = fmt.Sprintf("apply partially failed at stage %s", stage)
	}

	if label := strings.TrimSpace(e.FailedStepLabel); label != "" {
		base = fmt.Sprintf("%s (%s)", base, label)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", base, e.Cause)
	}
	return base
}

// Unwrap позволяет распознавать через errors.Is как тип сбоя (ErrApplyPartialExecution или ErrApplyHistorySaveFailed), так и исходную причину.
func (e *ApplyPartialError) Unwrap() []error {
	if e == nil {
		return nil
	}
	var errs []error
	if e.ExternalSucceeded {
		errs = append(errs, ErrApplyHistorySaveFailed)
	} else {
		errs = append(errs, ErrApplyPartialExecution)
	}
	if e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}
