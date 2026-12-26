package web

import (
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/series_analysis.html
var seriesAnalysisTemplateSource string

type seriesPlaceholderView struct {
	Token       string
	Description string
}

type seriesFileView struct {
	Index     int
	Path      string
	SizeLabel string
	RoleLabel string
	IsMain    bool
}

type seriesEpisodeGroupView struct {
	Index         int
	EpisodeNumber int
	EpisodeCode   string
	TargetName    string
	HasConflict   bool
	Videos        []seriesFileView
}

type seriesRenameChangeView struct {
	Index         int
	EpisodeNumber int
	SourcePath    string
	TargetPath    string
	TargetName    string
}

type seriesAnalysisViewData struct {
	StylesheetURL         string
	BackURL               string
	RetryURL              string
	FormActionURL         string
	ApplyActionURL        string
	SnapshotURL           string
	ErrorMessage          string
	CanRetry              bool
	TorrentHash           string
	TorrentName           string
	Category              string
	TotalSizeLabel        string
	TotalFiles            int
	IsIncomplete          bool
	IsSuccess             bool
	IsConflicts           bool
	MatchedStrategyName   string
	MatchedPattern        string
	EditablePattern       string
	ManualSubmitted       bool
	SampleFile            string
	Title                 string
	Season                string
	SeasonCode            string
	Warnings              []string
	Conflicts             []string
	ValidationError       string
	HasConflictsSection   bool
	ConflictGroups        []seriesEpisodeGroupView
	MissingEpisodes       []int
	MissingEpisodesLabel  string
	UnrecognizedVideos    []seriesFileView
	AllFiles              []seriesFileView
	Placeholders          []seriesPlaceholderView
	HasPlan               bool
	PlanTitle             string
	PlanSeason            string
	PlanSeasonCode        string
	PlanMode              string
	PlanMatchedPattern    string
	PlanDetectedParts     []string
	PlanSnapshotJSON      string
	PlanFirstTargetName   string
	PlanLastTargetName    string
	PlanRangeSummary      string
	PlanPartialAssembly   bool
	PlanChangesCount      int
	PlanChanges           []seriesRenameChangeView
	PlanSkippedFiles      []string
	PlanUnavailableReason string
	ExternalLookup        externalLookupBlockView
}

func (h *appHandler) handleSeriesAnalysisGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.seriesAnalysis == nil {
		h.renderSeriesUnavailableHandoff(w, r)
		return
	}

	req := domain.SeriesAnalysisRequest{
		TorrentHash: hash,
	}
	res, err := h.seriesAnalysis.AnalyzeSeries(r.Context(), req)
	if err != nil {
		h.renderSeriesAnalysisError(w, r, hash, err)
		return
	}

	data := h.buildSeriesAnalysisViewData(&res, "")
	h.renderTemplate(w, r, http.StatusOK, h.pages.seriesAnalysis, data, "series_analysis")
}

func (h *appHandler) handleSeriesAnalysisPost(w http.ResponseWriter, r *http.Request, hash string) {
	if h.seriesAnalysis == nil {
		h.renderSeriesUnavailableHandoff(w, r)
		return
	}

	lookupReturn := isLookupReturnPost(r)
	req := buildSeriesAnalysisRequestFromPost(r, hash, resolveSeriesPostManualSubmitted(r))
	res, err := h.seriesAnalysis.AnalyzeSeries(r.Context(), req)
	if err != nil {
		if validationMsg := seriesValidationMessage(err); validationMsg != "" {
			h.renderSeriesValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderSeriesAnalysisError(w, r, hash, err)
		return
	}

	if lookupReturn && res.State == domain.SeriesAnalysisStateUnrecognized {
		overlaySeriesFormMeta(r, req.Title, req.Season, &res.Title, &res.Season)
	}

	data := h.buildSeriesAnalysisViewData(&res, "")
	data.ManualSubmitted = req.ManualSubmitted
	data.SnapshotURL = h.seriesSnapshotURLForRequest(&req)
	if lookupReturn {
		applyEpisodeSelectionsToViewData(&data, req.EpisodeSelections)
	}
	h.renderTemplate(w, r, http.StatusOK, h.pages.seriesAnalysis, data, "series_analysis")
}

func overlaySeriesFormMeta(r *http.Request, reqTitle, reqSeason string, dstTitle, dstSeason *string) {
	if r.PostForm.Has(lookupTitleFormField) {
		*dstTitle = strings.TrimSpace(reqTitle)
	}
	if r.PostForm.Has("season") {
		*dstSeason = strings.TrimSpace(reqSeason)
	}
}

func (h *appHandler) handleSeriesSnapshotGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.seriesAnalysis == nil {
		h.renderSeriesUnavailableHandoff(w, r)
		return
	}

	snap, err := h.seriesAnalysis.BuildSeriesSnapshot(r.Context(), buildSeriesSnapshotRequest(r, hash))
	if err != nil {
		h.renderSeriesAnalysisError(w, r, hash, err)
		return
	}

	h.writeSnapshotJSON(w, r, hash, snap, "series")
}

func (h *appHandler) handleSeriesApplyPost(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PostForm.Get("hash"))
	changes, ok := parseSeriesRenameChangesFromPost(r)
	if !ok || hash == "" || len(changes) == 0 {
		h.renderSeriesApplyBadRequest(w, r, hash, "Для подтверждения плана не хватает данных переименования сериала.")
		return
	}

	mode, modeOK := parseProcessMode(r.PostForm.Get("mode"))
	if !modeOK {
		h.renderSeriesApplyBadRequest(w, r, hash, "Указан некорректный режим обработки плана. Повторите анализ загрузки.")
		return
	}

	snap, snapErr := parseInputSnapshotJSON(r.PostForm.Get("snapshot_json"))
	if snapErr != nil {
		h.renderSeriesApplyBadRequest(w, r, hash, "Некорректный снимок входных файлов в форме подтверждения. Повторите анализ загрузки.")
		return
	}

	var missingEpisodes []int
	for _, raw := range r.PostForm["missing_ep"] {
		if ep, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
			missingEpisodes = append(missingEpisodes, ep)
		}
	}

	plan := domain.SeriesRenamePlan{
		TorrentHash:     hash,
		Title:           strings.TrimSpace(r.PostForm.Get("title")),
		Season:          strings.TrimSpace(r.PostForm.Get("season")),
		SeasonCode:      strings.TrimSpace(r.PostForm.Get("season_code")),
		Mode:            mode,
		MatchedPattern:  strings.TrimSpace(r.PostForm.Get("matched_pattern")),
		DetectedParts:   r.PostForm["detected_parts"],
		FirstTargetName: strings.TrimSpace(r.PostForm.Get("first_target_name")),
		LastTargetName:  strings.TrimSpace(r.PostForm.Get("last_target_name")),
		RangeSummary:    strings.TrimSpace(r.PostForm.Get("range_summary")),
		PartialAssembly: strings.TrimSpace(r.PostForm.Get("partial_assembly")) == "1",
		MissingEpisodes: missingEpisodes,
		Snapshot:        snap,
		Changes:         changes,
		SkippedFiles:    r.PostForm["skipped"],
	}

	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"

	if h.seriesApplyHandler != nil {
		h.seriesApplyHandler(w, r, plan, dryRun)
		return
	}
	if h.applyProcessing != nil {
		h.executeSeriesApply(w, r, &plan, dryRun)
		return
	}

	h.renderApplyUnavailableHandoff(
		w,
		r,
		h.seriesAnalysisURL(hash),
		dryRun,
		"Подготовленный план переименования сериала передан корректно, но выполнение переименования будет подключено на этапе apply-processing.",
		"Запрос пробного запуска (DryRun) по подготовленному плану сериала передан корректно, но проверка без изменений будет подключена на этапе apply-processing.",
		"Диапазон имён Jellyfin",
		plan.RangeSummary,
	)
}

func (h *appHandler) renderSeriesApplyBadRequest(w http.ResponseWriter, r *http.Request, hash, message string) {
	if h.applyProcessing != nil && h.seriesApplyHandler == nil {
		h.renderApplyBadRequest(w, r, domain.CategorySerial, hash, message)
		return
	}
	h.renderSeriesAnalysisBadRequest(w, r, message)
}

func (h *appHandler) renderSeriesValidationError(w http.ResponseWriter, r *http.Request, req *domain.SeriesAnalysisRequest, validationMsg string) {
	reanalyzeReq := domain.SeriesAnalysisRequest{
		TorrentHash: req.TorrentHash,
		Title:       req.Title,
		Season:      req.Season,
	}
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) != "" {
		reanalyzeReq.ManualSubmitted = true
		reanalyzeReq.Pattern = req.Pattern
	}

	res, err := h.seriesAnalysis.AnalyzeSeries(r.Context(), reanalyzeReq)
	if err != nil {
		h.renderSeriesAnalysisError(w, r, req.TorrentHash, err)
		return
	}

	if req.ManualSubmitted {
		res.EditablePattern = strings.TrimSpace(req.Pattern)
	}
	if v := strings.TrimSpace(req.Title); v != "" {
		res.Title = v
	}
	if v := strings.TrimSpace(req.Season); v != "" {
		res.Season = v
	}

	data := h.buildSeriesAnalysisViewData(&res, validationMsg)
	data.HasPlan = false
	data.ManualSubmitted = req.ManualSubmitted && (strings.TrimSpace(req.Pattern) != "" || !r.PostForm.Has("manual") || strings.TrimSpace(r.PostForm.Get("manual")) == "1")
	data.SnapshotURL = h.seriesSnapshotURLForRequest(&reanalyzeReq)
	applyEpisodeSelectionsToViewData(&data, req.EpisodeSelections)
	h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.seriesAnalysis, data, "series_analysis")
}

func (h *appHandler) renderSeriesAnalysisBadRequest(w http.ResponseWriter, r *http.Request, message string) {
	data := seriesAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategorySerial),
		ErrorMessage:  message,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.seriesAnalysis, data, "series_analysis")
}

func (h *appHandler) renderSeriesAnalysisError(w http.ResponseWriter, r *http.Request, hash string, err error) {
	status := http.StatusServiceUnavailable
	msg := "Не удалось подключиться к qBittorrent для анализа сериала. Проверьте доступность клиента и повторите попытку."
	canRetry := true

	if errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
		status = http.StatusNotFound
		msg = "Выбранная загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
		canRetry = false
	} else if errors.Is(err, domain.ErrAnalysisQBittorrentRejected) {
		status = http.StatusBadGateway
		msg = "qBittorrent отклонил запрос данных сериала. Проверьте настройки клиента и журнал приложения."
	}

	data := seriesAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategorySerial),
		RetryURL:      h.seriesAnalysisURL(hash),
		ErrorMessage:  msg,
		CanRetry:      canRetry,
		TorrentHash:   hash,
	}
	h.renderTemplate(w, r, status, h.pages.seriesAnalysis, data, "series_analysis")
}

func (h *appHandler) renderSeriesUnavailableHandoff(w http.ResponseWriter, r *http.Request) {
	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategorySerial),
		HeaderTitle:   "Анализ сериала",
		Heading:       "Экран анализа ещё не подключён",
		Message:       "Сервис анализа сериалов не передан в веб-обработчик.",
		DetailLabel:   "Тип контента",
		DetailValue:   contentTypeLabel(domain.CategorySerial),
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) buildSeriesAnalysisViewData(res *domain.SeriesAnalysisResult, validationErr string) seriesAnalysisViewData {
	conflictGroups := make([]seriesEpisodeGroupView, 0)
	for _, g := range res.EpisodeGroups {
		if !g.HasConflict && len(g.Videos) <= 1 {
			continue
		}
		videos := make([]seriesFileView, 0, len(g.Videos))
		for j, v := range g.Videos {
			isMain := v.Role == domain.SeriesFileRoleMain
			if g.SelectedFile != "" {
				isMain = v.Path == g.SelectedFile
			}
			videos = append(videos, seriesFileView{
				Index:     j,
				Path:      v.Path,
				SizeLabel: formatSize(v.Size),
				RoleLabel: seriesRoleLabel(v.Role),
				IsMain:    isMain,
			})
		}
		conflictGroups = append(conflictGroups, seriesEpisodeGroupView{
			Index:         len(conflictGroups),
			EpisodeNumber: g.EpisodeNumber,
			EpisodeCode:   g.EpisodeCode,
			TargetName:    g.TargetName,
			HasConflict:   g.HasConflict,
			Videos:        videos,
		})
	}

	unrecognized := make([]seriesFileView, 0, len(res.UnrecognizedVideos))
	for i, f := range res.UnrecognizedVideos {
		unrecognized = append(unrecognized, seriesFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: seriesRoleLabel(f.Role),
		})
	}

	allFiles := make([]seriesFileView, 0, len(res.AllFiles))
	for i, f := range res.AllFiles {
		allFiles = append(allFiles, seriesFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: seriesRoleLabel(f.Role),
			IsMain:    f.Role == domain.SeriesFileRoleMain,
		})
	}

	data := seriesAnalysisViewData{
		StylesheetURL:         h.prefix + staticBulmaSuffix,
		BackURL:               h.downloadsListURL(domain.CategorySerial),
		RetryURL:              h.seriesAnalysisURL(res.TorrentHash),
		FormActionURL:         h.prefix + "/analysis",
		ApplyActionURL:        h.prefix + "/analysis/apply",
		SnapshotURL:           h.seriesSnapshotURL(res.TorrentHash),
		TorrentHash:           res.TorrentHash,
		TorrentName:           res.TorrentName,
		Category:              res.Category,
		TotalSizeLabel:        formatSize(res.TotalSize),
		TotalFiles:            res.TotalFiles,
		IsIncomplete:          res.IsIncomplete,
		IsSuccess:             res.State == domain.SeriesAnalysisStateSuccess,
		IsConflicts:           res.State == domain.SeriesAnalysisStateConflicts,
		MatchedStrategyName:   res.MatchedStrategyName,
		MatchedPattern:        res.MatchedPattern,
		EditablePattern:       res.EditablePattern,
		SampleFile:            res.SampleFile,
		Title:                 res.Title,
		Season:                res.Season,
		SeasonCode:            res.SeasonCode,
		Warnings:              res.Warnings,
		Conflicts:             res.Conflicts,
		ValidationError:       validationErr,
		HasConflictsSection:   len(conflictGroups) > 0 || len(res.MissingEpisodes) > 0 || len(unrecognized) > 0,
		ConflictGroups:        conflictGroups,
		MissingEpisodes:       res.MissingEpisodes,
		MissingEpisodesLabel:  formatMissingEpisodesLabel(res.MissingEpisodes, res.MissingEpisodesCount, res.MissingEpisodesTruncated),
		UnrecognizedVideos:    unrecognized,
		AllFiles:              allFiles,
		Placeholders:          defaultSeriesPlaceholders(),
		PlanTitle:             res.Title,
		PlanSeason:            res.Season,
		PlanSeasonCode:        res.SeasonCode,
		PlanMatchedPattern:    res.MatchedPattern,
		PlanUnavailableReason: res.PlanUnavailableReason,
		ExternalLookup:        h.buildExternalLookupBlock(res.Title, h.prefix+analysisLookupSuffix, lookupFilesLabelAnalysis),
	}

	if res.Plan != nil {
		h.populateSeriesPlanViewData(&data, res.Plan)
	}

	return data
}

func (h *appHandler) populateSeriesPlanViewData(data *seriesAnalysisViewData, plan *domain.SeriesRenamePlan) {
	data.HasPlan = true
	if plan.Title != "" {
		data.PlanTitle = plan.Title
	}
	if plan.Season != "" {
		data.PlanSeason = plan.Season
	}
	if plan.SeasonCode != "" {
		data.PlanSeasonCode = plan.SeasonCode
	}
	data.PlanMode = string(plan.Mode)
	if plan.MatchedPattern != "" {
		data.PlanMatchedPattern = plan.MatchedPattern
	}
	data.PlanDetectedParts = plan.DetectedParts
	data.PlanSnapshotJSON = marshalInputSnapshotJSON(&plan.Snapshot, h.logger)
	data.PlanFirstTargetName = plan.FirstTargetName
	data.PlanLastTargetName = plan.LastTargetName
	data.PlanRangeSummary = plan.RangeSummary
	data.PlanPartialAssembly = plan.PartialAssembly
	data.PlanChangesCount = len(plan.Changes)
	data.PlanSkippedFiles = plan.SkippedFiles
	data.PlanChanges = make([]seriesRenameChangeView, 0, len(plan.Changes))
	for k, ch := range plan.Changes {
		data.PlanChanges = append(data.PlanChanges, seriesRenameChangeView{
			Index:         k,
			EpisodeNumber: ch.EpisodeNumber,
			SourcePath:    ch.SourcePath,
			TargetPath:    ch.TargetPath,
			TargetName:    ch.TargetName,
		})
	}
}

func (h *appHandler) seriesAnalysisURL(hash string) string {
	return fmt.Sprintf("%s/analysis?type=%s&hash=%s", h.prefix, domain.CategorySerial, url.QueryEscape(hash))
}

func (h *appHandler) seriesSnapshotURL(hash string) string {
	return fmt.Sprintf("%s/analysis/snapshot?type=%s&hash=%s", h.prefix, domain.CategorySerial, url.QueryEscape(hash))
}

// seriesSnapshotURLForRequest добавляет к ссылке на снимок текущие ручные правки и выбор по эпизодам.
func (h *appHandler) seriesSnapshotURLForRequest(req *domain.SeriesAnalysisRequest) string {
	base := h.seriesSnapshotURL(req.TorrentHash)
	hasTitle := strings.TrimSpace(req.Title) != ""
	hasSeason := strings.TrimSpace(req.Season) != ""
	if !req.ManualSubmitted && !hasTitle && !hasSeason && len(req.EpisodeSelections) == 0 {
		return base
	}
	q := url.Values{}
	if req.ManualSubmitted {
		q.Set("manual", "1")
		q.Set("pattern", req.Pattern)
		q.Set("title", req.Title)
		q.Set("season", req.Season)
	} else {
		if hasTitle {
			q.Set("title", req.Title)
		}
		if hasSeason {
			q.Set("season", req.Season)
		}
	}
	for _, sel := range req.EpisodeSelections {
		if sel.SelectedFile != "" {
			q.Add("ep_sel", fmt.Sprintf("%d:%s", sel.EpisodeNumber, sel.SelectedFile))
			continue
		}
		for _, path := range sel.SelectedFiles {
			q.Add("ep_sel", fmt.Sprintf("%d:%s", sel.EpisodeNumber, path))
		}
	}
	return base + "&" + q.Encode()
}

// buildSeriesSnapshotRequest восстанавливает запрос анализа сериала (с ручными правками и выбором по эпизодам) для снимка.
func buildSeriesSnapshotRequest(r *http.Request, hash string) domain.SeriesAnalysisRequest {
	q := r.URL.Query()
	req := domain.SeriesAnalysisRequest{
		TorrentHash: hash,
		Title:       q.Get("title"),
		Season:      q.Get("season"),
	}
	if q.Get("manual") == "1" && strings.TrimSpace(q.Get("pattern")) != "" {
		req.ManualSubmitted = true
		req.Pattern = q.Get("pattern")
	}
	for _, raw := range q["ep_sel"] {
		parts := strings.SplitN(raw, ":", 2)
		if len(parts) != 2 {
			continue
		}
		epNum, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		req.EpisodeSelections = append(req.EpisodeSelections, domain.SeriesEpisodeSelection{
			EpisodeNumber: epNum,
			SelectedFile:  parts[1],
		})
	}
	return req
}

func resolveSeriesPostManualSubmitted(r *http.Request) bool {
	if isLookupReturnPost(r) && strings.TrimSpace(r.PostForm.Get("pattern")) == "" {
		return false
	}
	if !r.PostForm.Has("manual") {
		return true
	}
	if strings.TrimSpace(r.PostForm.Get("manual")) == "1" {
		return true
	}
	matchedPattern := strings.TrimSpace(r.PostForm.Get("matched_pattern"))
	if matchedPattern == "" {
		return true
	}
	submittedPattern := strings.TrimSpace(r.PostForm.Get("pattern"))
	return submittedPattern != matchedPattern
}

func buildSeriesAnalysisRequestFromPost(r *http.Request, hash string, manualSubmitted bool) domain.SeriesAnalysisRequest {
	req := domain.SeriesAnalysisRequest{
		TorrentHash:     hash,
		ManualSubmitted: manualSubmitted,
		Pattern:         r.PostFormValue("pattern"),
		Title:           r.PostFormValue("title"),
		Season:          r.PostFormValue("season"),
	}

	for i := 0; ; i++ {
		epNumKey := fmt.Sprintf("ep_num_%d", i)
		if !r.PostForm.Has(epNumKey) {
			break
		}
		epNum, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(epNumKey)))
		if err != nil {
			continue
		}

		var selectedMains []string
		for j := 0; ; j++ {
			pathKey := fmt.Sprintf("ep_%d_path_%d", i, j)
			roleKey := fmt.Sprintf("ep_%d_role_%d", i, j)
			if !r.PostForm.Has(pathKey) && !r.PostForm.Has(roleKey) {
				break
			}
			if r.PostFormValue(roleKey) == "main" {
				selectedMains = append(selectedMains, r.PostFormValue(pathKey))
			}
		}

		sel := domain.SeriesEpisodeSelection{EpisodeNumber: epNum}
		switch len(selectedMains) {
		case 0:
			sel.SelectedFile = noneSelectionValue
		case 1:
			sel.SelectedFile = selectedMains[0]
		default:
			sel.SelectedFiles = selectedMains
		}
		req.EpisodeSelections = append(req.EpisodeSelections, sel)
	}

	return req
}

func parseSeriesRenameChangesFromPost(r *http.Request) ([]domain.SeriesRenameChange, bool) {
	var changes []domain.SeriesRenameChange
	for k := 0; ; k++ {
		epKey := fmt.Sprintf("change_ep_%d", k)
		srcKey := fmt.Sprintf("change_src_%d", k)
		dstPathKey := fmt.Sprintf("change_dst_path_%d", k)
		dstNameKey := fmt.Sprintf("change_dst_name_%d", k)
		if !r.PostForm.Has(epKey) && !r.PostForm.Has(srcKey) && !r.PostForm.Has(dstPathKey) && !r.PostForm.Has(dstNameKey) {
			break
		}
		rawEp := strings.TrimSpace(r.PostFormValue(epKey))
		epNum := -1
		if rawEp != "" {
			parsedEp, epErr := strconv.Atoi(rawEp)
			if epErr != nil || parsedEp < 0 {
				return nil, false
			}
			epNum = parsedEp
		}
		src := r.PostFormValue(srcKey)
		dstPath := r.PostFormValue(dstPathKey)
		dstName := strings.TrimSpace(r.PostFormValue(dstNameKey))
		if strings.TrimSpace(src) == "" || strings.TrimSpace(dstPath) == "" {
			return nil, false
		}
		changes = append(changes, domain.SeriesRenameChange{
			EpisodeNumber: epNum,
			SourcePath:    src,
			TargetPath:    dstPath,
			TargetName:    dstName,
		})
	}
	return changes, true
}

func applyEpisodeSelectionsToViewData(data *seriesAnalysisViewData, selections []domain.SeriesEpisodeSelection) {
	if len(selections) == 0 || len(data.ConflictGroups) == 0 {
		return
	}
	byEp := make(map[int]domain.SeriesEpisodeSelection, len(selections))
	for _, sel := range selections {
		byEp[sel.EpisodeNumber] = sel
	}
	for i := range data.ConflictGroups {
		g := &data.ConflictGroups[i]
		sel, ok := byEp[g.EpisodeNumber]
		if !ok {
			continue
		}
		if len(sel.SelectedFiles) > 0 {
			selectedSet := make(map[string]struct{}, len(sel.SelectedFiles))
			for _, p := range sel.SelectedFiles {
				selectedSet[p] = struct{}{}
			}
			for j := range g.Videos {
				_, g.Videos[j].IsMain = selectedSet[g.Videos[j].Path]
			}
			continue
		}
		if sel.SelectedFile == noneSelectionValue {
			for j := range g.Videos {
				g.Videos[j].IsMain = false
			}
			continue
		}
		if sel.SelectedFile != "" {
			for j := range g.Videos {
				g.Videos[j].IsMain = g.Videos[j].Path == sel.SelectedFile
			}
		}
	}
}

func seriesValidationMessage(err error) string {
	switch {
	case errors.Is(err, domain.ErrAnalysisEmptyPattern):
		return "Паттерн имён файлов не может быть пустым. Укажите паттерн с плейсхолдерами и повторите пересчёт."
	case errors.Is(err, domain.ErrAnalysisMultipleMainVideos):
		return "Нельзя выбрать более одного основного видеофайла на эпизод. Оставьте роль «Основной» только у одного файла в каждой серии."
	default:
		return ""
	}
}

func formatMissingEpisodesLabel(episodes []int, totalCount int, truncated bool) string {
	if len(episodes) == 0 {
		return ""
	}
	if !truncated {
		return formatEpisodeCodes(episodes)
	}
	const previewLimit = 10
	preview := episodes
	if len(preview) > previewLimit {
		preview = episodes[:previewLimit]
	}
	if totalCount < len(episodes) {
		totalCount = len(episodes)
	}
	return fmt.Sprintf("%s ... (всего пропущено %d)", formatEpisodeCodes(preview), totalCount)
}

func formatEpisodeCodes(episodes []int) string {
	if len(episodes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(episodes))
	for _, ep := range episodes {
		parts = append(parts, fmt.Sprintf("E%02d", ep))
	}
	return strings.Join(parts, ", ")
}

func seriesRoleLabel(role domain.SeriesFileRole) string {
	switch role {
	case domain.SeriesFileRoleMain:
		return "Основной"
	case domain.SeriesFileRoleSkip:
		return "Пропустить"
	case domain.SeriesFileRoleUnrecognized:
		return "Не распознан"
	case domain.SeriesFileRoleAuxiliaryMedia:
		return "Вспомогательный"
	case domain.SeriesFileRoleIgnoredNonMedia:
		return "Игнорируется"
	default:
		return string(role)
	}
}

func defaultSeriesPlaceholders() []seriesPlaceholderView {
	return []seriesPlaceholderView{
		{Token: "%t", Description: "Название сериала"},
		{Token: "%s", Description: "Номер сезона"},
		{Token: "%e", Description: "Номер серии (обязателен)"},
		{Token: "%v", Description: "Версия или качество"},
		{Token: "%*", Description: "Прочий текст"},
	}
}
