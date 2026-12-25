package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"zamazka/internal/domain"
)

const maxAnalysisFormBytes = 16 << 20

func parseAnalysisForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAnalysisFormBytes)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		return r.ParseMultipartForm(maxAnalysisFormBytes)
	}
	return r.ParseForm()
}

func (h *appHandler) renderAnalysisFormError(w http.ResponseWriter, r *http.Request, err error, badRequestMsg string) {
	contentType := detectAnalysisFormContentType(r)
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		h.renderAnalysisErrorPage(
			w,
			r,
			contentType,
			http.StatusRequestEntityTooLarge,
			"Размер передаваемых данных формы превышает допустимый предел (16 МиБ).",
			"analysis_too_large",
		)
		return
	}
	h.renderAnalysisErrorPage(w, r, contentType, http.StatusBadRequest, badRequestMsg, "analysis_bad_request")
}

func detectAnalysisFormContentType(r *http.Request) domain.DownloadCategory {
	candidates := []string{
		r.URL.Query().Get("type"),
	}
	if r.PostForm != nil {
		candidates = append(candidates, r.PostForm.Get("type"))
	}
	if r.MultipartForm != nil {
		if vals := r.MultipartForm.Value["type"]; len(vals) > 0 {
			candidates = append(candidates, vals[0])
		}
	}
	if ref := strings.TrimSpace(r.Referer()); ref != "" {
		if parsedRef, err := url.Parse(ref); err == nil {
			candidates = append(candidates, parsedRef.Query().Get("type"))
		}
	}
	for _, raw := range candidates {
		if ct, err := parseContentType(raw, false); err == nil {
			return ct
		}
	}
	return domain.CategoryKino
}

func (h *appHandler) renderAnalysisErrorPage(
	w http.ResponseWriter,
	r *http.Request,
	contentType domain.DownloadCategory,
	status int,
	message string,
	logLabel string,
) {
	switch contentType {
	case domain.CategorySerial:
		data := seriesAnalysisViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			BackURL:       h.downloadsListURL(domain.CategorySerial),
			ErrorMessage:  message,
		}
		h.renderTemplate(w, r, status, h.pages.seriesAnalysis, data, logLabel)
	case domain.CategoryAnime:
		data := animeAnalysisViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			BackURL:       h.downloadsListURL(domain.CategoryAnime),
			ErrorMessage:  message,
		}
		h.renderTemplate(w, r, status, h.pages.animeAnalysis, data, logLabel)
	default:
		data := movieAnalysisViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			BackURL:       h.downloadsListURL(domain.CategoryKino),
			ErrorMessage:  message,
		}
		h.renderTemplate(w, r, status, h.pages.movieAnalysis, data, logLabel)
	}
}

func (h *appHandler) handleAnalysisPost(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := parseAnalysisForm(w, r); err != nil {
		h.renderAnalysisFormError(w, r, err, "Некорректные данные формы анализа.")
		return
	}

	contentType, ctErr := parseContentType(r.PostFormValue("type"), false)
	hash := strings.TrimSpace(r.PostFormValue("hash"))
	if ctErr != nil || hash == "" {
		h.renderAnalysisErrorPage(w, r, detectAnalysisFormContentType(r), http.StatusBadRequest, "Не указаны корректные параметры загрузки.", "analysis_bad_request")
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
	case domain.CategoryAnime:
		if h.animeAnalysis == nil {
			h.dispatchNonMovieAnalysisHandoff(w, r, contentType, hash)
			return
		}
		h.handleAnimeAnalysisPost(w, r, hash)
	default:
		h.dispatchNonMovieAnalysisHandoff(w, r, contentType, hash)
	}
}

func (h *appHandler) handleAnalysisSnapshotGet(w http.ResponseWriter, r *http.Request) {
	contentType, ctErr := parseContentType(r.URL.Query().Get("type"), false)
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if ctErr != nil || hash == "" {
		h.renderAnalysisErrorPage(w, r, detectAnalysisFormContentType(r), http.StatusBadRequest, "Не указан корректный идентификатор загрузки для снимка.", "analysis_snapshot_bad_request")
		return
	}

	switch contentType {
	case domain.CategoryKino:
		h.handleMovieSnapshotGet(w, r, hash)
	case domain.CategorySerial:
		h.handleSeriesSnapshotGet(w, r, hash)
	case domain.CategoryAnime:
		h.handleAnimeSnapshotGet(w, r, hash)
	default:
		h.renderAnalysisErrorPage(w, r, contentType, http.StatusBadRequest, "Диагностический снимок не поддерживается для этого типа контента.", "analysis_snapshot_bad_request")
	}
}

func (h *appHandler) handleAnalysisApplyPost(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err := parseAnalysisForm(w, r); err != nil {
		h.renderAnalysisFormError(w, r, err, "Некорректные данные подтверждения плана.")
		return
	}

	rawType := strings.TrimSpace(r.PostFormValue("type"))
	if rawType == "" {
		h.handleMovieApplyPost(w, r)
		return
	}

	contentType, ctErr := parseContentType(rawType, false)
	if ctErr != nil {
		h.renderAnalysisErrorPage(w, r, detectAnalysisFormContentType(r), http.StatusBadRequest, "Неизвестный тип контента для применения плана.", "analysis_apply_bad_request")
		return
	}

	switch contentType {
	case domain.CategoryKino:
		h.handleMovieApplyPost(w, r)
	case domain.CategorySerial:
		h.handleSeriesApplyPost(w, r)
	case domain.CategoryAnime:
		h.handleAnimeApplyPost(w, r)
	default:
		h.renderAnalysisErrorPage(w, r, contentType, http.StatusBadRequest, "Применение плана не поддерживается для этого типа контента.", "analysis_apply_bad_request")
	}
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

func snapshotHashPrefix(hash string) string {
	const maxPrefix = 8
	clean := strings.TrimSpace(hash)
	if len(clean) > maxPrefix {
		return clean[:maxPrefix]
	}
	return clean
}

func marshalInputSnapshotJSON(snap *domain.InputSnapshot, logger interface{ Error(string, ...any) }) string {
	if snap == nil {
		return ""
	}
	payload, err := json.Marshal(snap)
	if err != nil {
		if logger != nil {
			logger.Error("failed to marshal input snapshot", "err", err)
		}
		return ""
	}
	return string(payload)
}

func (h *appHandler) renderApplyUnavailableHandoff(
	w http.ResponseWriter,
	r *http.Request,
	backURL string,
	dryRun bool,
	applyMessage string,
	dryRunMessage string,
	detailLabel string,
	detailValue string,
) {
	headerTitle := "Применение плана"
	heading := "Применение плана ещё не подключено"
	message := applyMessage
	if dryRun {
		headerTitle = "Пробный запуск (DryRun)"
		heading = "Пробный запуск ещё не подключён"
		message = dryRunMessage
	}

	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       backURL,
		HeaderTitle:   headerTitle,
		Heading:       heading,
		Message:       message,
		DetailLabel:   detailLabel,
		DetailValue:   detailValue,
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}
