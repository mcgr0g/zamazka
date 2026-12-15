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
	PlanSeasonCode        string
	PlanMatchedPattern    string
	PlanFirstTargetName   string
	PlanLastTargetName    string
	PlanRangeSummary      string
	PlanPartialAssembly   bool
	PlanChangesCount      int
	PlanChanges           []seriesRenameChangeView
	PlanSkippedFiles      []string
	PlanUnavailableReason string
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

func (h *appHandler) renderSeriesAnalysisError(w http.ResponseWriter, r *http.Request, hash string, err error) {
	status := http.StatusServiceUnavailable
	msg := "Не удалось подключиться к qBittorrent для анализа сериала. Проверьте доступность клиента и повторите попытку."
	canRetry := true

	if errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
		status = http.StatusNotFound
		msg = "Выбранная загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
		canRetry = false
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
		MissingEpisodesLabel:  formatEpisodeCodes(res.MissingEpisodes),
		UnrecognizedVideos:    unrecognized,
		AllFiles:              allFiles,
		Placeholders:          defaultSeriesPlaceholders(),
		PlanTitle:             res.Title,
		PlanSeasonCode:        res.SeasonCode,
		PlanMatchedPattern:    res.MatchedPattern,
		PlanUnavailableReason: res.PlanUnavailableReason,
	}

	if res.Plan != nil {
		data.HasPlan = true
		if res.Plan.Title != "" {
			data.PlanTitle = res.Plan.Title
		}
		if res.Plan.SeasonCode != "" {
			data.PlanSeasonCode = res.Plan.SeasonCode
		}
		if res.Plan.MatchedPattern != "" {
			data.PlanMatchedPattern = res.Plan.MatchedPattern
		}
		data.PlanFirstTargetName = res.Plan.FirstTargetName
		data.PlanLastTargetName = res.Plan.LastTargetName
		data.PlanRangeSummary = res.Plan.RangeSummary
		data.PlanPartialAssembly = res.Plan.PartialAssembly
		data.PlanChangesCount = len(res.Plan.Changes)
		data.PlanSkippedFiles = res.Plan.SkippedFiles
		data.PlanChanges = make([]seriesRenameChangeView, 0, len(res.Plan.Changes))
		for k, ch := range res.Plan.Changes {
			data.PlanChanges = append(data.PlanChanges, seriesRenameChangeView{
				Index:         k,
				EpisodeNumber: ch.EpisodeNumber,
				SourcePath:    ch.SourcePath,
				TargetPath:    ch.TargetPath,
				TargetName:    ch.TargetName,
			})
		}
	}

	return data
}

func (h *appHandler) seriesAnalysisURL(hash string) string {
	return fmt.Sprintf("%s/analysis?type=%s&hash=%s", h.prefix, domain.CategorySerial, url.QueryEscape(hash))
}

func (h *appHandler) seriesSnapshotURL(hash string) string {
	return fmt.Sprintf("%s/analysis/snapshot?type=%s&hash=%s", h.prefix, domain.CategorySerial, url.QueryEscape(hash))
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
