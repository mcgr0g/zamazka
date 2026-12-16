package web

import (
	_ "embed"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"

	"zamazka/internal/domain"
)

//go:embed templates/anime_analysis.html
var animeAnalysisTemplateSource string

type animePlaceholderView struct {
	Token       string
	Description string
}

type animeFileView struct {
	Index     int
	Path      string
	SizeLabel string
	RoleLabel string
	GroupName string
	IsMain    bool
	IsExtra   bool
	IsSkip    bool
}

type animeGroupView struct {
	Index                int
	Name                 string
	Enabled              bool
	Order                int
	CoverageCount        int
	TotalEpisodes        int
	MissingEpisodesLabel string
	UnmatchedTrackCount  int
}

type animeConflictGroupView struct {
	Index         int
	EpisodeNumber int
	EpisodeCode   string
	TargetName    string
	HasConflict   bool
	Videos        []animeFileView
}

type animeEpisodeTrackView struct {
	KindLabel  string
	Group      string
	Language   string
	SourcePath string
}

type animeEpisodePlanView struct {
	EpisodeNumber    int
	EpisodeCode      string
	TargetName       string
	VideoSourcePath  string
	Tracks           []animeEpisodeTrackView
	RemuxStatusLabel string
	RemuxStatusClass string
}

type animeAnalysisViewData struct {
	StylesheetURL              string
	BackURL                    string
	RetryURL                   string
	FormActionURL              string
	ApplyActionURL             string
	SnapshotURL                string
	ErrorMessage               string
	CanRetry                   bool
	TorrentHash                string
	TorrentName                string
	Category                   string
	DefaultStrategy            string
	TotalSizeLabel             string
	TotalFiles                 int
	IsIncomplete               bool
	IsSuccess                  bool
	IsConflicts                bool
	MatchedStrategyName        string
	MatchedPattern             string
	EditablePattern            string
	SampleFile                 string
	PosterFile                 string
	ExtraCount                 int
	FontCount                  int
	Title                      string
	Season                     string
	SeasonCode                 string
	Warnings                   []string
	Conflicts                  []string
	ValidationError            string
	VoiceGroups                []animeGroupView
	SubtitleGroups             []animeGroupView
	HasConflictsSection        bool
	ConflictGroups             []animeConflictGroupView
	MissingEpisodes            []int
	MissingEpisodesLabel       string
	UnmatchedTracks            []animeFileView
	UnrecognizedMedia          []animeFileView
	ExtraFiles                 []animeFileView
	FontFiles                  []animeFileView
	AllFiles                   []animeFileView
	Placeholders               []animePlaceholderView
	HasIncompleteRemuxHistory  bool
	ReusableEpisodesCount      int
	BuildEpisodesCount         int
	HasPlan                    bool
	PlanTitle                  string
	PlanSeasonCode             string
	PlanMatchedPattern         string
	PlanFirstTargetName        string
	PlanLastTargetName         string
	PlanRangeSummary           string
	PlanPartialAssembly        bool
	PlanEpisodesCount          int
	PlanEpisodes               []animeEpisodePlanView
	PlanPosterFile             string
	PlanExtraFiles             []string
	PlanFontFiles              []string
	PlanSelectedVoiceGroups    []string
	PlanSelectedSubtitleGroups []string
	PlanSkippedFiles           []string
	PlanUnavailableReason      string
}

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

	data := h.buildAnimeAnalysisViewData(&res, "")
	h.renderTemplate(w, r, http.StatusOK, h.pages.animeAnalysis, data, "anime_analysis")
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
	var status int
	var msg string
	var canRetry bool

	switch {
	case errors.Is(err, domain.ErrAnalysisDownloadNotFound):
		status = http.StatusNotFound
		msg = "Выбранная аниме-загрузка больше не найдена в qBittorrent. Вернитесь к списку загрузок и обновите его."
		canRetry = false
	case errors.Is(err, domain.ErrAnalysisQBittorrentUnavailable):
		status = http.StatusServiceUnavailable
		msg = "Не удалось подключиться к qBittorrent для анализа аниме. Проверьте доступность клиента и повторите попытку."
		canRetry = true
	default:
		h.logger.Error("anime analysis failed", "hash", hash, "err", err)
		status = http.StatusInternalServerError
		msg = "Не удалось выполнить анализ аниме-загрузки. Попробуйте повторить попытку."
		canRetry = true
	}

	data := animeAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryAnime),
		RetryURL:      h.animeAnalysisURL(hash),
		ErrorMessage:  msg,
		CanRetry:      canRetry,
		TorrentHash:   hash,
	}
	h.renderTemplate(w, r, status, h.pages.animeAnalysis, data, "anime_analysis")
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

func (h *appHandler) buildAnimeAnalysisViewData(res *domain.AnimeAnalysisResult, validationErr string) animeAnalysisViewData {
	defaultStrategy := res.DefaultStrategy
	if defaultStrategy == "" {
		defaultStrategy = domain.StrategyFlatRename
	}

	conflictGroups := buildAnimeConflictGroupsView(res)
	unmatchedTracks := toAnimeFileViews(res.UnmatchedTracks)
	unrecognizedMedia := toAnimeFileViews(res.UnrecognizedMedia)
	extraFiles := toAnimeFileViews(res.ExtraFiles)
	fontFiles := toAnimeFileViews(res.FontFiles)
	allFiles := toAnimeFileViews(res.AllFiles)

	data := animeAnalysisViewData{
		StylesheetURL:             h.prefix + staticBulmaSuffix,
		BackURL:                   h.downloadsListURL(domain.CategoryAnime),
		RetryURL:                  h.animeAnalysisURL(res.TorrentHash),
		FormActionURL:             h.prefix + "/analysis",
		ApplyActionURL:            h.prefix + "/analysis/apply",
		SnapshotURL:               h.animeSnapshotURL(res.TorrentHash),
		TorrentHash:               res.TorrentHash,
		TorrentName:               res.TorrentName,
		Category:                  res.Category,
		DefaultStrategy:           string(defaultStrategy),
		TotalSizeLabel:            formatSize(res.TotalSize),
		TotalFiles:                res.TotalFiles,
		IsIncomplete:              res.IsIncomplete,
		IsSuccess:                 res.State == domain.AnimeAnalysisStateSuccess,
		IsConflicts:               res.State == domain.AnimeAnalysisStateConflicts,
		MatchedStrategyName:       res.MatchedStrategyName,
		MatchedPattern:            res.MatchedPattern,
		EditablePattern:           res.EditablePattern,
		SampleFile:                res.SampleFile,
		PosterFile:                res.PosterFile,
		ExtraCount:                len(extraFiles),
		FontCount:                 len(fontFiles),
		Title:                     res.Title,
		Season:                    res.Season,
		SeasonCode:                res.SeasonCode,
		Warnings:                  res.Warnings,
		Conflicts:                 res.Conflicts,
		ValidationError:           validationErr,
		VoiceGroups:               toAnimeGroupViews(res.VoiceGroups),
		SubtitleGroups:            toAnimeGroupViews(res.SubtitleGroups),
		HasConflictsSection:       len(conflictGroups) > 0 || len(res.MissingEpisodes) > 0 || len(unmatchedTracks) > 0 || len(unrecognizedMedia) > 0,
		ConflictGroups:            conflictGroups,
		MissingEpisodes:           res.MissingEpisodes,
		MissingEpisodesLabel:      formatEpisodeCodes(res.MissingEpisodes),
		UnmatchedTracks:           unmatchedTracks,
		UnrecognizedMedia:         unrecognizedMedia,
		ExtraFiles:                extraFiles,
		FontFiles:                 fontFiles,
		AllFiles:                  allFiles,
		Placeholders:              defaultAnimePlaceholders(),
		HasIncompleteRemuxHistory: res.HasIncompleteRemuxHistory,
		ReusableEpisodesCount:     res.ReusableEpisodesCount,
		BuildEpisodesCount:        res.BuildEpisodesCount,
		PlanTitle:                 res.Title,
		PlanSeasonCode:            res.SeasonCode,
		PlanMatchedPattern:        res.MatchedPattern,
		PlanUnavailableReason:     res.PlanUnavailableReason,
	}

	if res.Plan != nil {
		populateAnimePlanViewData(&data, res.Plan, defaultStrategy)
	}

	return data
}

func populateAnimePlanViewData(data *animeAnalysisViewData, plan *domain.AnimeEnrichmentPlan, fallbackStrategy domain.AnimeStrategy) {
	data.HasPlan = true
	if plan.Title != "" {
		data.PlanTitle = plan.Title
	}
	if plan.SeasonCode != "" {
		data.PlanSeasonCode = plan.SeasonCode
	}
	if plan.MatchedPattern != "" {
		data.PlanMatchedPattern = plan.MatchedPattern
	}
	strategy := plan.DefaultStrategy
	if strategy == "" {
		strategy = fallbackStrategy
	}
	data.DefaultStrategy = string(strategy)
	data.PlanFirstTargetName = plan.FirstTargetName
	data.PlanLastTargetName = plan.LastTargetName
	data.PlanRangeSummary = plan.RangeSummary
	data.PlanPartialAssembly = plan.PartialAssembly
	data.PlanEpisodesCount = len(plan.Episodes)
	data.PlanPosterFile = plan.PosterFile
	if data.PosterFile == "" {
		data.PosterFile = plan.PosterFile
	}
	data.PlanExtraFiles = plan.ExtraFiles
	data.PlanFontFiles = plan.FontFiles
	data.PlanSelectedVoiceGroups = plan.SelectedVoiceGroups
	data.PlanSelectedSubtitleGroups = plan.SelectedSubtitleGroups
	data.PlanSkippedFiles = plan.SkippedFiles

	if plan.HasIncompleteRemuxHistory {
		data.HasIncompleteRemuxHistory = true
		data.ReusableEpisodesCount = plan.ReusableEpisodesCount
		data.BuildEpisodesCount = plan.BuildEpisodesCount
	}

	data.PlanEpisodes = make([]animeEpisodePlanView, 0, len(plan.Episodes))
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		targetName := ep.FlatVideoTarget
		if strategy == domain.StrategyRemux || targetName == "" {
			if ep.RemuxTargetName != "" {
				targetName = ep.RemuxTargetName
			}
		}

		tracks := make([]animeEpisodeTrackView, 0, len(ep.Tracks))
		for _, tr := range ep.Tracks {
			kindLabel := "Озвучка"
			if tr.Kind == domain.AnimeTrackKindSubtitles {
				kindLabel = "Субтитры"
			}
			tracks = append(tracks, animeEpisodeTrackView{
				KindLabel:  kindLabel,
				Group:      tr.Group,
				Language:   tr.Language,
				SourcePath: tr.SourcePath,
			})
		}

		statusLabel, statusClass := animeRemuxStatusDisplay(ep.RemuxStatus, ep.ReuseReady)
		data.PlanEpisodes = append(data.PlanEpisodes, animeEpisodePlanView{
			EpisodeNumber:    ep.EpisodeNumber,
			EpisodeCode:      ep.EpisodeCode,
			TargetName:       targetName,
			VideoSourcePath:  ep.VideoSourcePath,
			Tracks:           tracks,
			RemuxStatusLabel: statusLabel,
			RemuxStatusClass: statusClass,
		})
	}
}

func buildAnimeConflictGroupsView(res *domain.AnimeAnalysisResult) []animeConflictGroupView {
	source := res.ConflictGroups
	if len(source) == 0 {
		for _, g := range res.EpisodeGroups {
			if g.HasConflict || len(g.Videos) > 1 {
				source = append(source, g)
			}
		}
	}

	groups := make([]animeConflictGroupView, 0, len(source))
	for i := range source {
		g := &source[i]
		videos := make([]animeFileView, 0, len(g.Videos))
		for j := range g.Videos {
			v := &g.Videos[j]
			role := resolveConflictVideoRole(g, v)
			videos = append(videos, animeFileView{
				Index:     j,
				Path:      v.Path,
				SizeLabel: formatSize(v.Size),
				RoleLabel: animeRoleLabel(v.Role),
				IsMain:    role == domain.AnimeVideoRoleMain,
				IsExtra:   role == domain.AnimeVideoRoleExtra,
				IsSkip:    role == domain.AnimeVideoRoleSkip,
			})
		}
		groups = append(groups, animeConflictGroupView{
			Index:         i,
			EpisodeNumber: g.EpisodeNumber,
			EpisodeCode:   g.EpisodeCode,
			TargetName:    g.TargetName,
			HasConflict:   g.HasConflict,
			Videos:        videos,
		})
	}
	return groups
}

func resolveConflictVideoRole(g *domain.AnimeEpisodeConflictGroup, v *domain.AnimeFileEntry) domain.AnimeVideoRole {
	if role, ok := g.VideoRoles[v.Path]; ok {
		return role
	}
	if g.SelectedMain != "" {
		if v.Path == g.SelectedMain {
			return domain.AnimeVideoRoleMain
		}
		if v.Role == domain.AnimeFileRoleExtra {
			return domain.AnimeVideoRoleExtra
		}
		return domain.AnimeVideoRoleSkip
	}
	switch v.Role {
	case domain.AnimeFileRoleMain:
		return domain.AnimeVideoRoleMain
	case domain.AnimeFileRoleExtra:
		return domain.AnimeVideoRoleExtra
	default:
		return domain.AnimeVideoRoleSkip
	}
}

func toAnimeGroupViews(groups []domain.AnimeGroupSummary) []animeGroupView {
	out := make([]animeGroupView, 0, len(groups))
	for i, g := range groups {
		out = append(out, animeGroupView{
			Index:                i,
			Name:                 g.Name,
			Enabled:              g.Enabled,
			Order:                g.Order,
			CoverageCount:        g.CoverageCount,
			TotalEpisodes:        g.TotalEpisodes,
			MissingEpisodesLabel: formatEpisodeCodes(g.MissingEpisodeNumbers),
			UnmatchedTrackCount:  g.UnmatchedTrackCount,
		})
	}
	return out
}

const (
	warningTagClass       = "is-warning is-light"
	roleLabelMain         = "Основной"
	roleLabelSkip         = "Пропустить"
	roleLabelUnrecognized = "Не распознан"
	roleLabelIgnored      = "Игнорируется"
)

func toAnimeFileViews(files []domain.AnimeFileEntry) []animeFileView {
	out := make([]animeFileView, 0, len(files))
	for i := range files {
		f := &files[i]
		out = append(out, animeFileView{
			Index:     i,
			Path:      f.Path,
			SizeLabel: formatSize(f.Size),
			RoleLabel: animeRoleLabel(f.Role),
			GroupName: f.GroupName,
			IsMain:    f.Role == domain.AnimeFileRoleMain,
			IsExtra:   f.Role == domain.AnimeFileRoleExtra,
			IsSkip:    f.Role == domain.AnimeFileRoleSkip,
		})
	}
	return out
}

func animeRemuxStatusDisplay(status domain.AnimeEpisodeRemuxStatus, reuseReady bool) (label, cssClass string) {
	if status == domain.AnimeEpisodeRemuxStatusReuseReady || reuseReady {
		return "Готов к переиспользованию", "is-success is-light"
	}
	if status == domain.AnimeEpisodeRemuxStatusNeedsRebuild {
		return "Требуется пересборка", warningTagClass
	}
	return "Требуется сборка", "is-light"
}

func animeRoleLabel(role domain.AnimeFileRole) string {
	switch role {
	case domain.AnimeFileRoleMain:
		return roleLabelMain
	case domain.AnimeFileRoleExtra:
		return "Бонус (extra)"
	case domain.AnimeFileRoleAudio:
		return "Озвучка"
	case domain.AnimeFileRoleSubtitles:
		return "Субтитры"
	case domain.AnimeFileRolePoster:
		return "Постер"
	case domain.AnimeFileRoleFont:
		return "Шрифт"
	case domain.AnimeFileRoleIgnoredNonMedia:
		return roleLabelIgnored
	case domain.AnimeFileRoleUnrecognized:
		return roleLabelUnrecognized
	case domain.AnimeFileRoleUnmatchedTrack:
		return "Без видео"
	case domain.AnimeFileRoleSkip:
		return roleLabelSkip
	default:
		return string(role)
	}
}

func defaultAnimePlaceholders() []animePlaceholderView {
	return []animePlaceholderView{
		{Token: "%t", Description: "Название аниме"},
		{Token: "%s", Description: "Номер сезона"},
		{Token: "%e", Description: "Номер серии (обязателен для разбора)"},
		{Token: "%g", Description: "Аниме-группа"},
		{Token: "%v", Description: "Версия или качество (опционально)"},
		{Token: "%*", Description: "Прочий текст"},
	}
}

func (h *appHandler) animeAnalysisURL(hash string) string {
	return fmt.Sprintf("%s/analysis?type=%s&hash=%s", h.prefix, domain.CategoryAnime, url.QueryEscape(hash))
}

func (h *appHandler) animeSnapshotURL(hash string) string {
	return fmt.Sprintf("%s/analysis/snapshot?type=%s&hash=%s", h.prefix, domain.CategoryAnime, url.QueryEscape(hash))
}
