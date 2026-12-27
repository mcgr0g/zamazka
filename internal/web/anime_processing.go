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

type animeResultOpView struct {
	KindLabel  string
	MetaLabel  string
	SourcePath string
	TargetPath string
	ReuseReady bool
}

type animeResultViewData struct {
	StylesheetURL       string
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
	TorrentHash         string
	Title               string
	SeasonCode          string
	StrategyCode        string
	StrategyLabel       string
	IsRemux             bool
	IsDryRun            bool
	IsStarted           bool
	IsStageReset        bool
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
	HiddenFields        []resultHiddenField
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

func (h *appHandler) buildRedownloadAnimeResultViewData(
	res *domain.AnimeProcessResult,
	replace *domain.HistoryReplaceTarget,
	planJSON, backURL string,
) animeResultViewData {
	data := h.buildAnimeResultViewData(res, false, nil, nil)
	data.ApplyActionURL = h.prefix + redownloadApplySuffix
	if strings.TrimSpace(backURL) != "" {
		data.BackURL = backURL
	}
	if data.IsDryRun {
		data.HiddenFields = buildRedownloadAnimeHiddenFields(replace, planJSON)
	}
	return data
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
	isStageReset := !isDryRun && res.State == domain.AnimeProcessStateRemuxStageReset
	isCompleted := !isDryRun && res.State == domain.AnimeProcessStateCompleted
	var historyURL string
	if isCompleted && strings.TrimSpace(res.HistoryID) != "" {
		historyURL = h.historyDetailURL(domain.HistoryKey{ContentType: domain.CategoryAnime, ID: strings.TrimSpace(res.HistoryID)})
	}

	var hiddenFields []resultHiddenField
	if isDryRun {
		if rawPlan := marshalAnimePlanJSON(plan, h.logger); rawPlan != "" {
			hiddenFields = append(hiddenFields, resultHiddenField{
				Name:  "plan_json",
				Value: rawPlan,
			})
		} else {
			hiddenFields = buildAnimeDryRunHiddenFields(analysisReq)
		}
	}

	return animeResultViewData{
		StylesheetURL:       h.prefix + staticBulmaSuffix,
		BackURL:             backURL,
		DownloadsURL:        downloadsURL,
		HistoryURL:          historyURL,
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
		IsStageReset:        isStageReset,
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
		return stepKindLabelIgnore
	case "font":
		return "Шрифт"
	default:
		return kind
	}
}

func buildAnimeDryRunHiddenFields(req *domain.AnimeAnalysisRequest) []resultHiddenField {
	if req == nil {
		return nil
	}

	manualVal := "0"
	if req.ManualSubmitted {
		manualVal = "1"
	}

	fields := []resultHiddenField{
		{Name: "manual", Value: manualVal},
		{Name: "pattern", Value: req.Pattern},
		{Name: "title", Value: req.Title},
		{Name: "season", Value: req.Season},
	}

	fields = appendAnimeGroupHiddenFields(fields, "voice_group", req.VoiceGroups)
	fields = appendAnimeGroupHiddenFields(fields, "sub_group", req.SubtitleGroups)

	for i, sel := range req.EpisodeSelections {
		fields = append(fields, resultHiddenField{
			Name:  fmt.Sprintf("ep_num_%d", i),
			Value: strconv.Itoa(sel.EpisodeNumber),
		})
		for j, v := range sel.Videos {
			fields = append(fields,
				resultHiddenField{
					Name:  fmt.Sprintf("ep_%d_path_%d", i, j),
					Value: v.Path,
				},
				resultHiddenField{
					Name:  fmt.Sprintf("ep_%d_role_%d", i, j),
					Value: string(v.Role),
				},
			)
		}
	}

	return fields
}

func appendAnimeGroupHiddenFields(
	fields []resultHiddenField,
	prefix string,
	groups []domain.AnimeGroupPreference,
) []resultHiddenField {
	for i, g := range groups {
		enabledVal := "0"
		if g.Enabled {
			enabledVal = "1"
		}
		fields = append(fields,
			resultHiddenField{Name: fmt.Sprintf("%s_name_%d", prefix, i), Value: g.Name},
			resultHiddenField{Name: fmt.Sprintf("%s_enabled_%d", prefix, i), Value: enabledVal},
			resultHiddenField{Name: fmt.Sprintf("%s_order_%d", prefix, i), Value: strconv.Itoa(g.Order)},
		)
	}
	return fields
}

func animeProcessErrorResponse(err error) applyErrorViewSpec {
	var partialErr *domain.ApplyPartialError
	if errors.As(err, &partialErr) {
		return applyPartialErrorViewSpec(
			partialErr,
			err,
			"Внешние изменения в qBittorrent и на файловой системе выполнены успешно, но сохранить запись в историю не удалось. Полная сохранность результата не подтверждена — проверьте базу данных и состояние загрузки без повторного переименования.",
		)
	}

	if spec, ok := matchSentinelErrorSpec(err, animeSentinelErrorMappings()); ok {
		return spec
	}
	if spec, ok := matchSentinelErrorSpec(err, commonApplySentinelMappings()); ok {
		return spec
	}

	return applyErrorViewSpec{
		status:      http.StatusInternalServerError,
		heading:     "Ошибка обработки аниме",
		message:     "Не удалось выполнить обработку аниме-загрузки. Подробности сохранены в журнале.",
		bannerClass: dangerBannerClass,
		actionLabel: labelBackToAnalysis,
	}
}

func animeSentinelErrorMappings() []applySentinelErrorMapping {
	const headingNotStarted = "Обработка не запущена"

	return []applySentinelErrorMapping{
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
			target:      domain.ErrHistoryRemuxStageConflict,
			status:      http.StatusConflict,
			heading:     "Ожидает финализации",
			message:     "Для этой загрузки уже подготовлена финализация переупаковки или её состояние изменилось. Откройте «Загрузки → Аниме» и завершите или повторите финализацию.",
			bannerClass: warningTagClass,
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
			target:      domain.ErrAnimeProcTargetPathConflict,
			status:      http.StatusConflict,
			heading:     "Конфликт целевых файлов",
			message:     "Целевой путь эпизода или материала extra в общем каталоге сезона уже занят другой загрузкой или существующим файлом на диске. Разведите названия/сезоны или удалите конфликтующий файл и повторите попытку.",
			bannerClass: dangerBannerClass,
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
			message:     "Целевой каталог медиатеки пересекается с исходным каталогом загрузки (совпадает или один вложен в другой). Настройте раздельные каталоги для сырых загрузок и медиатеки Jellyfin в qBittorrent.",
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
