package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/redownload.html
var redownloadTemplateSource string

const (
	redownloadSuffix      = "/redownload"
	redownloadApplySuffix = "/redownload/apply"

	ariaRoleAlert         = "alert"
	rdBadgeBadRequest     = "Ошибка запроса"
	rdHeadingBlocked      = "Перенос остановлен"
	rdHeadingNotConfirmed = "Перезагрузка не подтверждена"
	rdHeadingQBError      = "Не удалось проверить перезагрузку"
)

type redownloadErrViewSpec struct {
	status       int
	heading      string
	badge        string
	detail       string
	showRetry    bool
	showAnalysis bool
}

type redownloadMetaItem struct {
	Label string
	Value string
	Mono  bool
}

type redownloadViewData struct {
	StylesheetURL string
	BackURL       string
	DownloadsURL  string
	AnalysisURL   string
	RetryURL      string
	ApplyURL      string
	ContentType   string
	TorrentHash   string
	TorrentName   string

	IsError    bool
	IsNotReady bool
	IsBlocked  bool
	IsReady    bool

	BannerClass   string
	BannerRole    string
	BannerHeading string
	BannerBadge   string
	BannerDetail  string
	BannerAdvice  string
	ShowRetry     bool
	ShowAnalysis  bool

	DiffLines       []string
	AmbiguousTitles []string
	Warnings        []string

	PlanMeta        []redownloadMetaItem
	PlanPreview     []string
	PlanPreviewNote string
	VoiceOrder      string
	SubtitleOrder   string
	IsAnimeRemux    bool
	ApplyHint       string

	OldID            string
	OldHash          string
	ExpectedRevision string
	PlanJSON         string
}

func (h *appHandler) redownloadURL(contentType domain.DownloadCategory, hash string) string {
	return h.prefix + redownloadSuffix + "?" + url.Values{
		"type": {string(contentType)},
		"hash": {hash},
	}.Encode()
}

func (h *appHandler) handleRedownloadGet(w http.ResponseWriter, r *http.Request) {
	contentType, err := parseContentType(r.URL.Query().Get("type"), false)
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if err != nil || hash == "" {
		data := h.baseRedownloadViewData(contentType, hash)
		data.IsError = true
		data.BannerClass = dangerBannerClass
		data.BannerRole = ariaRoleAlert
		data.BannerHeading = "Некорректный запрос перезагрузки"
		data.BannerBadge = rdBadgeBadRequest
		data.BannerDetail = "Не указан тип контента или идентификатор загрузки."
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.redownload, data, "redownload")
		return
	}

	eval, err := h.redownload.Inspect(r.Context(), contentType, hash)
	if err != nil {
		h.renderRedownloadError(w, r, contentType, hash, err)
		return
	}

	data := h.buildRedownloadViewData(contentType, eval)
	h.renderTemplate(w, r, http.StatusOK, h.pages.redownload, data, "redownload")
}

func (h *appHandler) handleRedownloadApplyPost(w http.ResponseWriter, r *http.Request) {
	if err := parseAnalysisForm(w, r); err != nil {
		status := http.StatusBadRequest
		msg := "Некорректные данные формы применения перезагрузки."
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
			msg = "Размер передаваемых данных формы превышает допустимый предел (16 МиБ)."
		}
		data := h.baseRedownloadViewData("", "")
		data.IsError = true
		data.BannerClass = dangerBannerClass
		data.BannerRole = ariaRoleAlert
		data.BannerHeading = "Некорректный запрос"
		data.BannerBadge = rdBadgeBadRequest
		data.BannerDetail = msg
		h.renderTemplate(w, r, status, h.pages.redownload, data, "redownload")
		return
	}

	contentType, err := parseContentType(r.Form.Get("type"), false)
	hash := strings.TrimSpace(r.Form.Get("hash"))
	if err != nil || hash == "" {
		data := h.baseRedownloadViewData(contentType, hash)
		data.IsError = true
		data.BannerClass = dangerBannerClass
		data.BannerRole = ariaRoleAlert
		data.BannerHeading = "Некорректный запрос"
		data.BannerBadge = rdBadgeBadRequest
		data.BannerDetail = "Не указан тип контента или идентификатор загрузки."
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.redownload, data, "redownload")
		return
	}

	dryRunRaw := strings.TrimSpace(r.Form.Get("dry_run"))
	dryRun := dryRunRaw == "1" || strings.EqualFold(dryRunRaw, "true")

	outcome, err := h.redownload.Apply(r.Context(), &domain.RedownloadApplyRequest{
		ContentType:      contentType,
		TorrentHash:      hash,
		OldID:            strings.TrimSpace(r.Form.Get("old_id")),
		OldHash:          strings.TrimSpace(r.Form.Get("old_hash")),
		ExpectedRevision: domain.HistoryRevision(strings.TrimSpace(r.Form.Get("expected_revision"))),
		DryRun:           dryRun,
		PlanJSON:         r.Form.Get("plan_json"),
	})
	if err != nil {
		h.handleRedownloadApplyError(w, r, contentType, hash, err)
		return
	}

	backURL := h.redownloadURL(contentType, hash)
	if outcome.ContentType == domain.CategoryAnime && outcome.AnimeResult != nil {
		status := animeProcessSuccessStatus(outcome.AnimeResult.State)
		data := h.buildRedownloadAnimeResultViewData(outcome.AnimeResult, outcome.Replace, outcome.PlanJSON, backURL)
		h.renderTemplate(w, r, status, h.pages.animeResult, data, "anime_result")
		return
	}
	if outcome.ApplyResult != nil {
		var hidden []resultHiddenField
		if outcome.ApplyResult.DryRun || outcome.ApplyResult.State == domain.ApplyStateDryRun {
			hidden = buildRedownloadReplaceHiddenFields(contentType, hash, outcome.Replace, outcome.PlanJSON)
		}
		h.renderApplyResultWithAction(w, r, contentType, outcome.ApplyResult, hidden, h.prefix+redownloadApplySuffix, backURL)
		return
	}

	h.renderRedownloadError(w, r, contentType, hash, errors.New("empty redownload apply outcome"))
}

func (h *appHandler) handleRedownloadApplyError(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	hash string,
	err error,
) {
	if isRedownloadSpecificError(err) {
		h.renderRedownloadError(w, r, contentType, hash, err)
		return
	}
	var partialErr *domain.ApplyPartialError
	if errors.As(err, &partialErr) || isApplyOrAnimeSentinelError(err) {
		if contentType == domain.CategoryAnime {
			h.renderAnimeProcessError(w, r, hash, false, err)
			return
		}
		h.renderApplyError(w, r, contentType, hash, err)
		return
	}
	h.renderRedownloadError(w, r, contentType, hash, err)
}

func (h *appHandler) renderRedownloadError(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	hash string,
	err error,
) {
	spec := redownloadErrorSpec(err)
	if spec.status == http.StatusInternalServerError {
		h.logger.Error("redownload request failed", "content_type", contentType, "hash", hash, "err", err)
	}
	data := h.baseRedownloadViewData(contentType, hash)
	data.IsError = true
	data.BannerClass = dangerBannerClass
	if spec.status == http.StatusConflict {
		data.BannerClass = warningTagClass
	}
	data.BannerRole = ariaRoleAlert
	data.BannerHeading = spec.heading
	data.BannerBadge = spec.badge
	data.BannerDetail = spec.detail
	data.ShowRetry = spec.showRetry
	data.ShowAnalysis = spec.showAnalysis && data.AnalysisURL != ""
	h.renderTemplate(w, r, spec.status, h.pages.redownload, data, "redownload")
}

func (h *appHandler) baseRedownloadViewData(contentType domain.DownloadCategory, hash string) redownloadViewData {
	downloadsURL := h.downloadsListURL(contentType)
	var analysisURL, retryURL string
	if contentType != "" && hash != "" {
		analysisURL = h.contentAnalysisURL(contentType, hash)
		retryURL = h.redownloadURL(contentType, hash)
	}
	return redownloadViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       downloadsURL,
		DownloadsURL:  downloadsURL,
		AnalysisURL:   analysisURL,
		RetryURL:      retryURL,
		ApplyURL:      h.prefix + redownloadApplySuffix,
		ContentType:   string(contentType),
		TorrentHash:   hash,
		BannerRole:    ariaRoleStatus,
	}
}

func (h *appHandler) buildRedownloadViewData(contentType domain.DownloadCategory, eval *domain.RedownloadEvaluation) redownloadViewData {
	data := h.baseRedownloadViewData(contentType, eval.Torrent.Hash)
	data.TorrentName = nonEmptyOr(eval.Torrent.Name, eval.Torrent.Hash)
	data.DiffLines = formatRedownloadDiffLines(&eval.Diff)
	data.AmbiguousTitles = append([]string(nil), eval.AmbiguousTitles...)
	data.Warnings = append([]string(nil), eval.Warnings...)

	switch eval.Status {
	case domain.RedownloadStatusNotReady:
		data.IsNotReady = true
		data.BannerClass = warningTagClass
		data.BannerRole = ariaRoleStatus
		data.BannerHeading = "Загрузка не завершена"
		data.BannerBadge = formatProgress(eval.Torrent.Progress)
		data.BannerDetail = "Загрузка ещё скачивается или проверяется в qBittorrent. Применение перезагрузки (вручную и по расписанию) заблокировано до полного завершения скачивания."
	case domain.RedownloadStatusBlocked:
		populateBlockedRedownloadView(&data, eval)
	case domain.RedownloadStatusReady:
		h.populateReadyRedownloadView(&data, contentType, eval)
	default:
		data.IsBlocked = true
		data.ShowAnalysis = data.AnalysisURL != ""
		data.BannerClass = warningTagClass
		data.BannerRole = ariaRoleAlert
		data.BannerHeading = rdHeadingNotConfirmed
		data.BannerBadge = "Нет совпадения"
		data.BannerDetail = "Загрузка не совпадает с завершёнными записями истории. Одного совпадения каталога категории или имени папки недостаточно."
	}
	return data
}

func populateBlockedRedownloadView(data *redownloadViewData, eval *domain.RedownloadEvaluation) {
	data.IsBlocked = true
	data.ShowAnalysis = data.AnalysisURL != ""
	data.BannerClass = dangerBannerClass
	data.BannerRole = ariaRoleAlert
	data.BannerHeading = rdHeadingBlocked

	title := historyCandidateTitle(eval.Candidate)
	switch eval.BlockReason {
	case domain.BlockLiveOldTorrent:
		data.BannerBadge = "Прежняя загрузка активна"
		catHint := ""
		if strings.TrimSpace(eval.OldTorrentCat) != "" {
			catHint = fmt.Sprintf(" (категория %s)", strings.TrimSpace(eval.OldTorrentCat))
		}
		data.BannerDetail = fmt.Sprintf(
			"Прежняя связанная загрузка «%s» всё ещё существует в qBittorrent%s. Чтобы избежать конфликта имён файлов и дубликатов, перенос исправлений запрещён в обоих режимах (авто и ручном).",
			title, catHint,
		)
		data.BannerAdvice = "Удалите прежнюю загрузку в qBittorrent либо нажмите «Забыть» в её карточке истории, затем вернитесь сюда."
	case domain.BlockMovieMultipleVideos:
		data.BannerBadge = "Несколько видеофайлов"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "В загрузке фильма обнаружено более одного видеофайла — выберите основной файл в обычном анализе.")
	case domain.BlockMissingAnimeGroup:
		data.BannerBadge = "Не хватает аниме-группы"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Для нового эпизода отсутствует ранее выбранная группа озвучки или субтитров.")
	case domain.BlockRemuxTargetOverlap:
		data.BannerBadge = "Совпадение каталогов"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Каталог загрузки совпадает с каталогом целевой категории переупаковки — запись готовых файлов поверх исходника запрещена.")
	case domain.BlockPatternMismatch:
		data.BannerBadge = "Паттерн не подходит"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Прежний паттерн не разобрал часть файлов новой загрузки.")
	case domain.BlockAmbiguousMatch:
		data.BannerBadge = "Неоднозначное совпадение"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Найдено несколько подходящих записей в истории.")
	case domain.BlockInsufficientSimilarity:
		data.BannerClass = warningTagClass
		data.BannerHeading = rdHeadingNotConfirmed
		data.BannerBadge = "Мало сходства"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Имя корневой папки совпадает с историей, но состав и размеры файлов различаются слишком сильно.")
	default:
		data.BannerBadge = "Предохранитель"
		data.BannerDetail = nonEmptyOr(eval.BlockDetail, "Перенос исправлений остановлен предохранителем.")
	}
}

func (h *appHandler) populateReadyRedownloadView(
	data *redownloadViewData,
	contentType domain.DownloadCategory,
	eval *domain.RedownloadEvaluation,
) {
	data.IsReady = true
	data.ShowAnalysis = data.AnalysisURL != ""
	data.BannerClass = warningTagClass
	data.BannerRole = ariaRoleStatus
	data.BannerHeading = data.TorrentName
	data.BannerBadge = "Ручной выбор"

	if eval.Candidate != nil {
		data.OldID = eval.Candidate.Key.ID
		data.OldHash = eval.Candidate.TorrentHash
		data.ExpectedRevision = string(eval.Candidate.Revision)
	}

	title := historyCandidateTitle(eval.Candidate)
	inPlaceCat := h.matchingTargetCategory(contentType, eval.Torrent.Category)
	if inPlaceCat != "" && (eval.AnimePlan == nil || eval.AnimePlan.EffectiveStrategy() != domain.StrategyRemux) {
		data.BannerDetail = fmt.Sprintf(
			"Связано с записью истории «%s» (прежней загрузки в qBittorrent нет). Загрузка уже в целевой категории %s и завершена на 100%% — файлы будут переименованы на месте.",
			title, inPlaceCat,
		)
	} else {
		data.BannerDetail = fmt.Sprintf(
			"Связано с записью истории «%s» (прежней загрузки в qBittorrent нет). После успеха прежняя запись истории обновится новым хешем.",
			title,
		)
	}

	populateReadyPlanDetails(data, eval, inPlaceCat)
}

func populateReadyPlanDetails(data *redownloadViewData, eval *domain.RedownloadEvaluation, inPlaceCat string) {
	catLabel := nonEmptyOr(eval.Torrent.Category, "—")
	if inPlaceCat != "" {
		catLabel = inPlaceCat + " (сохраняется)"
	}

	switch {
	case eval.MoviePlan != nil:
		data.PlanMeta = []redownloadMetaItem{
			{Label: "Название и год", Value: strings.TrimSpace(eval.MoviePlan.Title + " " + eval.MoviePlan.Year)},
			{Label: "Категория", Value: catLabel, Mono: true},
			{Label: "Переименований", Value: fmt.Sprintf("%d", len(eval.MoviePlan.Changes))},
		}
		if eval.MoviePlan.TargetName != "" {
			data.PlanPreview = []string{eval.MoviePlan.TargetName}
		}
		data.ApplyHint = "Перенести название, год, версию и паттерн из истории. После успеха прежняя запись истории обновится новым хешем."
	case eval.SeriesPlan != nil:
		data.PlanMeta = []redownloadMetaItem{
			{Label: "Название и сезон", Value: strings.TrimSpace(eval.SeriesPlan.Title + " · " + eval.SeriesPlan.SeasonCode)},
			{Label: "Категория", Value: catLabel, Mono: true},
			{Label: "Переименований", Value: fmt.Sprintf("%d файлов", len(eval.SeriesPlan.Changes))},
			{Label: "Паттерн", Value: nonEmptyOr(eval.SeriesPlan.MatchedPattern, "auto"), Mono: true},
		}
		data.PlanPreview = compactPreviewLines(eval.SeriesPlan.FirstTargetName, eval.SeriesPlan.RangeSummary, eval.SeriesPlan.LastTargetName)
		data.ApplyHint = "Перенести название, сезон и паттерн из истории. После успеха прежняя запись истории обновится новым хешем."
	case eval.AnimePlan != nil:
		populateReadyAnimeDetails(data, eval, catLabel)
	}
}

func populateReadyAnimeDetails(data *redownloadViewData, eval *domain.RedownloadEvaluation, catLabel string) {
	plan := eval.AnimePlan
	strategy := plan.EffectiveStrategy()
	data.VoiceOrder = formatNumberedList(plan.SelectedVoiceGroups)
	data.SubtitleOrder = formatNumberedList(plan.SelectedSubtitleGroups)

	if strategy == domain.StrategyRemux {
		data.IsAnimeRemux = true
		data.PlanMeta = []redownloadMetaItem{
			{Label: "Название и сезон", Value: strings.TrimSpace(plan.Title + " · " + plan.SeasonCode)},
			{Label: "Стратегия", Value: "remux", Mono: true},
			{Label: "Пропустить готовые", Value: fmt.Sprintf("%d эпизодов", eval.RemuxReuseCount)},
			{Label: "Переупаковать", Value: fmt.Sprintf("%d эпизодов", eval.RemuxBuildCount)},
		}
		if eval.RemuxSizeChanged > 0 || eval.RemuxNewEpisodes > 0 {
			data.PlanPreviewNote = fmt.Sprintf(
				"Причины пересборки: изменился размер исходных файлов — %d, новых эпизодов — %d.",
				eval.RemuxSizeChanged, eval.RemuxNewEpisodes,
			)
		}
		data.ApplyHint = "Пропустить неизменившиеся готовые MKV и запустить переупаковку только для новых и изменившихся эпизодов."
		return
	}

	data.PlanMeta = []redownloadMetaItem{
		{Label: "Название и сезон", Value: strings.TrimSpace(plan.Title + " · " + plan.SeasonCode)},
		{Label: "Стратегия", Value: "flat-rename", Mono: true},
		{Label: "Категория", Value: catLabel, Mono: true},
		{Label: "Эпизодов", Value: fmt.Sprintf("%d", len(plan.Episodes))},
	}
	data.ApplyHint = "Перенести название, сезон, паттерн и порядок групп из истории с записью обновлённых файлов .ignore."
}

func (h *appHandler) matchingTargetCategory(contentType domain.DownloadCategory, current string) string {
	cur := strings.TrimSpace(current)
	if cur == "" {
		return ""
	}
	var target string
	switch contentType {
	case domain.CategorySerial:
		target = strings.TrimSpace(h.overview.SeriesCategories.AfterEnrichment)
	case domain.CategoryKino:
		target = strings.TrimSpace(h.overview.MovieCategories.AfterEnrichment)
	case domain.CategoryAnime:
		target = strings.TrimSpace(h.overview.AnimeCategories.AfterEnrichment)
	}
	if target != "" && cur == target {
		return cur
	}
	return ""
}

func formatRedownloadDiffLines(diff *domain.RedownloadFileDiff) []string {
	if diff == nil || (diff.OldFileCount == 0 && diff.NewFileCount == 0) {
		return nil
	}
	summary := fmt.Sprintf("Файлов: %d → %d", diff.OldFileCount, diff.NewFileCount)
	if diff.AddedCount > 0 {
		summary += fmt.Sprintf(" (+%d новых)", diff.AddedCount)
	}
	if diff.RemovedCount > 0 {
		summary += fmt.Sprintf(" (-%d удалено)", diff.RemovedCount)
	}
	lines := []string{summary}
	if diff.SizeChangedCount > 0 {
		lines = append(lines, fmt.Sprintf("Изменился размер: %d", diff.SizeChangedCount))
	}
	if diff.RenamedCount > 0 {
		lines = append(lines, fmt.Sprintf("Переименовано: %d", diff.RenamedCount))
	}
	lines = append(lines, fmt.Sprintf("Без изменений: %d", diff.UnchangedCount))
	return lines
}

func compactPreviewLines(first, mid, last string) []string {
	var out []string
	if strings.TrimSpace(first) != "" {
		out = append(out, first)
	}
	if strings.TrimSpace(mid) != "" && first != last {
		out = append(out, mid)
	}
	if strings.TrimSpace(last) != "" && last != first {
		out = append(out, last)
	}
	return out
}

func formatNumberedList(items []string) string {
	var parts []string
	for i, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			parts = append(parts, fmt.Sprintf("%d. %s", i+1, trimmed))
		}
	}
	return strings.Join(parts, " · ")
}

func historyCandidateTitle(cand *domain.RedownloadHistoryCandidate) string {
	if cand == nil {
		return ""
	}
	title := nonEmptyOr(cand.Title, cand.Fact.Summary.Title)
	sub := strings.TrimSpace(cand.Fact.Summary.Subtitle)
	if sub == "" && cand.Key.ContentType == domain.CategoryKino {
		sub = strings.TrimSpace(cand.Year)
	}
	if sub != "" {
		return title + " · " + sub
	}
	return title
}

func buildRedownloadReplaceHiddenFields(
	contentType domain.DownloadCategory,
	hash string,
	replace *domain.HistoryReplaceTarget,
	planJSON string,
) []resultHiddenField {
	fields := []resultHiddenField{
		{Name: "type", Value: string(contentType)},
		{Name: "hash", Value: hash},
	}
	return append(fields, buildRedownloadAnimeHiddenFields(replace, planJSON)...)
}

// buildRedownloadAnimeHiddenFields формирует только поля замены и снимка плана без type/hash/strategy,
// так как шаблон anime_result.html уже содержит эти три скрытых поля.
func buildRedownloadAnimeHiddenFields(replace *domain.HistoryReplaceTarget, planJSON string) []resultHiddenField {
	var fields []resultHiddenField
	if replace != nil {
		fields = append(fields,
			resultHiddenField{Name: "old_id", Value: replace.Key.ID},
			resultHiddenField{Name: "old_hash", Value: replace.OldHash},
			resultHiddenField{Name: "expected_revision", Value: string(replace.ExpectedRevision)},
		)
	}
	if strings.TrimSpace(planJSON) != "" {
		fields = append(fields, resultHiddenField{Name: "plan_json", Value: planJSON})
	}
	return fields
}

func isRedownloadSpecificError(err error) bool {
	return errors.Is(err, domain.ErrRedownloadNotFound) ||
		errors.Is(err, domain.ErrRedownloadNotReady) ||
		errors.Is(err, domain.ErrRedownloadBlocked) ||
		errors.Is(err, domain.ErrRedownloadNoMatch) ||
		errors.Is(err, domain.ErrRedownloadSnapshotMismatch) ||
		errors.Is(err, domain.ErrApplySnapshotMismatch) ||
		errors.Is(err, domain.ErrRedownloadRevisionConflict) ||
		errors.Is(err, domain.ErrHistoryRevisionConflict) ||
		errors.Is(err, domain.ErrRedownloadQBUnavailable) ||
		errors.Is(err, domain.ErrRedownloadQBAuthFailed) ||
		errors.Is(err, domain.ErrRedownloadQBRejected) ||
		errors.Is(err, domain.ErrRedownloadQBTimeout)
}

func isApplyOrAnimeSentinelError(err error) bool {
	if _, ok := matchSentinelErrorSpec(err, commonApplySentinelMappings()); ok {
		return true
	}
	_, ok := matchSentinelErrorSpec(err, animeSentinelErrorMappings())
	return ok
}

func redownloadErrorSpec(err error) redownloadErrViewSpec {
	switch {
	case errors.Is(err, domain.ErrRedownloadNotFound):
		return redownloadErrViewSpec{
			status:  http.StatusNotFound,
			heading: "Загрузка не найдена",
			badge:   "Не найдено",
			detail:  "Загрузка не найдена среди ожидающих или подтверждённых перезагрузок. Обновите список загрузок.",
		}
	case errors.Is(err, domain.ErrRedownloadSnapshotMismatch), errors.Is(err, domain.ErrApplySnapshotMismatch):
		return redownloadErrViewSpec{
			status:       http.StatusConflict,
			heading:      "Файлы изменились",
			badge:        "Конфликт снимка",
			detail:       "Состав или размеры файлов загрузки изменились с момента проверки. Повторите проверку или откройте обычный анализ.",
			showRetry:    true,
			showAnalysis: true,
		}
	case errors.Is(err, domain.ErrRedownloadRevisionConflict), errors.Is(err, domain.ErrHistoryRevisionConflict):
		return redownloadErrViewSpec{
			status:    http.StatusConflict,
			heading:   "История обновилась",
			badge:     "Конфликт ревизии",
			detail:    "Связанная запись истории была изменена. Вернитесь к списку загрузок и повторите проверку.",
			showRetry: true,
		}
	case errors.Is(err, domain.ErrRedownloadBlocked):
		return redownloadErrViewSpec{
			status:       http.StatusConflict,
			heading:      rdHeadingBlocked,
			badge:        "Предохранитель",
			detail:       "Повторная проверка остановила перенос исправлений (например, активна прежняя загрузка или не сработал паттерн). Вернитесь к экрану перезагрузки или откройте обычный анализ.",
			showRetry:    true,
			showAnalysis: true,
		}
	case errors.Is(err, domain.ErrRedownloadNotReady):
		return redownloadErrViewSpec{
			status:    http.StatusConflict,
			heading:   "Загрузка не завершена",
			badge:     "Не готова",
			detail:    "Загрузка ещё не скачана полностью или находится в состоянии проверки. Дождитесь 100% завершения.",
			showRetry: true,
		}
	case errors.Is(err, domain.ErrRedownloadNoMatch):
		return redownloadErrViewSpec{
			status:       http.StatusConflict,
			heading:      rdHeadingNotConfirmed,
			badge:        "Нет совпадения",
			detail:       "Подходящая запись истории больше не найдена. Вы можете открыть обычный анализ загрузки.",
			showAnalysis: true,
		}
	case errors.Is(err, domain.ErrRedownloadQBTimeout):
		return redownloadErrViewSpec{
			status:    http.StatusGatewayTimeout,
			heading:   rdHeadingQBError,
			badge:     "Ошибка qBittorrent",
			detail:    "qBittorrent недоступен (таймаут запроса). Проверка прервана без изменений в qBittorrent, на диске и в истории.",
			showRetry: true,
		}
	case errors.Is(err, domain.ErrRedownloadQBAuthFailed):
		return redownloadErrViewSpec{
			status:    http.StatusServiceUnavailable,
			heading:   rdHeadingQBError,
			badge:     "Ошибка авторизации",
			detail:    "Требуется повторная авторизация в qBittorrent. Проверка прервана без изменений в qBittorrent, на диске и в истории.",
			showRetry: true,
		}
	case errors.Is(err, domain.ErrRedownloadQBRejected):
		return redownloadErrViewSpec{
			status:    http.StatusBadGateway,
			heading:   rdHeadingQBError,
			badge:     "Ошибка qBittorrent",
			detail:    "qBittorrent отклонил запрос. Проверка прервана без изменений в qBittorrent, на диске и в истории.",
			showRetry: true,
		}
	case errors.Is(err, domain.ErrRedownloadQBUnavailable):
		return redownloadErrViewSpec{
			status:    http.StatusServiceUnavailable,
			heading:   rdHeadingQBError,
			badge:     "Ошибка qBittorrent",
			detail:    "qBittorrent недоступен. Проверка прервана без изменений в qBittorrent, на диске и в истории.",
			showRetry: true,
		}
	default:
		return redownloadErrViewSpec{
			status:    http.StatusInternalServerError,
			heading:   "Не удалось обработать перезагрузку",
			badge:     "Внутренняя ошибка",
			detail:    "Произошла ошибка при обработке перезагрузки. Подробности записаны в журнал.",
			showRetry: true,
		}
	}
}
