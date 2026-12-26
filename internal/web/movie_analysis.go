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

//go:embed templates/movie_analysis.html
var movieAnalysisTemplateSource string

type moviePlaceholderView struct {
	Token       string
	Description string
}

type movieFileView struct {
	Index     int
	Path      string
	SizeLabel string
	RoleLabel string
	IsMain    bool
}

type movieAnalysisViewData struct {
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
	IsSuccess             bool
	IsConflicts           bool
	ManualSubmitted       bool
	MatchedStrategyName   string
	MatchedPattern        string
	EditablePattern       string
	SampleFile            string
	Title                 string
	Year                  string
	Version               string
	Warnings              []string
	Conflicts             []string
	ValidationError       string
	ShowConflictSelector  bool
	SelectedMainFile      string
	RecognizedVideos      []movieFileView
	UnrecognizedVideos    []movieFileView
	AllFiles              []movieFileView
	Placeholders          []moviePlaceholderView
	HasPlan               bool
	PlanTargetName        string
	PlanTargetPath        string
	PlanMainSource        string
	PlanTitle             string
	PlanYear              string
	PlanMode              string
	PlanMatchedPattern    string
	PlanDetectedParts     []string
	PlanSnapshotJSON      string
	PlanSkippedFiles      []string
	PlanUnavailableReason string
	ExternalLookup        externalLookupBlockView
}

func (h *appHandler) handleMovieAnalysisGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.movieAnalysis == nil {
		h.renderMovieUnavailableHandoff(w, r)
		return
	}

	req := domain.MovieAnalysisRequest{
		TorrentHash: hash,
	}
	res, err := h.movieAnalysis.AnalyzeMovie(r.Context(), req)
	if err != nil {
		h.renderMovieAnalysisError(w, r, hash, err)
		return
	}

	data := h.buildMovieAnalysisViewData(&res, "")
	h.renderTemplate(w, r, http.StatusOK, h.pages.movieAnalysis, data, "movie_analysis")
}

const noneSelectionValue = "__none__"

func (h *appHandler) handleMovieAnalysisPost(w http.ResponseWriter, r *http.Request, hash string) {
	if h.movieAnalysis == nil {
		h.renderMovieUnavailableHandoff(w, r)
		return
	}

	lookupReturn := isLookupReturnPost(r)
	req := buildMovieAnalysisRequestFromPost(r, hash, resolveMoviePostManualSubmitted(r))
	res, err := h.movieAnalysis.AnalyzeMovie(r.Context(), req)
	if err != nil {
		if validationMsg := movieValidationMessage(err); validationMsg != "" {
			h.renderMovieValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderMovieAnalysisError(w, r, hash, err)
		return
	}

	if lookupReturn {
		overlayUnrecognizedMovieMeta(r, &req, &res)
	}

	data := h.buildMovieAnalysisViewData(&res, "")
	data.ManualSubmitted = req.ManualSubmitted
	data.SnapshotURL = h.movieSnapshotURLForRequest(&req)
	if lookupReturn {
		applyMovieRoleSelectionsToViewData(&data, &req)
	}
	h.renderTemplate(w, r, http.StatusOK, h.pages.movieAnalysis, data, "movie_analysis")
}

func overlayUnrecognizedMovieMeta(r *http.Request, req *domain.MovieAnalysisRequest, res *domain.MovieAnalysisResult) {
	if res.State != domain.MovieAnalysisStateUnrecognized || !req.MetadataSubmitted {
		return
	}
	if r.PostForm.Has(lookupTitleFormField) {
		res.Title = strings.TrimSpace(req.Title)
	}
	if r.PostForm.Has("year") {
		res.Year = strings.TrimSpace(req.Year)
	}
	if r.PostForm.Has("version") {
		res.Version = strings.TrimSpace(req.Version)
	}
}

func (h *appHandler) handleMovieSnapshotGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.movieAnalysis == nil {
		h.renderMovieUnavailableHandoff(w, r)
		return
	}

	snap, err := h.movieAnalysis.BuildMovieSnapshot(r.Context(), buildMovieSnapshotRequest(r, hash))
	if err != nil {
		h.renderMovieAnalysisError(w, r, hash, err)
		return
	}

	h.writeSnapshotJSON(w, r, hash, snap, "movie")
}

func (h *appHandler) handleMovieApplyPost(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PostForm.Get("hash"))
	mainFile := r.PostForm.Get("main_file")
	targetName := r.PostForm.Get("target_name")
	if hash == "" || strings.TrimSpace(mainFile) == "" || strings.TrimSpace(targetName) == "" {
		h.renderMovieApplyBadRequest(w, r, hash, "Для подтверждения плана не хватает данных основного файла.")
		return
	}

	mode, modeOK := parseProcessMode(r.PostForm.Get("mode"))
	if !modeOK {
		h.renderMovieApplyBadRequest(w, r, hash, "Указан некорректный режим обработки плана. Повторите анализ загрузки.")
		return
	}

	snap, snapErr := parseInputSnapshotJSON(r.PostForm.Get("snapshot_json"))
	if snapErr != nil {
		h.renderMovieApplyBadRequest(w, r, hash, "Некорректный снимок входных файлов в форме подтверждения. Повторите анализ загрузки.")
		return
	}

	targetPath := r.PostForm.Get("target_path")
	if strings.TrimSpace(targetPath) == "" {
		targetPath = targetName
	}

	plan := domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: mainFile,
		TargetName:     targetName,
		Title:          strings.TrimSpace(r.PostForm.Get("title")),
		Year:           strings.TrimSpace(r.PostForm.Get("year")),
		Mode:           mode,
		MatchedPattern: strings.TrimSpace(r.PostForm.Get("matched_pattern")),
		DetectedParts:  r.PostForm["detected_parts"],
		Snapshot:       snap,
		Changes: []domain.MovieRenameChange{
			{
				SourcePath: mainFile,
				TargetPath: targetPath,
			},
		},
		SkippedFiles: r.PostForm["skipped"],
	}

	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"

	if h.movieApplyHandler != nil {
		h.movieApplyHandler(w, r, plan, dryRun)
		return
	}
	if h.applyProcessing != nil {
		h.executeMovieApply(w, r, &plan, dryRun)
		return
	}

	h.renderApplyUnavailableHandoff(
		w,
		r,
		h.movieAnalysisURL(hash),
		dryRun,
		"Подготовленный план переименования фильма передан корректно, но выполнение переименования будет подключено на этапе apply-processing.",
		"Запрос пробного запуска (DryRun) по подготовленному плану передан корректно, но проверка без изменений будет подключена на этапе apply-processing.",
		"Итоговое имя Jellyfin",
		plan.TargetName,
	)
}

func (h *appHandler) renderMovieApplyBadRequest(w http.ResponseWriter, r *http.Request, hash, message string) {
	if h.applyProcessing != nil && h.movieApplyHandler == nil {
		h.renderApplyBadRequest(w, r, domain.CategoryKino, hash, message)
		return
	}
	h.renderMovieAnalysisBadRequest(w, r, message)
}

func (h *appHandler) renderMovieValidationError(w http.ResponseWriter, r *http.Request, req *domain.MovieAnalysisRequest, validationMsg string) {
	reanalyzeReq := domain.MovieAnalysisRequest{
		TorrentHash: req.TorrentHash,
		Title:       req.Title,
		Year:        req.Year,
		Version:     req.Version,
	}
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) != "" {
		reanalyzeReq.ManualSubmitted = true
		reanalyzeReq.Pattern = req.Pattern
	}

	res, err := h.movieAnalysis.AnalyzeMovie(r.Context(), reanalyzeReq)
	if err != nil {
		h.renderMovieAnalysisError(w, r, req.TorrentHash, err)
		return
	}

	if req.ManualSubmitted {
		res.EditablePattern = strings.TrimSpace(req.Pattern)
	}
	if req.MetadataSubmitted {
		res.Title = strings.TrimSpace(req.Title)
		res.Year = strings.TrimSpace(req.Year)
		res.Version = strings.TrimSpace(req.Version)
	} else {
		if v := strings.TrimSpace(req.Title); v != "" {
			res.Title = v
		}
		if v := strings.TrimSpace(req.Year); v != "" {
			res.Year = v
		}
		if v := strings.TrimSpace(req.Version); v != "" {
			res.Version = v
		}
	}

	data := h.buildMovieAnalysisViewData(&res, validationMsg)
	data.HasPlan = false
	data.ManualSubmitted = req.ManualSubmitted && (strings.TrimSpace(req.Pattern) != "" || !r.PostForm.Has("manual") || strings.TrimSpace(r.PostForm.Get("manual")) == "1")
	data.SnapshotURL = h.movieSnapshotURLForRequest(&reanalyzeReq)
	applyMovieRoleSelectionsToViewData(&data, req)
	h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.movieAnalysis, data, "movie_analysis")
}

func applyMovieRoleSelectionsToViewData(data *movieAnalysisViewData, req *domain.MovieAnalysisRequest) {
	if len(req.SelectedMainFiles) > 0 {
		selected := make(map[string]struct{}, len(req.SelectedMainFiles))
		for _, p := range req.SelectedMainFiles {
			selected[p] = struct{}{}
		}
		for i := range data.RecognizedVideos {
			_, data.RecognizedVideos[i].IsMain = selected[data.RecognizedVideos[i].Path]
		}
		return
	}
	if req.SelectedMainFile == "" {
		return
	}
	if req.SelectedMainFile == noneSelectionValue {
		for i := range data.RecognizedVideos {
			data.RecognizedVideos[i].IsMain = false
		}
		data.SelectedMainFile = noneSelectionValue
		return
	}
	for i := range data.RecognizedVideos {
		data.RecognizedVideos[i].IsMain = data.RecognizedVideos[i].Path == req.SelectedMainFile
	}
	data.SelectedMainFile = req.SelectedMainFile
}

func (h *appHandler) renderMovieAnalysisError(w http.ResponseWriter, r *http.Request, hash string, err error) {
	status := http.StatusServiceUnavailable
	msg := "Не удалось подключиться к qBittorrent для анализа фильма. Проверьте доступность клиента и повторите попытку."
	canRetry := true

	if errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
		status = http.StatusNotFound
		msg = "Выбранная загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
		canRetry = false
	} else if errors.Is(err, domain.ErrAnalysisQBittorrentRejected) {
		status = http.StatusBadGateway
		msg = "qBittorrent отклонил запрос данных фильма. Проверьте настройки клиента и журнал приложения."
	}

	data := movieAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryKino),
		RetryURL:      h.movieAnalysisURL(hash),
		ErrorMessage:  msg,
		CanRetry:      canRetry,
		TorrentHash:   hash,
	}
	h.renderTemplate(w, r, status, h.pages.movieAnalysis, data, "movie_analysis")
}

func (h *appHandler) renderMovieAnalysisBadRequest(w http.ResponseWriter, r *http.Request, message string) {
	data := movieAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryKino),
		ErrorMessage:  message,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.movieAnalysis, data, "movie_analysis")
}

func (h *appHandler) renderMovieUnavailableHandoff(w http.ResponseWriter, r *http.Request) {
	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryKino),
		HeaderTitle:   "Анализ фильма",
		Heading:       "Экран анализа ещё не подключён",
		Message:       "Сервис анализа фильмов не передан в веб-обработчик.",
		DetailLabel:   "Тип контента",
		DetailValue:   contentTypeLabel(domain.CategoryKino),
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) buildMovieAnalysisViewData(res *domain.MovieAnalysisResult, validationErr string) movieAnalysisViewData {
	recognized := make([]movieFileView, 0, len(res.RecognizedVideos))
	for i, f := range res.RecognizedVideos {
		recognized = append(recognized, movieFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: movieRoleLabel(f.Role),
			IsMain:    f.Role == domain.MovieFileRoleMain,
		})
	}

	unrecognized := make([]movieFileView, 0, len(res.UnrecognizedVideos))
	for i, f := range res.UnrecognizedVideos {
		unrecognized = append(unrecognized, movieFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: movieRoleLabel(f.Role),
		})
	}

	allFiles := make([]movieFileView, 0, len(res.AllFiles))
	for i, f := range res.AllFiles {
		allFiles = append(allFiles, movieFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: movieRoleLabel(f.Role),
			IsMain:    f.Role == domain.MovieFileRoleMain,
		})
	}

	data := movieAnalysisViewData{
		StylesheetURL:         h.prefix + staticBulmaSuffix,
		BackURL:               h.downloadsListURL(domain.CategoryKino),
		RetryURL:              h.movieAnalysisURL(res.TorrentHash),
		FormActionURL:         h.prefix + "/analysis",
		ApplyActionURL:        h.prefix + "/analysis/apply",
		SnapshotURL:           h.movieSnapshotURL(res.TorrentHash),
		TorrentHash:           res.TorrentHash,
		TorrentName:           res.TorrentName,
		Category:              res.Category,
		TotalSizeLabel:        formatSize(res.TotalSize),
		TotalFiles:            res.TotalFiles,
		IsSuccess:             res.State == domain.MovieAnalysisStateSuccess,
		IsConflicts:           res.State == domain.MovieAnalysisStateConflicts,
		MatchedStrategyName:   res.MatchedStrategyName,
		MatchedPattern:        res.MatchedPattern,
		EditablePattern:       res.EditablePattern,
		SampleFile:            res.SampleFile,
		Title:                 res.Title,
		Year:                  res.Year,
		Version:               res.Version,
		Warnings:              res.Warnings,
		Conflicts:             res.Conflicts,
		ValidationError:       validationErr,
		ShowConflictSelector:  len(recognized) > 1 || len(unrecognized) > 0,
		SelectedMainFile:      res.SelectedMainFile,
		RecognizedVideos:      recognized,
		UnrecognizedVideos:    unrecognized,
		AllFiles:              allFiles,
		Placeholders:          defaultMoviePlaceholders(),
		PlanUnavailableReason: res.PlanUnavailableReason,
		ExternalLookup:        h.buildExternalLookupBlock(res.Title, h.prefix+analysisLookupSuffix, lookupFilesLabelAnalysis),
	}

	if res.Plan != nil {
		data.HasPlan = true
		data.PlanTargetName = res.Plan.TargetName
		data.PlanTargetPath = res.Plan.TargetName
		if len(res.Plan.Changes) > 0 && strings.TrimSpace(res.Plan.Changes[0].TargetPath) != "" {
			data.PlanTargetPath = res.Plan.Changes[0].TargetPath
		}
		data.PlanMainSource = res.Plan.MainSourceFile
		data.PlanTitle = res.Plan.Title
		if data.PlanTitle == "" {
			data.PlanTitle = res.Title
		}
		data.PlanYear = res.Plan.Year
		if data.PlanYear == "" {
			data.PlanYear = res.Year
		}
		data.PlanMode = string(res.Plan.Mode)
		data.PlanMatchedPattern = res.Plan.MatchedPattern
		if data.PlanMatchedPattern == "" {
			data.PlanMatchedPattern = res.MatchedPattern
		}
		data.PlanDetectedParts = res.Plan.DetectedParts
		data.PlanSnapshotJSON = marshalInputSnapshotJSON(&res.Plan.Snapshot, h.logger)
		data.PlanSkippedFiles = res.Plan.SkippedFiles
	}

	return data
}

func (h *appHandler) movieAnalysisURL(hash string) string {
	return fmt.Sprintf("%s/analysis?type=%s&hash=%s", h.prefix, domain.CategoryKino, url.QueryEscape(hash))
}

func (h *appHandler) movieSnapshotURL(hash string) string {
	return fmt.Sprintf("%s/analysis/snapshot?type=%s&hash=%s", h.prefix, domain.CategoryKino, url.QueryEscape(hash))
}

// movieSnapshotURLForRequest добавляет к ссылке на снимок текущие ручные правки пользователя.
func (h *appHandler) movieSnapshotURLForRequest(req *domain.MovieAnalysisRequest) string {
	base := h.movieSnapshotURL(req.TorrentHash)
	hasTitle := strings.TrimSpace(req.Title) != ""
	hasYear := strings.TrimSpace(req.Year) != ""
	hasVersion := strings.TrimSpace(req.Version) != ""
	hasMain := strings.TrimSpace(req.SelectedMainFile) != ""
	if !req.ManualSubmitted && !req.MetadataSubmitted && !hasTitle && !hasYear && !hasVersion && !hasMain {
		return base
	}
	q := url.Values{}
	if req.ManualSubmitted {
		q.Set("manual", "1")
		q.Set("pattern", req.Pattern)
	}
	if req.MetadataSubmitted {
		q.Set("meta", "1")
		q.Set("title", req.Title)
		q.Set("year", req.Year)
		q.Set("version", req.Version)
	} else {
		if hasTitle {
			q.Set("title", req.Title)
		}
		if hasYear {
			q.Set("year", req.Year)
		}
		if hasVersion {
			q.Set("version", req.Version)
		}
	}
	if hasMain {
		q.Set("main_file", req.SelectedMainFile)
	}
	return base + "&" + q.Encode()
}

// buildMovieSnapshotRequest восстанавливает запрос анализа (с ручными правками) для диагностического снимка.
func buildMovieSnapshotRequest(r *http.Request, hash string) domain.MovieAnalysisRequest {
	q := r.URL.Query()
	req := domain.MovieAnalysisRequest{
		TorrentHash:       hash,
		MetadataSubmitted: q.Get("meta") == "1",
		Title:             q.Get("title"),
		Year:              q.Get("year"),
		Version:           q.Get("version"),
		SelectedMainFile:  q.Get("main_file"),
	}
	if q.Get("manual") == "1" && strings.TrimSpace(q.Get("pattern")) != "" {
		req.ManualSubmitted = true
		req.Pattern = q.Get("pattern")
	}
	return req
}

func resolveMoviePostManualSubmitted(r *http.Request) bool {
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

func resolveMoviePostMetadataSubmitted(r *http.Request) bool {
	if !r.PostForm.Has(lookupTitleFormField) && !r.PostForm.Has("year") && !r.PostForm.Has("version") {
		return false
	}
	if isLookupReturnPost(r) {
		return true
	}
	matchedPattern := strings.TrimSpace(r.PostForm.Get("matched_pattern"))
	if matchedPattern == "" {
		return false
	}
	submittedPattern := strings.TrimSpace(r.PostForm.Get("pattern"))
	return submittedPattern == matchedPattern
}

func buildMovieAnalysisRequestFromPost(r *http.Request, hash string, manualSubmitted bool) domain.MovieAnalysisRequest {
	req := domain.MovieAnalysisRequest{
		TorrentHash:       hash,
		ManualSubmitted:   manualSubmitted,
		MetadataSubmitted: resolveMoviePostMetadataSubmitted(r),
		Pattern:           r.PostFormValue("pattern"),
		Title:             r.PostFormValue("title"),
		Year:              r.PostFormValue("year"),
		Version:           r.PostFormValue("version"),
	}

	var selectedMains []string
	var sawRoleFields bool
	for idx := 0; ; idx++ {
		pathKey := fmt.Sprintf("video_path_%d", idx)
		roleKey := fmt.Sprintf("role_%d", idx)
		if !r.PostForm.Has(pathKey) && !r.PostForm.Has(roleKey) {
			break
		}
		sawRoleFields = true
		if r.PostFormValue(roleKey) == "main" {
			selectedMains = append(selectedMains, r.PostFormValue(pathKey))
		}
	}

	if sawRoleFields {
		switch len(selectedMains) {
		case 0:
			req.SelectedMainFile = noneSelectionValue
		case 1:
			req.SelectedMainFile = selectedMains[0]
		default:
			req.SelectedMainFiles = selectedMains
		}
		return req
	}

	if mainFile := r.PostFormValue("main_file"); strings.TrimSpace(mainFile) != "" {
		req.SelectedMainFile = mainFile
	}
	return req
}

func movieValidationMessage(err error) string {
	switch {
	case errors.Is(err, domain.ErrAnalysisEmptyPattern):
		return "Паттерн имён файлов не может быть пустым. Укажите паттерн с плейсхолдерами и повторите пересчёт."
	case errors.Is(err, domain.ErrAnalysisMultipleMainVideos):
		return "Нельзя выбрать более одного основного видеофайла. Оставьте роль «Основной» только у одного файла."
	default:
		return ""
	}
}

func movieRoleLabel(role domain.MovieFileRole) string {
	switch role {
	case domain.MovieFileRoleMain:
		return "Основной"
	case domain.MovieFileRoleSkip:
		return "Пропустить"
	case domain.MovieFileRoleUnrecognized:
		return "Не распознан"
	case domain.MovieFileRoleAuxiliaryMedia:
		return "Вспомогательный"
	case domain.MovieFileRoleIgnoredNonMedia:
		return "Игнорируется"
	default:
		return string(role)
	}
}

func defaultMoviePlaceholders() []moviePlaceholderView {
	docs := domain.SupportedMoviePlaceholders()
	views := make([]moviePlaceholderView, 0, len(docs))
	for _, d := range docs {
		views = append(views, moviePlaceholderView{
			Token:       d.Token,
			Description: d.Description,
		})
	}
	return views
}
