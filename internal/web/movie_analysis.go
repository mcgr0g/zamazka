package web

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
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
	PlanMainSource        string
	PlanSkippedFiles      []string
	PlanUnavailableReason string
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

const (
	maxMovieFormBytes  = 1 << 20
	noneSelectionValue = "__none__"
)

func (h *appHandler) handleAnalysisPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxMovieFormBytes)
	if err := r.ParseForm(); err != nil {
		h.renderMovieAnalysisBadRequest(w, r, "Некорректные данные формы анализа.")
		return
	}

	contentType, ctErr := parseContentType(r.PostFormValue("type"), false)
	hash := strings.TrimSpace(r.PostFormValue("hash"))
	if ctErr != nil || hash == "" {
		h.renderMovieAnalysisBadRequest(w, r, "Не указаны корректные параметры загрузки.")
		return
	}

	switch contentType {
	case domain.CategoryKino:
		h.handleMovieAnalysisPost(w, r, hash)
	case domain.CategorySerial:
		if h.seriesAnalysis == nil {
			h.dispatchNonMovieAnalysisHandoff(w, r, contentType, hash)
			return
		}
		h.handleSeriesAnalysisPost(w, r, hash)
	default:
		h.dispatchNonMovieAnalysisHandoff(w, r, contentType, hash)
	}
}

func (h *appHandler) handleAnalysisSnapshotGet(w http.ResponseWriter, r *http.Request) {
	contentType, ctErr := parseContentType(r.URL.Query().Get("type"), false)
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if ctErr != nil || hash == "" {
		h.renderMovieAnalysisBadRequest(w, r, "Не указан корректный идентификатор загрузки для снимка.")
		return
	}

	switch contentType {
	case domain.CategoryKino:
		h.handleMovieSnapshotGet(w, r, hash)
	case domain.CategorySerial:
		h.handleSeriesSnapshotGet(w, r, hash)
	default:
		h.renderMovieAnalysisBadRequest(w, r, "Диагностический снимок не поддерживается для этого типа контента.")
	}
}

func (h *appHandler) handleAnalysisApplyPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxMovieFormBytes)
	if err := r.ParseForm(); err != nil {
		h.renderMovieAnalysisBadRequest(w, r, "Некорректные данные подтверждения плана.")
		return
	}

	rawType := strings.TrimSpace(r.PostFormValue("type"))
	if rawType == "" {
		h.handleMovieApplyPost(w, r)
		return
	}

	contentType, ctErr := parseContentType(rawType, false)
	if ctErr != nil {
		h.renderMovieAnalysisBadRequest(w, r, "Неизвестный тип контента для применения плана.")
		return
	}

	switch contentType {
	case domain.CategoryKino:
		h.handleMovieApplyPost(w, r)
	case domain.CategorySerial:
		h.handleSeriesApplyPost(w, r)
	default:
		h.renderMovieAnalysisBadRequest(w, r, "Применение плана не поддерживается для этого типа контента.")
	}
}

func (h *appHandler) handleMovieAnalysisPost(w http.ResponseWriter, r *http.Request, hash string) {
	if h.movieAnalysis == nil {
		h.renderMovieUnavailableHandoff(w, r)
		return
	}

	req := buildMovieAnalysisRequestFromPost(r, hash)
	res, err := h.movieAnalysis.AnalyzeMovie(r.Context(), req)
	if err != nil {
		if validationMsg := movieValidationMessage(err); validationMsg != "" {
			h.renderMovieValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderMovieAnalysisError(w, r, hash, err)
		return
	}

	data := h.buildMovieAnalysisViewData(&res, "")
	data.SnapshotURL = h.movieSnapshotURLForRequest(&req)
	h.renderTemplate(w, r, http.StatusOK, h.pages.movieAnalysis, data, "movie_analysis")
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

func (h *appHandler) writeSnapshotJSON(w http.ResponseWriter, r *http.Request, hash string, snap any, kind string) {
	payload, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		h.logger.Error("failed to marshal diagnostic snapshot", "kind", kind, "err", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	filename := fmt.Sprintf("snapshot-%s.json", snapshotHashPrefix(hash))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func (h *appHandler) handleMovieApplyPost(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PostForm.Get("hash"))
	mainFile := strings.TrimSpace(r.PostForm.Get("main_file"))
	targetName := strings.TrimSpace(r.PostForm.Get("target_name"))
	if hash == "" || mainFile == "" || targetName == "" {
		h.renderMovieAnalysisBadRequest(w, r, "Для подтверждения плана не хватает данных основного файла.")
		return
	}

	plan := domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: mainFile,
		TargetName:     targetName,
		Changes: []domain.MovieRenameChange{
			{
				SourcePath: mainFile,
				TargetPath: targetName,
			},
		},
		SkippedFiles: r.PostForm["skipped"],
	}

	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"

	if h.movieApplyHandler != nil {
		h.movieApplyHandler(w, r, plan, dryRun)
		return
	}

	headerTitle := "Применение плана"
	heading := "Применение плана ещё не подключено"
	message := "Подготовленный план переименования фильма передан корректно, но выполнение переименования будет подключено на этапе apply-processing."
	if dryRun {
		headerTitle = "Пробный запуск (DryRun)"
		heading = "Пробный запуск ещё не подключён"
		message = "Запрос пробного запуска (DryRun) по подготовленному плану передан корректно, но проверка без изменений будет подключена на этапе apply-processing."
	}

	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.movieAnalysisURL(hash),
		HeaderTitle:   headerTitle,
		Heading:       heading,
		Message:       message,
		DetailLabel:   "Итоговое имя Jellyfin",
		DetailValue:   plan.TargetName,
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) renderMovieValidationError(w http.ResponseWriter, r *http.Request, req *domain.MovieAnalysisRequest, validationMsg string) {
	res, err := h.movieAnalysis.AnalyzeMovie(r.Context(), domain.MovieAnalysisRequest{
		TorrentHash: req.TorrentHash,
	})
	if err != nil {
		h.renderMovieAnalysisError(w, r, req.TorrentHash, err)
		return
	}

	res.EditablePattern = strings.TrimSpace(req.Pattern)
	if v := strings.TrimSpace(req.Title); v != "" {
		res.Title = v
	}
	if v := strings.TrimSpace(req.Year); v != "" {
		res.Year = v
	}
	if v := strings.TrimSpace(req.Version); v != "" {
		res.Version = v
	}

	data := h.buildMovieAnalysisViewData(&res, validationMsg)
	h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.movieAnalysis, data, "movie_analysis")
}

func (h *appHandler) renderMovieAnalysisError(w http.ResponseWriter, r *http.Request, hash string, err error) {
	status := http.StatusServiceUnavailable
	msg := "Не удалось подключиться к qBittorrent для анализа фильма. Проверьте доступность клиента и повторите попытку."
	canRetry := true

	if errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
		status = http.StatusNotFound
		msg = "Выбранная загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
		canRetry = false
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
	}

	if res.Plan != nil {
		data.HasPlan = true
		data.PlanTargetName = res.Plan.TargetName
		data.PlanMainSource = res.Plan.MainSourceFile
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
	if !req.ManualSubmitted {
		return base
	}
	q := url.Values{}
	q.Set("manual", "1")
	q.Set("pattern", req.Pattern)
	q.Set("title", req.Title)
	q.Set("year", req.Year)
	q.Set("version", req.Version)
	if req.SelectedMainFile != "" {
		q.Set("main_file", req.SelectedMainFile)
	}
	return base + "&" + q.Encode()
}

// buildMovieSnapshotRequest восстанавливает запрос анализа (с ручными правками) для диагностического снимка.
func buildMovieSnapshotRequest(r *http.Request, hash string) domain.MovieAnalysisRequest {
	q := r.URL.Query()
	req := domain.MovieAnalysisRequest{TorrentHash: hash}
	if q.Get("manual") != "1" || strings.TrimSpace(q.Get("pattern")) == "" {
		return req
	}
	req.ManualSubmitted = true
	req.Pattern = q.Get("pattern")
	req.Title = q.Get("title")
	req.Year = q.Get("year")
	req.Version = q.Get("version")
	req.SelectedMainFile = q.Get("main_file")
	return req
}

func buildMovieAnalysisRequestFromPost(r *http.Request, hash string) domain.MovieAnalysisRequest {
	req := domain.MovieAnalysisRequest{
		TorrentHash:     hash,
		ManualSubmitted: true,
		Pattern:         r.PostFormValue("pattern"),
		Title:           r.PostFormValue("title"),
		Year:            r.PostFormValue("year"),
		Version:         r.PostFormValue("version"),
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

	if mainFile := strings.TrimSpace(r.PostFormValue("main_file")); mainFile != "" {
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
	return []moviePlaceholderView{
		{Token: "%t", Description: "Название фильма"},
		{Token: "%y", Description: "Год выхода"},
		{Token: "%v", Description: "Версия или издание"},
		{Token: "%*", Description: "Прочий текст"},
	}
}

func snapshotHashPrefix(hash string) string {
	const maxPrefix = 8
	clean := strings.TrimSpace(hash)
	if len(clean) > maxPrefix {
		return clean[:maxPrefix]
	}
	return clean
}
