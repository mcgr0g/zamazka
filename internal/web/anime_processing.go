package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/anime_result.html
var animeResultTemplateSource string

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

type animeResultViewData struct {
	StylesheetURL       string
	BackURL             string
	DownloadsURL        string
	AnalysisURL         string
	ApplyActionURL      string
	ErrorHeading        string
	ErrorMessage        string
	ErrorBannerClass    string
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
	data := h.buildAnimeResultViewData(&result, true, analysisReq)
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
}

func (h *appHandler) executeAnimeRetry(w http.ResponseWriter, r *http.Request, hash string) {
	result, err := h.animeProcessing.RetryAnimeRemux(r.Context(), hash)
	if err != nil {
		h.renderAnimeProcessError(w, r, hash, false, err)
		return
	}

	status := animeProcessSuccessStatus(result.State)
	data := h.buildAnimeResultViewData(&result, false, nil)
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
}

func animeProcessSuccessStatus(state domain.AnimeProcessState) int {
	if state == domain.AnimeProcessStateStarted {
		return http.StatusAccepted
	}
	return http.StatusOK
}

func (h *appHandler) renderAnimeProcessError(w http.ResponseWriter, r *http.Request, hash string, fromAnalysis bool, err error) {
	status, heading, msg, bannerClass := animeProcessErrorResponse(err)
	if status == http.StatusInternalServerError {
		h.logger.Error("anime processing failed", "hash", hash, "err", err)
	}

	downloadsURL := h.downloadsListURL(domain.CategoryAnime)
	var analysisURL string
	if hash != "" && !errors.Is(err, domain.ErrAnimeProcDownloadNotFound) {
		analysisURL = h.animeAnalysisURL(hash)
	}

	backURL := downloadsURL
	if fromAnalysis && analysisURL != "" {
		backURL = analysisURL
	}

	data := animeResultViewData{
		StylesheetURL:    h.prefix + staticBulmaSuffix,
		BackURL:          backURL,
		DownloadsURL:     downloadsURL,
		AnalysisURL:      analysisURL,
		ErrorHeading:     heading,
		ErrorMessage:     msg,
		ErrorBannerClass: bannerClass,
		TorrentHash:      hash,
	}
	h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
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
	case "ignore":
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

func animeProcessErrorResponse(err error) (status int, heading, message, bannerClass string) {
	const headingNotStarted = "Обработка не запущена"

	switch {
	case errors.Is(err, domain.ErrAnimeProcQBittorrentUnavailable):
		return http.StatusServiceUnavailable,
			"qBittorrent недоступен",
			"Не удалось подключиться к qBittorrent для обработки аниме. Проверьте доступность клиента и авторизацию, затем повторите попытку.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcDownloadNotFound):
		return http.StatusNotFound,
			"Загрузка не найдена",
			"Выбранная аниме-загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcAlreadyActive):
		return http.StatusConflict,
			"Переупаковка уже выполняется",
			"Фоновая переупаковка для этой загрузки уже выполняется. Дождитесь её завершения в списке загрузок.",
			warningTagClass
	case errors.Is(err, domain.ErrAnimeProcSourcePathMissing):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"В qBittorrent не указан исходный каталог загрузки. Проверьте настройки загрузки в qBittorrent и повторите попытку.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcTargetCategoryNotSet):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"В qBittorrent не задан путь сохранения целевой категории после обогащения. Укажите каталог категории в настройках qBittorrent и повторите попытку.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcTargetOverlapsSource):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"Целевой каталог медиатеки совпадает с исходным каталогом загрузки или вложен в него. Настройте раздельные каталоги для сырых загрузок и медиатеки Jellyfin в qBittorrent.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcMKVMergeUnavailable):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"Утилита mkvmerge не найдена или недоступна для запуска. Установите MKVToolNix или выберите стратегию flat-rename.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcInsufficientDiskSpace):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"На диске целевой медиатеки недостаточно свободного места для переупаковки. Освободите место и повторите попытку.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcInsufficientInodes):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"На томе целевой медиатеки недостаточно свободных индексных дескрипторов (inode) для создания файлов. Освободите файловые узлы и повторите попытку.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcNoRetryPlan):
		return http.StatusUnprocessableEntity,
			"План переупаковки не найден",
			"Сохранённый план переупаковки для повторного запуска не найден. Откройте загрузку на экране анализа и подтвердите план заново.",
			dangerBannerClass
	case errors.Is(err, domain.ErrAnimeProcInvalidStrategy):
		return http.StatusUnprocessableEntity,
			headingNotStarted,
			"Выбрана неподдерживаемая стратегия обработки аниме. Вернитесь к анализу и выберите flat-rename или переупаковку (remux).",
			dangerBannerClass
	default:
		return http.StatusInternalServerError,
			"Ошибка обработки аниме",
			"Не удалось выполнить обработку аниме-загрузки. Подробности сохранены в журнале.",
			dangerBannerClass
	}
}
