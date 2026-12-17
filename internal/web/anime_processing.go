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

//go:embed templates/anime_result.html
var animeResultTemplateSource string

const (
	labelRepeatAnalysis = "Повторить анализ"
	labelBackToAnalysis = "Вернуться к анализу"

	errorKindSnapshotMismatch  = "snapshot_mismatch"
	errorKindPlanCorrupted     = "plan_corrupted"
	errorKindPartialFailure    = "partial_failure"
	errorKindHistorySaveFailed = "history_save_failed"
)

type animeResultHiddenField struct {
	Name  string
	Value string
}

type animeResultOpView struct {
	KindLabel  string
	MetaLabel  string
	SourcePath string
	TargetPath string
	ReuseReady bool
}

type animeResultStepView struct {
	KindLabel  string
	Label      string
	SourcePath string
	TargetPath string
}

type animeResultViewData struct {
	StylesheetURL       string
	BackURL             string
	DownloadsURL        string
	AnalysisURL         string
	AnalysisActionLabel string
	HighlightAnalysis   bool
	ApplyActionURL      string
	ErrorHeading        string
	ErrorMessage        string
	ErrorBannerClass    string
	ErrorKind           string
	FailedStepLabel     string
	ExecutedSteps       []animeResultStepView
	RemainingSteps      []animeResultStepView
	TorrentHash         string
	Title               string
	SeasonCode          string
	StrategyCode        string
	StrategyLabel       string
	IsRemux             bool
	IsDryRun            bool
	IsStarted           bool
	IsCompleted         bool
	SourcePath          string
	TargetPath          string
	TargetCategory      string
	TargetCategoryLabel string
	RemuxTag            string
	ReusedEpisodesCount int
	BuildEpisodesCount  int
	Warnings            []string
	Operations          []animeResultOpView
	HiddenFields        []animeResultHiddenField
}

type animeErrorViewSpec struct {
	status      int
	heading     string
	message     string
	bannerClass string
	errorKind   string
	actionLabel string
	failedStep  string
	executed    []animeResultStepView
	remaining   []animeResultStepView
}

type animeSentinelErrorMapping struct {
	target      error
	status      int
	heading     string
	message     string
	bannerClass string
	errorKind   string
	actionLabel string
}

func (h *appHandler) executeAnimeApply(
	w http.ResponseWriter,
	r *http.Request,
	plan *domain.AnimeEnrichmentPlan,
	dryRun bool,
) {
	strategy := plan.EffectiveStrategy()
	result, err := h.applyProcessing.ApplyAnime(r.Context(), &domain.AnimeApplyRequest{
		Plan:     *plan,
		Strategy: strategy,
		DryRun:   dryRun,
	})
	if err != nil {
		h.renderAnimeProcessError(w, r, plan.TorrentHash, true, err)
		return
	}

	status := animeProcessSuccessStatus(result.State)
	data := h.buildAnimeResultViewData(&result, true, plan, nil)
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) executeAnimeProcess(
	w http.ResponseWriter,
	r *http.Request,
	plan *domain.AnimeEnrichmentPlan,
	dryRun bool,
	analysisReq *domain.AnimeAnalysisRequest,
) {
	strategy := plan.EffectiveStrategy()
	result, err := h.animeProcessing.ProcessAnime(r.Context(), domain.AnimeProcessRequest{
		Plan:     *plan,
		Strategy: strategy,
		DryRun:   dryRun,
	})
	if err != nil {
		h.renderAnimeProcessError(w, r, plan.TorrentHash, true, err)
		return
	}

	status := animeProcessSuccessStatus(result.State)
	data := h.buildAnimeResultViewData(&result, true, plan, analysisReq)
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) executeAnimeRetry(w http.ResponseWriter, r *http.Request, hash string) {
	var (
		result domain.AnimeProcessResult
		err    error
	)
	if h.applyProcessing != nil {
		result, err = h.applyProcessing.RetryAnimeRemux(r.Context(), hash)
	} else {
		result, err = h.animeProcessing.RetryAnimeRemux(r.Context(), hash)
	}
	if err != nil {
		h.renderAnimeProcessError(w, r, hash, false, err)
		return
	}

	status := animeProcessSuccessStatus(result.State)
	data := h.buildAnimeResultViewData(&result, false, nil, nil)
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
}

func animeProcessSuccessStatus(state domain.AnimeProcessState) int {
	if state == domain.AnimeProcessStateStarted {
		return http.StatusAccepted
	}
	return http.StatusOK
}

func (h *appHandler) renderAnimeProcessError(w http.ResponseWriter, r *http.Request, hash string, fromAnalysis bool, err error) {
	spec := animeProcessErrorResponse(err)
	if spec.status == http.StatusInternalServerError {
		h.logger.Error("anime processing failed", "hash", hash, "err", err)
	}

	downloadsURL := h.downloadsListURL(domain.CategoryAnime)
	var analysisURL string
	if hash != "" && !isDownloadNotFoundError(err) {
		analysisURL = h.animeAnalysisURL(hash)
	}

	backURL := downloadsURL
	if fromAnalysis && analysisURL != "" {
		backURL = analysisURL
	}

	actionLabel := spec.actionLabel
	if actionLabel == "" {
		actionLabel = labelBackToAnalysis
	}

	data := animeResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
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
		TorrentHash:         hash,
	}
	h.renderTemplate(w, r, spec.status, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) renderAnimeApplyBadRequest(w http.ResponseWriter, r *http.Request, hash, message string) {
	downloadsURL := h.downloadsListURL(domain.CategoryAnime)
	var analysisURL string
	backURL := downloadsURL
	if hash != "" {
		analysisURL = h.animeAnalysisURL(hash)
		backURL = analysisURL
	}

	data := animeResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
		BackURL:             backURL,
		DownloadsURL:        downloadsURL,
		AnalysisURL:         analysisURL,
		AnalysisActionLabel: labelRepeatAnalysis,
		HighlightAnalysis:   analysisURL != "",
		ErrorHeading:        "Некорректный запрос применения",
		ErrorMessage:        message,
		ErrorBannerClass:    dangerBannerClass,
		TorrentHash:         hash,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) renderAnimeRetryBadRequest(w http.ResponseWriter, r *http.Request, message string) {
	downloadsURL := h.downloadsListURL(domain.CategoryAnime)
	data := animeResultViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		BackURL:          downloadsURL,
		DownloadsURL:     downloadsURL,
		ErrorHeading:     "Некорректный запрос повтора",
		ErrorMessage:     message,
		ErrorBannerClass: dangerBannerClass,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) buildAnimeResultViewData(
	res *domain.AnimeProcessResult,
	fromAnalysis bool,
	plan *domain.AnimeEnrichmentPlan,
	analysisReq *domain.AnimeAnalysisRequest,
) animeResultViewData {
	downloadsURL := h.downloadsListURL(domain.CategoryAnime)
	var analysisURL string
	if res.TorrentHash != "" {
		analysisURL = h.animeAnalysisURL(res.TorrentHash)
	}

	backURL := downloadsURL
	if fromAnalysis && analysisURL != "" {
		backURL = analysisURL
	}

	strategyLabel, targetCatLabel := animeStrategyDisplay(res.Strategy)
	ops := make([]animeResultOpView, 0, len(res.Operations))
	for i := range res.Operations {
		ops = append(ops, toAnimeResultOpView(&res.Operations[i]))
	}

	isDryRun := res.DryRun || res.State == domain.AnimeProcessStateDryRun
	isStarted := !isDryRun && res.State == domain.AnimeProcessStateStarted
	isCompleted := !isDryRun && !isStarted

	var hiddenFields []animeResultHiddenField
	if isDryRun {
		hiddenFields = buildAnimeDryRunHiddenFields(analysisReq)
		if plan != nil {
			if rawPlan := marshalAnimePlanJSON(plan, h.logger); rawPlan != "" {
				hiddenFields = append(hiddenFields, animeResultHiddenField{
					Name:  "plan_json",
					Value: rawPlan,
				})
			}
		}
	}

	return animeResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
		BackURL:             backURL,
		DownloadsURL:        downloadsURL,
		AnalysisURL:         analysisURL,
		ApplyActionURL:      h.prefix + "/analysis/apply",
		TorrentHash:         res.TorrentHash,
		Title:               res.Title,
		SeasonCode:          res.SeasonCode,
		StrategyCode:        string(res.Strategy),
		StrategyLabel:       strategyLabel,
		IsRemux:             res.Strategy == domain.StrategyRemux,
		IsDryRun:            isDryRun,
		IsStarted:           isStarted,
		IsCompleted:         isCompleted,
		SourcePath:          res.SourcePath,
		TargetPath:          res.TargetPath,
		TargetCategory:      res.TargetCategory,
		TargetCategoryLabel: targetCatLabel,
		RemuxTag:            res.RemuxTag,
		ReusedEpisodesCount: res.ReusedEpisodesCount,
		BuildEpisodesCount:  res.BuildEpisodesCount,
		Warnings:            res.Warnings,
		Operations:          ops,
		HiddenFields:        hiddenFields,
	}
}

func marshalAnimePlanJSON(plan *domain.AnimeEnrichmentPlan, logger interface{ Error(string, ...any) }) string {
	if plan == nil {
		return ""
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		if logger != nil {
			logger.Error("failed to marshal anime enrichment plan", "err", err)
		}
		return ""
	}
	return string(payload)
}

func animeStrategyDisplay(strategy domain.AnimeStrategy) (label, categoryLabel string) {
	if strategy == domain.StrategyRemux {
		return "Переупаковка (remux)", "Исходная категория в qBittorrent (сохраняется)"
	}
	return "flat-rename", "Целевая категория qBittorrent"
}

func toAnimeResultOpView(op *domain.AnimePlannedFileOp) animeResultOpView {
	var metaParts []string
	if op.Group != "" {
		metaParts = append(metaParts, "группа: "+op.Group)
	}
	if op.Language != "" {
		metaParts = append(metaParts, "язык: "+op.Language)
	}
	return animeResultOpView{
		KindLabel:  animeOpKindLabel(op.Kind),
		MetaLabel:  strings.Join(metaParts, " · "),
		SourcePath: op.SourcePath,
		TargetPath: op.TargetPath,
		ReuseReady: op.ReuseReady,
	}
}

func animeOpKindLabel(kind string) string {
	switch kind {
	case "episode":
		return "Эпизод"
	case "track":
		return "Дорожка"
	case "poster":
		return "Постер"
	case "extra":
		return "Бонус (extra)"
	case domain.ApplyStepKindIgnore:
		return "Файл .ignore"
	case "font":
		return "Шрифт"
	default:
		return kind
	}
}

func buildAnimeDryRunHiddenFields(req *domain.AnimeAnalysisRequest) []animeResultHiddenField {
	if req == nil {
		return nil
	}

	manualVal := "0"
	if req.ManualSubmitted {
		manualVal = "1"
	}

	fields := []animeResultHiddenField{
		{Name: "manual", Value: manualVal},
		{Name: "pattern", Value: req.Pattern},
		{Name: "title", Value: req.Title},
		{Name: "season", Value: req.Season},
	}

	fields = appendAnimeGroupHiddenFields(fields, "voice_group", req.VoiceGroups)
	fields = appendAnimeGroupHiddenFields(fields, "sub_group", req.SubtitleGroups)

	for i, sel := range req.EpisodeSelections {
		fields = append(fields, animeResultHiddenField{
			Name:  fmt.Sprintf("ep_num_%d", i),
			Value: strconv.Itoa(sel.EpisodeNumber),
		})
		for j, v := range sel.Videos {
			fields = append(fields,
				animeResultHiddenField{
					Name:  fmt.Sprintf("ep_%d_path_%d", i, j),
					Value: v.Path,
				},
				animeResultHiddenField{
					Name:  fmt.Sprintf("ep_%d_role_%d", i, j),
					Value: string(v.Role),
				},
			)
		}
	}

	return fields
}

func appendAnimeGroupHiddenFields(
	fields []animeResultHiddenField,
	prefix string,
	groups []domain.AnimeGroupPreference,
) []animeResultHiddenField {
	for i, g := range groups {
		enabledVal := "0"
		if g.Enabled {
			enabledVal = "1"
		}
		fields = append(fields,
			animeResultHiddenField{Name: fmt.Sprintf("%s_name_%d", prefix, i), Value: g.Name},
			animeResultHiddenField{Name: fmt.Sprintf("%s_enabled_%d", prefix, i), Value: enabledVal},
			animeResultHiddenField{Name: fmt.Sprintf("%s_order_%d", prefix, i), Value: strconv.Itoa(g.Order)},
		)
	}
	return fields
}

func isDownloadNotFoundError(err error) bool {
	return errors.Is(err, domain.ErrAnimeProcDownloadNotFound) || errors.Is(err, domain.ErrApplyDownloadNotFound)
}

func isQBittorrentUnavailableError(err error) bool {
	return errors.Is(err, domain.ErrApplyQBittorrentUnavailable) || errors.Is(err, domain.ErrAnimeProcQBittorrentUnavailable)
}

func animeProcessErrorResponse(err error) animeErrorViewSpec {
	var partialErr *domain.ApplyPartialError
	if errors.As(err, &partialErr) {
		return applyPartialErrorViewSpec(partialErr, err)
	}

	mappings := animeSentinelErrorMappings()
	for i := range mappings {
		m := &mappings[i]
		if errors.Is(err, m.target) {
			return animeErrorViewSpec{
				status:      m.status,
				heading:     m.heading,
				message:     m.message,
				bannerClass: m.bannerClass,
				errorKind:   m.errorKind,
				actionLabel: m.actionLabel,
			}
		}
	}

	return animeErrorViewSpec{
		status:      http.StatusInternalServerError,
		heading:     "Ошибка обработки аниме",
		message:     "Не удалось выполнить обработку аниме-загрузки. Подробности сохранены в журнале.",
		bannerClass: dangerBannerClass,
		actionLabel: labelBackToAnalysis,
	}
}

func applyPartialErrorViewSpec(partialErr *domain.ApplyPartialError, err error) animeErrorViewSpec {
	failedStep := strings.TrimSpace(partialErr.FailedStepLabel)
	if failedStep == "" {
		failedStep = applyFailureStageLabel(partialErr.FailedStage)
	}

	executed := toAnimeResultStepViews(partialErr.ExecutedSteps)
	remaining := toAnimeResultStepViews(partialErr.RemainingSteps)

	if partialErr.ExternalSucceeded || errors.Is(err, domain.ErrApplyHistorySaveFailed) {
		return animeErrorViewSpec{
			status:      http.StatusInternalServerError,
			heading:     "Ошибка сохранения истории",
			message:     "Внешние изменения в qBittorrent и на файловой системе выполнены успешно, но сохранить запись в историю не удалось. Полная сохранность результата не подтверждена — проверьте базу данных и состояние загрузки без повторного переименования.",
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
	if isQBittorrentUnavailableError(partialErr.Cause) || isQBittorrentUnavailableError(err) {
		status = http.StatusServiceUnavailable
		message = "Во время выполнения шагов qBittorrent стал недоступен. Оставшиеся шаги прерваны, а успешное завершение в историю не записано."
	}

	return animeErrorViewSpec{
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

func animeSentinelErrorMappings() []animeSentinelErrorMapping {
	const headingNotStarted = "Обработка не запущена"

	return []animeSentinelErrorMapping{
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
			message:     "Внешние изменения в qBittorrent и на файловой системе выполнены, но сохранить запись в историю не удалось. Проверьте базу данных и состояние загрузки.",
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
			target:      domain.ErrApplyQBittorrentUnavailable,
			status:      http.StatusServiceUnavailable,
			heading:     "qBittorrent недоступен",
			message:     "Не удалось подключиться к qBittorrent для обработки аниме. Проверьте доступность клиента и авторизацию, затем повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcQBittorrentUnavailable,
			status:      http.StatusServiceUnavailable,
			heading:     "qBittorrent недоступен",
			message:     "Не удалось подключиться к qBittorrent для обработки аниме. Проверьте доступность клиента и авторизацию, затем повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyDownloadNotFound,
			status:      http.StatusNotFound,
			heading:     "Загрузка не найдена",
			message:     "Выбранная аниме-загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcDownloadNotFound,
			status:      http.StatusNotFound,
			heading:     "Загрузка не найдена",
			message:     "Выбранная аниме-загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcAlreadyActive,
			status:      http.StatusConflict,
			heading:     "Переупаковка уже выполняется",
			message:     "Фоновая переупаковка для этой загрузки уже выполняется. Дождитесь её завершения в списке загрузок.",
			bannerClass: warningTagClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcSourcePathMissing,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "В qBittorrent не указан исходный каталог загрузки. Проверьте настройки загрузки в qBittorrent и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrApplyTargetCategoryNotSet,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "В qBittorrent не задан путь сохранения целевой категории после обогащения. Укажите каталог категории в настройках qBittorrent и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcTargetCategoryNotSet,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "В qBittorrent не задан путь сохранения целевой категории после обогащения. Укажите каталог категории в настройках qBittorrent и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcTargetOverlapsSource,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "Целевой каталог медиатеки совпадает с исходным каталогом загрузки или вложен в него. Настройте раздельные каталоги для сырых загрузок и медиатеки Jellyfin в qBittorrent.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcMKVMergeUnavailable,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "Утилита mkvmerge не найдена или недоступна для запуска. Установите MKVToolNix или выберите стратегию flat-rename.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcInsufficientDiskSpace,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "На диске целевой медиатеки недостаточно свободного места для переупаковки. Освободите место и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcInsufficientInodes,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "На томе целевой медиатеки недостаточно свободных индексных дескрипторов (inode) для создания файлов. Освободите файловые узлы и повторите попытку.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcNoRetryPlan,
			status:      http.StatusUnprocessableEntity,
			heading:     "План переупаковки не найден",
			message:     "Сохранённый план переупаковки для повторного запуска не найден. Откройте загрузку на экране анализа и подтвердите план заново.",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
		{
			target:      domain.ErrAnimeProcInvalidStrategy,
			status:      http.StatusUnprocessableEntity,
			heading:     headingNotStarted,
			message:     "Выбрана неподдерживаемая стратегия обработки аниме. Вернитесь к анализу и выберите flat-rename или переупаковку (remux).",
			bannerClass: dangerBannerClass,
			actionLabel: labelBackToAnalysis,
		},
	}
}

func toAnimeResultStepViews(steps []domain.ApplyExecutedStep) []animeResultStepView {
	if len(steps) == 0 {
		return nil
	}
	out := make([]animeResultStepView, 0, len(steps))
	for i := range steps {
		s := &steps[i]
		out = append(out, animeResultStepView{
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
		return "Переименование"
	case domain.ApplyStepKindCategory:
		return "Категория"
	case domain.ApplyStepKindIgnore:
		return "Файл .ignore"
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
