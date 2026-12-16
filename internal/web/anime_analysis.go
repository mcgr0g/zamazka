package web

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"

	"zamazka/internal/domain"
)

func (h *appHandler) handleAnimeAnalysisGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.animeAnalysis == nil {
		h.renderAnimeUnavailableHandoff(w, r)
		return
	}

	res, err := h.animeAnalysis.AnalyzeAnime(r.Context(), domain.AnimeAnalysisRequest{
		TorrentHash: hash,
	})
	if err != nil {
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	body := fmt.Sprintf("<!doctype html><html><body><h1>Анализ аниме</h1><p>%s</p></body></html>", html.EscapeString(res.TorrentName))
	writeHTMLResponse(w, r, http.StatusOK, []byte(body))
}

func (h *appHandler) handleAnimeAnalysisPost(w http.ResponseWriter, r *http.Request, hash string) {
	if h.animeAnalysis == nil {
		h.renderAnimeUnavailableHandoff(w, r)
		return
	}

	res, err := h.animeAnalysis.AnalyzeAnime(r.Context(), domain.AnimeAnalysisRequest{
		TorrentHash:     hash,
		ManualSubmitted: true,
		Pattern:         r.PostForm.Get("pattern"),
		Title:           r.PostForm.Get("title"),
		Season:          r.PostForm.Get("season"),
	})
	if err != nil {
		if errors.Is(err, domain.ErrAnalysisEmptyPattern) || errors.Is(err, domain.ErrAnalysisMultipleMainVideos) {
			writeHTMLResponse(w, r, http.StatusUnprocessableEntity, []byte("<!doctype html><html><body><p>Ошибка валидации анализа аниме</p></body></html>"))
			return
		}
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	body := fmt.Sprintf("<!doctype html><html><body><h1>Анализ аниме</h1><p>%s</p></body></html>", html.EscapeString(res.TorrentName))
	writeHTMLResponse(w, r, http.StatusOK, []byte(body))
}

func (h *appHandler) handleAnimeSnapshotGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.animeAnalysis == nil {
		h.renderAnimeUnavailableHandoff(w, r)
		return
	}

	snap, err := h.animeAnalysis.BuildAnimeSnapshot(r.Context(), domain.AnimeAnalysisRequest{
		TorrentHash: hash,
	})
	if err != nil {
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	h.writeSnapshotJSON(w, r, hash, snap, "anime")
}

func (h *appHandler) handleAnimeApplyPost(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PostForm.Get("hash"))
	if hash == "" {
		data := handoffUnavailableViewData{
			StylesheetURL: h.prefix + staticBulmaSuffix,
			BackURL:       h.downloadsListURL(domain.CategoryAnime),
			HeaderTitle:   "Анализ аниме",
			Heading:       "Некорректные данные подтверждения плана",
			Message:       "Для подтверждения плана не хватает идентификатора аниме-загрузки.",
		}
		h.renderTemplate(w, r, http.StatusBadRequest, h.pages.handoffUnavailable, data, "handoff_unavailable")
		return
	}

	plan := domain.AnimeEnrichmentPlan{
		TorrentHash: hash,
	}
	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"

	if h.animeApplyHandler != nil {
		h.animeApplyHandler(w, r, plan, dryRun)
		return
	}

	h.renderApplyUnavailableHandoff(
		w,
		r,
		h.animeAnalysisURL(hash),
		dryRun,
		"Подготовленный план обогащения аниме передан корректно, но выполнение обработки будет подключено на этапе anime-processing.",
		"Запрос пробного запуска (DryRun) по подготовленному плану аниме передан корректно, но проверка без изменений будет подключена на этапе apply-processing.",
		"Тип контента",
		contentTypeLabel(domain.CategoryAnime),
	)
}

func (h *appHandler) renderAnimeAnalysisError(w http.ResponseWriter, r *http.Request, hash string, err error) {
	status := http.StatusServiceUnavailable
	heading := "Не удалось подключиться к qBittorrent"
	message := "Не удалось подключиться к qBittorrent для анализа аниме. Проверьте доступность клиента и повторите попытку."
	if errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
		status = http.StatusNotFound
		heading = "Загрузка не найдена"
		message = "Выбранная аниме-загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
	}

	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryAnime),
		HeaderTitle:   "Анализ аниме",
		Heading:       heading,
		Message:       message,
		DetailLabel:   "Идентификатор загрузки",
		DetailValue:   hash,
	}
	h.renderTemplate(w, r, status, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) renderAnimeUnavailableHandoff(w http.ResponseWriter, r *http.Request) {
	data := handoffUnavailableViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryAnime),
		HeaderTitle:   "Анализ аниме",
		Heading:       "Экран анализа ещё не подключён",
		Message:       "Сервис анализа аниме не передан в веб-обработчик.",
		DetailLabel:   "Тип контента",
		DetailValue:   contentTypeLabel(domain.CategoryAnime),
	}
	h.renderTemplate(w, r, http.StatusNotImplemented, h.pages.handoffUnavailable, data, "handoff_unavailable")
}

func (h *appHandler) animeAnalysisURL(hash string) string {
	return fmt.Sprintf("%s/analysis?type=%s&hash=%s", h.prefix, domain.CategoryAnime, url.QueryEscape(hash))
}
