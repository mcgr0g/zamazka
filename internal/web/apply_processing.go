package web

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/apply_result.html
var applyResultTemplateSource string

const (
	labelRepeatAnalysis = "Повторить анализ"
	labelBackToAnalysis = "Вернуться к анализу"

	errorKindSnapshotMismatch  = "snapshot_mismatch"
	errorKindPlanCorrupted     = "plan_corrupted"
	errorKindPartialFailure    = "partial_failure"
	errorKindHistorySaveFailed = "history_save_failed"

	stepKindLabelRename   = "Переименование"
	stepKindLabelCategory = "Категория"
	stepKindLabelIgnore   = "Файл .ignore"
	stepKindLabelHistory  = "Сохранение в историю"
)

type resultHiddenField struct {
	Name  string
	Value string
}

type applyResultStepView struct {
	KindLabel  string
	Label      string
	SourcePath string
	TargetPath string
}

type applyResultOpView struct {
	KindLabel   string
	EpisodeCode string
	SourcePath  string
	TargetPath  string
}

type applyResultViewData struct {
	StylesheetURL       string
	PageHeading         string
	BackURL             string
	DownloadsURL        string
	HistoryURL          string
	AnalysisURL         string
	AnalysisActionLabel string
	HighlightAnalysis   bool
	ApplyActionURL      string
	ErrorHeading        string
	ErrorMessage        string
	ErrorBannerClass    string
	ErrorKind           string
	FailedStepLabel     string
	ExecutedSteps       []applyResultStepView
	RemainingSteps      []applyResultStepView
	ContentTypeLabel    string
	TorrentHash         string
	Title               string
	Subtitle            string
	IsDryRun            bool
	SourcePath          string
	TargetPath          string
	FromCategory        string
	TargetCategory      string
	Warnings            []string
	Operations          []applyResultOpView
	HiddenFields        []resultHiddenField
}

type applyErrorViewSpec struct {
	status      int
	heading     string
	message     string
	bannerClass string
	errorKind   string
	actionLabel string
	failedStep  string
	executed    []applyResultStepView
	remaining   []applyResultStepView
}

type applySentinelErrorMapping struct {
	target      error
	status      int
	heading     string
	message     string
	bannerClass string
	errorKind   string
	actionLabel string
}

func (h *appHandler) executeMovieApply(
	w http.ResponseWriter,
	r *http.Request,
	plan *domain.MovieRenamePlan,
	dryRun bool,
) {
	result, err := h.applyProcessing.ApplyMovie(r.Context(), &domain.MovieApplyRequest{
		Plan:   *plan,
		DryRun: dryRun,
	})
	if err != nil {
		h.renderApplyError(w, r, domain.CategoryKino, plan.TorrentHash, err)
		return
	}

	var hiddenFields []resultHiddenField
	if dryRun || result.State == domain.ApplyStateDryRun {
		hiddenFields = buildMovieDryRunHiddenFields(plan, h.logger)
	}
	h.renderApplyResult(w, r, domain.CategoryKino, &result, hiddenFields)
}

func (h *appHandler) executeSeriesApply(
	w http.ResponseWriter,
	r *http.Request,
	plan *domain.SeriesRenamePlan,
	dryRun bool,
) {
	result, err := h.applyProcessing.ApplySeries(r.Context(), &domain.SeriesApplyRequest{
		Plan:   *plan,
		DryRun: dryRun,
	})
	if err != nil {
		h.renderApplyError(w, r, domain.CategorySerial, plan.TorrentHash, err)
		return
	}

	var hiddenFields []resultHiddenField
	if dryRun || result.State == domain.ApplyStateDryRun {
		hiddenFields = buildSeriesDryRunHiddenFields(plan, h.logger)
	}
	h.renderApplyResult(w, r, domain.CategorySerial, &result, hiddenFields)
}

func (h *appHandler) renderApplyResult(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	res *domain.ApplyResult,
	hiddenFields []resultHiddenField,
) {
	backURL := h.downloadsListURL(contentType)
	if analysisURL := h.contentAnalysisURL(contentType, res.TorrentHash); analysisURL != "" {
		backURL = analysisURL
	}
	h.renderApplyResultWithAction(w, r, contentType, res, hiddenFields, h.prefix+"/analysis/apply", backURL)
}

func (h *appHandler) renderApplyResultWithAction(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	res *domain.ApplyResult,
	hiddenFields []resultHiddenField,
	actionURL, backURL string,
) {
	downloadsURL := h.downloadsListURL(contentType)
	analysisURL := h.contentAnalysisURL(contentType, res.TorrentHash)
	if strings.TrimSpace(backURL) == "" {
		backURL = downloadsURL
	}
	if strings.TrimSpace(actionURL) == "" {
		actionURL = h.prefix + "/analysis/apply"
	}

	isDryRun := res.DryRun || res.State == domain.ApplyStateDryRun
	var historyURL string
	if !isDryRun && strings.TrimSpace(res.HistoryID) != "" {
		historyURL = h.historyDetailURL(domain.HistoryKey{ContentType: contentType, ID: strings.TrimSpace(res.HistoryID)})
	}
	ops := make([]applyResultOpView, 0, len(res.Operations))
	for i := range res.Operations {
		op := &res.Operations[i]
		ops = append(ops, applyResultOpView{
			KindLabel:   applyOperationKindLabel(op.Kind),
			EpisodeCode: op.EpisodeCode,
			SourcePath:  op.SourcePath,
			TargetPath:  op.TargetPath,
		})
	}

	data := applyResultViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		PageHeading:      applyPageHeading(contentType),
		BackURL:          backURL,
		DownloadsURL:     downloadsURL,
		HistoryURL:       historyURL,
		AnalysisURL:      analysisURL,
		ApplyActionURL:   actionURL,
		ContentTypeLabel: applyContentTypeLabel(contentType),
		TorrentHash:      res.TorrentHash,
		Title:            res.Title,
		Subtitle:         res.Subtitle,
		IsDryRun:         isDryRun,
		SourcePath:       res.SourcePath,
		TargetPath:       res.TargetPath,
		FromCategory:     res.FromCategory,
		TargetCategory:   res.TargetCategory,
		Warnings:         res.Warnings,
		Operations:       ops,
		HiddenFields:     hiddenFields,
	}
	h.renderTemplate(w, r, http.StatusOK, h.pages.applyResult, data, "apply_result")
}

func (h *appHandler) renderApplyError(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	hash string,
	err error,
) {
	spec := applyErrorResponse(err)
	if spec.status == http.StatusInternalServerError {
		h.logger.Error("apply processing failed", "content_type", contentType, "hash", hash, "err", err)
	}

	downloadsURL := h.downloadsListURL(contentType)
	var analysisURL string
	if hash != "" && !isDownloadNotFoundError(err) {
		analysisURL = h.contentAnalysisURL(contentType, hash)
	}

	backURL := downloadsURL
	if analysisURL != "" {
		backURL = analysisURL
	}

	actionLabel := spec.actionLabel
	if actionLabel == "" {
		actionLabel = labelBackToAnalysis
	}

	data := applyResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
		PageHeading:         applyPageHeading(contentType),
		BackURL:             backURL,
		DownloadsURL:        downloadsURL,
		AnalysisURL:         analysisURL,
		AnalysisActionLabel: actionLabel,
		HighlightAnalysis:   actionLabel == labelRepeatAnalysis,
		ErrorHeading:        spec.heading,
		ErrorMessage:        spec.message,
		ErrorBannerClass:    spec.bannerClass,
		ErrorKind:           spec.errorKind,
		FailedStepLabel:     spec.failedStep,
		ExecutedSteps:       spec.executed,
		RemainingSteps:      spec.remaining,
		ContentTypeLabel:    applyContentTypeLabel(contentType),
		TorrentHash:         hash,
	}
	h.renderTemplate(w, r, spec.status, h.pages.applyResult, data, "apply_result")
}

func (h *appHandler) renderApplyBadRequest(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	hash, message string,
) {
	downloadsURL := h.downloadsListURL(contentType)
	analysisURL := h.contentAnalysisURL(contentType, hash)
	backURL := downloadsURL
	if analysisURL != "" {
		backURL = analysisURL
	}

	data := applyResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
		PageHeading:         applyPageHeading(contentType),
		BackURL:             backURL,
		DownloadsURL:        downloadsURL,
		AnalysisURL:         analysisURL,
		AnalysisActionLabel: labelRepeatAnalysis,
		HighlightAnalysis:   analysisURL != "",
		ErrorHeading:        "Некорректный запрос применения",
		ErrorMessage:        message,
		ErrorBannerClass:    dangerBannerClass,
		ContentTypeLabel:    applyContentTypeLabel(contentType),
		TorrentHash:         hash,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.applyResult, data, "apply_result")
}

func (h *appHandler) contentAnalysisURL(contentType domain.DownloadCategory, hash string) string {
	if strings.TrimSpace(hash) == "" {
		return ""
	}
	switch contentType {
	case domain.CategoryKino:
		return h.movieAnalysisURL(hash)
	case domain.CategorySerial:
		return h.seriesAnalysisURL(hash)
	case domain.CategoryAnime:
		return h.animeAnalysisURL(hash)
	default:
		return ""
	}
}

func applyPageHeading(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategoryKino:
		return "Результат применения фильма"
	case domain.CategorySerial:
		return "Результат применения сериала"
	default:
		return "Результат применения"
	}
}

func applyContentTypeLabel(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategoryKino:
		return "Фильм"
	case domain.CategorySerial:
		return "Сериал"
	default:
		return contentTypeLabel(contentType)
	}
}

func applyOperationKindLabel(kind domain.ApplyOperationKind) string {
	switch kind {
	case domain.ApplyOperationRename:
		return stepKindLabelRename
	case domain.ApplyOperationCategory:
		return stepKindLabelCategory
	default:
		return string(kind)
	}
}

func buildMovieDryRunHiddenFields(plan *domain.MovieRenamePlan, logger interface{ Error(string, ...any) }) []resultHiddenField {
	if plan == nil {
		return nil
	}

	targetPath := plan.TargetName
	if len(plan.Changes) > 0 && strings.TrimSpace(plan.Changes[0].TargetPath) != "" {
		targetPath = plan.Changes[0].TargetPath
	}

	fields := []resultHiddenField{
		{Name: "type", Value: string(domain.CategoryKino)},
		{Name: "hash", Value: plan.TorrentHash},
		{Name: "main_file", Value: plan.MainSourceFile},
		{Name: "target_name", Value: plan.TargetName},
		{Name: "target_path", Value: targetPath},
		{Name: "title", Value: plan.Title},
		{Name: "year", Value: plan.Year},
		{Name: "mode", Value: string(plan.Mode)},
		{Name: "matched_pattern", Value: plan.MatchedPattern},
		{Name: "snapshot_json", Value: marshalInputSnapshotJSON(&plan.Snapshot, logger)},
	}

	for _, part := range plan.DetectedParts {
		fields = append(fields, resultHiddenField{Name: "detected_parts", Value: part})
	}
	for _, skipped := range plan.SkippedFiles {
		fields = append(fields, resultHiddenField{Name: "skipped", Value: skipped})
	}
	return fields
}

func buildSeriesDryRunHiddenFields(plan *domain.SeriesRenamePlan, logger interface{ Error(string, ...any) }) []resultHiddenField {
	if plan == nil {
		return nil
	}

	partialVal := "0"
	if plan.PartialAssembly {
		partialVal = "1"
	}

	fields := []resultHiddenField{
		{Name: "type", Value: string(domain.CategorySerial)},
		{Name: "hash", Value: plan.TorrentHash},
		{Name: "title", Value: plan.Title},
		{Name: "season", Value: plan.Season},
		{Name: "season_code", Value: plan.SeasonCode},
		{Name: "mode", Value: string(plan.Mode)},
		{Name: "matched_pattern", Value: plan.MatchedPattern},
		{Name: "snapshot_json", Value: marshalInputSnapshotJSON(&plan.Snapshot, logger)},
		{Name: "first_target_name", Value: plan.FirstTargetName},
		{Name: "last_target_name", Value: plan.LastTargetName},
		{Name: "range_summary", Value: plan.RangeSummary},
		{Name: "partial_assembly", Value: partialVal},
	}

	for _, part := range plan.DetectedParts {
		fields = append(fields, resultHiddenField{Name: "detected_parts", Value: part})
	}
	for _, ep := range plan.MissingEpisodes {
		fields = append(fields, resultHiddenField{Name: "missing_ep", Value: strconv.Itoa(ep)})
	}
	for k := range plan.Changes {
		ch := &plan.Changes[k]
		fields = append(fields,
			resultHiddenField{Name: fmt.Sprintf("change_ep_%d", k), Value: strconv.Itoa(ch.EpisodeNumber)},
			resultHiddenField{Name: fmt.Sprintf("change_src_%d", k), Value: ch.SourcePath},
			resultHiddenField{Name: fmt.Sprintf("change_dst_path_%d", k), Value: ch.TargetPath},
			resultHiddenField{Name: fmt.Sprintf("change_dst_name_%d", k), Value: ch.TargetName},
		)
	}
	for _, skipped := range plan.SkippedFiles {
		fields = append(fields, resultHiddenField{Name: "skipped", Value: skipped})
	}
	return fields
}

func parseProcessMode(raw string) (domain.ProcessMode, bool) {
	trimmed := strings.TrimSpace(raw)
	switch domain.ProcessMode(trimmed) {
	case "":
		return "", true
	case domain.ModeAuto, domain.ModeManual:
		return domain.ProcessMode(trimmed), true
	default:
		return "", false
	}
}

func parseInputSnapshotJSON(raw string) (domain.InputSnapshot, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return domain.InputSnapshot{}, nil
	}
	var snap domain.InputSnapshot
	if err := json.Unmarshal([]byte(trimmed), &snap); err != nil {
		return domain.InputSnapshot{}, err
	}
	return snap, nil
}

func applyErrorResponse(err error) applyErrorViewSpec {
	var partialErr *domain.ApplyPartialError
	if errors.As(err, &partialErr) {
		return applyPartialErrorViewSpec(
			partialErr,
			err,
			"Внешние изменения в qBittorrent выполнены успешно, но сохранить запись в историю не удалось. Полная сохранность результата не подтверждена — проверьте базу данных и состояние загрузки без повторного переименования.",
		)
	}

	if spec, ok := matchSentinelErrorSpec(err, commonApplySentinelMappings()); ok {
		return spec
	}

	return applyErrorViewSpec{
		status:      http.StatusInternalServerError,
		heading:     "Ошибка применения плана",
		message:     "Не удалось выполнить применение плана. Подробности сохранены в журнале.",
		bannerClass: dangerBannerClass,
		actionLabel: labelBackToAnalysis,
	}
}

func commonApplySentinelMappings() []applySentinelErrorMapping {
	return []applySentinelErrorMapping{
		{
			target:      domain.ErrApplySnapshotMismatch,
			status:      http.StatusConflict,
			heading:     "Файлы изменились",
			message:     "Состав или размеры файлов загрузки изменились с момента анализа. Повторите анализ загрузки перед применением.",
			bannerClass: warningTagClass,
			errorKind:   errorKindSnapshotMismatch,
			actionLabel: labelRepeatAnalysis,
		},
		{
			target:      domain.ErrApplyCategoryMismatch,
			status:      http.StatusConflict,
			heading:     "Категория загрузки изменилась",
			message:     "Загрузка больше не находится в ожидаемой категории для анализа. Обновите список загрузок перед повторным применением.",
			bannerClass: warningTagClass,
			actionLabel: labelRepeatAnalysis,
		},
		{
			target:      domain.ErrApplyPlanCorrupted,
			status:      http.StatusUnprocessableEntity,
			heading:     "Сохранённый план повреждён",
			message:     "Контрольная сумма сохранённого плана обогащения не совпадает с данными в истории. Повторите анализ загрузки перед запуском.",
			bannerClass: dangerBannerClass,
			errorKind:   errorKindPlanCorrupted,
			actionLabel: labelRepeatAnalysis,
		},
		{
			target:      domain.ErrApplyInvalidSnapshot,
			status:      http.StatusUnprocessableEntity,
			heading:     "Снимок анализа недействителен",
			message:     "Снимок входных файлов из подтверждённого плана отсутствует или повреждён. Повторите анализ загрузки.",
			bannerClass: dangerBannerClass,
			actionLabel: labelRepeatAnalysis,
		},
		{
			target:      domain.ErrApplyInvalidPlan,
			status:      http.StatusUnprocessableEntity,
			heading:     "План применения недействителен",
			message:     "Подтверждённый план обогащения неполон или некорректен. Повторите анализ загрузки.",
			bannerClass: dangerBannerClass,
			actionLabel: labelRepeatAnalysis,
		},
		{
			target:      domain.ErrApplyHistorySaveFailed,
			status:      http.StatusInternalServerError,
			heading:     "Ошибка сохранения истории",
			message:     "Внешние изменения в qBittorrent выполнены, но сохранить запись в историю не удалось. Проверьте базу данных и состояние загрузки.",
			bannerClass: dangerBannerClass,
			errorKind:   errorKindHistorySaveFailed,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyPartialExecution,
			status:      http.StatusInternalServerError,
			heading:     "Выполнено частично",
			message:     "Применение остановлено из-за ошибки при выполнении шагов. Проверьте состояние загрузки перед повтором.",
			bannerClass: dangerBannerClass,
			errorKind:   errorKindPartialFailure,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyQBittorrentTimeout,
			status:      http.StatusGatewayTimeout,
			heading:     "Таймаут qBittorrent",
			message:     "Запрос к qBittorrent завершился по таймауту. Исход операции неизвестен — проверьте состояние загрузки перед повтором.",
			bannerClass: warningTagClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyQBittorrentRejected,
			status:      http.StatusBadGateway,
			heading:     "qBittorrent отклонил запрос",
			message:     "qBittorrent отклонил операцию применения (например, конфликт имени файла или недопустимый путь). Проверьте состояние загрузки.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyQBittorrentUnavailable,
			status:      http.StatusServiceUnavailable,
			heading:     "qBittorrent недоступен",
			message:     "Не удалось подключиться к qBittorrent для применения плана. Проверьте доступность клиента и авторизацию, затем повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyDownloadNotFound,
			status:      http.StatusNotFound,
			heading:     "Загрузка не найдена",
			message:     "Выбранная загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyTargetCategoryNotSet,
			status:      http.StatusUnprocessableEntity,
			heading:     "Применение не запущено",
			message:     "В qBittorrent не задан явный путь сохранения целевой категории после обогащения (путь по умолчанию не допускается). Укажите каталог категории в настройках qBittorrent и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
	}
}

func matchSentinelErrorSpec(err error, mappings []applySentinelErrorMapping) (applyErrorViewSpec, bool) {
	for i := range mappings {
		m := &mappings[i]
		if errors.Is(err, m.target) {
			return applyErrorViewSpec{
				status:      m.status,
				heading:     m.heading,
				message:     m.message,
				bannerClass: m.bannerClass,
				errorKind:   m.errorKind,
				actionLabel: m.actionLabel,
			}, true
		}
	}
	return applyErrorViewSpec{}, false
}

func isDownloadNotFoundError(err error) bool {
	return errors.Is(err, domain.ErrAnimeProcDownloadNotFound) || errors.Is(err, domain.ErrApplyDownloadNotFound)
}

func isQBittorrentUnavailableError(err error) bool {
	return errors.Is(err, domain.ErrApplyQBittorrentUnavailable) || errors.Is(err, domain.ErrAnimeProcQBittorrentUnavailable)
}

func applyPartialErrorViewSpec(partialErr *domain.ApplyPartialError, err error, historyFailedMsg string) applyErrorViewSpec {
	failedStep := strings.TrimSpace(partialErr.FailedStepLabel)
	if failedStep == "" {
		failedStep = applyFailureStageLabel(partialErr.FailedStage)
	}

	executed := toApplyResultStepViews(partialErr.ExecutedSteps)
	remaining := toApplyResultStepViews(partialErr.RemainingSteps)

	if partialErr.ExternalSucceeded || errors.Is(err, domain.ErrApplyHistorySaveFailed) {
		return applyErrorViewSpec{
			status:      http.StatusInternalServerError,
			heading:     "Ошибка сохранения истории",
			message:     historyFailedMsg,
			bannerClass: dangerBannerClass,
			errorKind:   errorKindHistorySaveFailed,
			actionLabel: labelBackToAnalysis,
			failedStep:  failedStep,
			executed:    executed,
			remaining:   remaining,
		}
	}

	status := http.StatusInternalServerError
	message := "Применение остановлено из-за ошибки, оставшиеся шаги прерваны, а успешное завершение в историю не записано."
	switch {
	case errors.Is(partialErr.Cause, domain.ErrApplyQBittorrentTimeout) || errors.Is(err, domain.ErrApplyQBittorrentTimeout):
		status = http.StatusGatewayTimeout
		message = "Во время выполнения шагов запрос к qBittorrent завершился по таймауту — исход шага неизвестен. Оставшиеся шаги прерваны, успешное завершение в историю не записано; проверьте загрузку в qBittorrent перед повтором."
	case errors.Is(partialErr.Cause, domain.ErrApplyQBittorrentRejected) || errors.Is(err, domain.ErrApplyQBittorrentRejected):
		status = http.StatusBadGateway
		message = "qBittorrent отклонил один из шагов применения. Оставшиеся шаги прерваны, а успешное завершение в историю не записано; проверьте загрузку в qBittorrent."
	case isQBittorrentUnavailableError(partialErr.Cause) || isQBittorrentUnavailableError(err):
		status = http.StatusServiceUnavailable
		message = "Во время выполнения шагов qBittorrent стал недоступен. Оставшиеся шаги прерваны, а успешное завершение в историю не записано."
	}

	return applyErrorViewSpec{
		status:      status,
		heading:     "Выполнено частично",
		message:     message,
		bannerClass: dangerBannerClass,
		errorKind:   errorKindPartialFailure,
		actionLabel: labelBackToAnalysis,
		failedStep:  failedStep,
		executed:    executed,
		remaining:   remaining,
	}
}

func toApplyResultStepViews(steps []domain.ApplyExecutedStep) []applyResultStepView {
	if len(steps) == 0 {
		return nil
	}
	out := make([]applyResultStepView, 0, len(steps))
	for i := range steps {
		s := &steps[i]
		out = append(out, applyResultStepView{
			KindLabel:  applyStepKindLabel(s.Kind),
			Label:      s.Label,
			SourcePath: s.SourcePath,
			TargetPath: s.TargetPath,
		})
	}
	return out
}

func applyStepKindLabel(kind string) string {
	switch kind {
	case domain.ApplyStepKindRename:
		return stepKindLabelRename
	case domain.ApplyStepKindCategory:
		return stepKindLabelCategory
	case domain.ApplyStepKindIgnore:
		return stepKindLabelIgnore
	case domain.ApplyStepKindHistory:
		return stepKindLabelHistory
	default:
		return kind
	}
}

func applyFailureStageLabel(stage domain.ApplyFailureStage) string {
	switch stage {
	case domain.ApplyStageRename:
		return "Переименование файлов"
	case domain.ApplyStageSetCategory:
		return "Смена категории"
	case domain.ApplyStageWaitMove:
		return "Ожидание переноса файлов"
	case domain.ApplyStageWriteIgnore:
		return "Запись файлов .ignore"
	case domain.ApplyStageSaveHistory:
		return "Сохранение записи в историю"
	default:
		return string(stage)
	}
}
