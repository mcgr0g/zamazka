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
	SelectedStrategy           string
	StrategyError              string
	TotalSizeLabel             string
	TotalFiles                 int
	IsIncomplete               bool
	IsSuccess                  bool
	IsConflicts                bool
	ManualSubmitted            bool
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
	HasPreparedFinalization    bool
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
	PlanJSON                   string
	PlanUnavailableReason      string
	ExternalLookup             externalLookupBlockView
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

	lookupReturn := isLookupReturnPost(r)
	req := parseAnimeAnalysisRequest(r, hash, resolveAnimePostManualSubmitted(r))
	res, err := h.animeAnalysis.AnalyzeAnime(r.Context(), req)
	if err != nil {
		if validationMsg := animeValidationMessage(err); validationMsg != "" {
			h.renderAnimeValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	if lookupReturn && res.State == domain.AnimeAnalysisStateUnrecognized {
		overlaySeriesFormMeta(r, req.Title, req.Season, &res.Title, &res.Season)
	}

	data := h.buildAnimeAnalysisViewData(&res, "")
	data.ManualSubmitted = req.ManualSubmitted
	data.SnapshotURL = h.animeSnapshotURLForRequest(&req)
	restoreAnimeSelectedStrategy(r, &data)
	if lookupReturn {
		applyAnimeGroupPreferencesToViewData(data.VoiceGroups, req.VoiceGroups)
		applyAnimeGroupPreferencesToViewData(data.SubtitleGroups, req.SubtitleGroups)
		applyAnimeEpisodeSelectionsToViewData(&data, req.EpisodeSelections)
	}
	h.renderTemplate(w, r, http.StatusOK, h.pages.animeAnalysis, data, "anime_analysis")
}

func restoreAnimeSelectedStrategy(r *http.Request, data *animeAnalysisViewData) {
	if sel, stratErr := parseAnimeStrategy(r.PostForm.Get("selected_strategy")); stratErr == nil && sel != "" {
		data.SelectedStrategy = string(sel)
	}
}

func (h *appHandler) handleAnimeSnapshotGet(w http.ResponseWriter, r *http.Request, hash string) {
	if h.animeAnalysis == nil {
		h.renderAnimeUnavailableHandoff(w, r)
		return
	}

	req := parseAnimeRequestFromQuery(r, hash)
	snap, err := h.animeAnalysis.BuildAnimeSnapshot(r.Context(), req)
	if err != nil {
		if validationMsg := animeValidationMessage(err); validationMsg != "" {
			h.renderAnimeValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	h.writeSnapshotJSON(w, r, hash, snap, "anime")
}

func (h *appHandler) handleAnimeApplyPost(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PostForm.Get("hash"))
	rawPlanJSON := strings.TrimSpace(r.PostForm.Get("plan_json"))
	if rawPlanJSON != "" {
		h.handleAnimeApplyFromPlanJSON(w, r, hash, rawPlanJSON)
		return
	}
	if h.applyProcessing != nil {
		h.renderAnimeApplyBadRequest(w, r, hash, "Не передан подтверждённый план обогащения. Повторите анализ загрузки перед применением.")
		return
	}
	if h.animeAnalysis == nil {
		h.renderAnimeUnavailableHandoff(w, r)
		return
	}
	if hash == "" {
		h.renderAnimeAnalysisBadRequest(w, r, "Для подтверждения плана не хватает идентификатора аниме-загрузки.")
		return
	}

	manualSubmitted := r.PostForm.Has("pattern")
	if r.PostForm.Has("manual") {
		manualSubmitted = r.PostForm.Get("manual") == "1"
	}

	req := parseAnimeAnalysisRequest(r, hash, manualSubmitted)
	res, err := h.animeAnalysis.AnalyzeAnime(r.Context(), req)
	if err != nil {
		if validationMsg := animeValidationMessage(err); validationMsg != "" {
			h.renderAnimeValidationError(w, r, &req, validationMsg)
			return
		}
		h.renderAnimeAnalysisError(w, r, hash, err)
		return
	}

	if res.Plan == nil {
		reason := strings.TrimSpace(res.PlanUnavailableReason)
		if reason == "" {
			reason = "План обогащения недоступен для подтверждения. Уточните обязательные сведения и повторите анализ."
		}
		data := h.buildAnimeAnalysisViewData(&res, reason)
		data.ManualSubmitted = req.ManualSubmitted
		data.SnapshotURL = h.animeSnapshotURLForRequest(&req)
		h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.animeAnalysis, data, "anime_analysis")
		return
	}

	selectedStrategy, strategyErr := parseAnimeStrategy(r.PostForm.Get("strategy"))
	if strategyErr != nil {
		data := h.buildAnimeAnalysisViewData(&res, "")
		data.ManualSubmitted = req.ManualSubmitted
		data.SnapshotURL = h.animeSnapshotURLForRequest(&req)
		data.StrategyError = "Некорректная стратегия обработки аниме. Выберите flat-rename или переупаковку (remux)."
		h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.animeAnalysis, data, "anime_analysis")
		return
	}
	if selectedStrategy != "" {
		res.Plan.SelectedStrategy = selectedStrategy
	}

	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"
	h.dispatchAnimeApply(w, r, res.Plan, dryRun, &req)
}

func (h *appHandler) handleAnimeApplyFromPlanJSON(w http.ResponseWriter, r *http.Request, hash, rawPlanJSON string) {
	var plan domain.AnimeEnrichmentPlan
	if err := json.Unmarshal([]byte(rawPlanJSON), &plan); err != nil {
		h.renderAnimeApplyBadRequest(w, r, hash, "Некорректные данные подтверждённого плана аниме. Повторите анализ загрузки.")
		return
	}

	planHash := strings.TrimSpace(plan.TorrentHash)
	if hash == "" {
		hash = planHash
	}
	if hash == "" {
		h.renderAnimeApplyBadRequest(w, r, "", "Для подтверждения плана не хватает идентификатора аниме-загрузки.")
		return
	}
	if planHash == "" {
		plan.TorrentHash = hash
	} else if planHash != hash {
		h.renderAnimeApplyBadRequest(w, r, hash, "Идентификатор загрузки в форме не совпадает с подтверждённым планом. Повторите анализ загрузки.")
		return
	}

	selectedStrategy, strategyErr := parseAnimeStrategy(r.PostForm.Get("strategy"))
	if strategyErr != nil {
		h.renderAnimeProcessError(w, r, hash, true, strategyErr)
		return
	}
	if selectedStrategy != "" {
		plan.SelectedStrategy = selectedStrategy
	}

	dryRun := strings.TrimSpace(r.PostForm.Get("dry_run")) == "1"
	h.dispatchAnimeApply(w, r, &plan, dryRun, nil)
}

func (h *appHandler) dispatchAnimeApply(
	w http.ResponseWriter,
	r *http.Request,
	plan *domain.AnimeEnrichmentPlan,
	dryRun bool,
	analysisReq *domain.AnimeAnalysisRequest,
) {
	if h.animeApplyHandler != nil {
		h.animeApplyHandler(w, r, *plan, dryRun)
		return
	}
	if h.applyProcessing != nil {
		h.executeAnimeApply(w, r, plan, dryRun)
		return
	}
	if h.animeProcessing != nil {
		h.executeAnimeProcess(w, r, plan, dryRun, analysisReq)
		return
	}

	detailLabel := "Тип контента"
	detailValue := contentTypeLabel(domain.CategoryAnime)
	if plan.RangeSummary != "" {
		detailLabel = "Диапазон имён Jellyfin"
		detailValue = plan.RangeSummary
	}

	h.renderApplyUnavailableHandoff(
		w,
		r,
		h.animeAnalysisURL(plan.TorrentHash),
		dryRun,
		"Подготовленный план обогащения аниме передан корректно, но выполнение обработки будет подключено на этапе anime-processing.",
		"Запрос пробного запуска (DryRun) по подготовленному плану аниме передан корректно, но проверка без изменений будет подключена на этапе apply-processing.",
		detailLabel,
		detailValue,
	)
}

func (h *appHandler) renderAnimeValidationError(w http.ResponseWriter, r *http.Request, req *domain.AnimeAnalysisRequest, validationMsg string) {
	reanalyzeReq := domain.AnimeAnalysisRequest{
		TorrentHash: req.TorrentHash,
		Title:       req.Title,
		Season:      req.Season,
	}
	if req.ManualSubmitted && strings.TrimSpace(req.Pattern) != "" {
		reanalyzeReq.ManualSubmitted = true
		reanalyzeReq.Pattern = req.Pattern
	}

	res, err := h.animeAnalysis.AnalyzeAnime(r.Context(), reanalyzeReq)
	if err != nil {
		h.renderAnimeAnalysisError(w, r, req.TorrentHash, err)
		return
	}

	if req.ManualSubmitted {
		res.EditablePattern = strings.TrimSpace(req.Pattern)
	}
	if r.PostForm.Has("title") {
		res.Title = strings.TrimSpace(req.Title)
	} else if v := strings.TrimSpace(req.Title); v != "" {
		res.Title = v
	}
	if r.PostForm.Has("season") {
		res.Season = strings.TrimSpace(req.Season)
	} else if v := strings.TrimSpace(req.Season); v != "" {
		res.Season = v
	}

	snapshotReq := reanalyzeReq
	snapshotReq.VoiceGroups = req.VoiceGroups
	snapshotReq.SubtitleGroups = req.SubtitleGroups

	data := h.buildAnimeAnalysisViewData(&res, validationMsg)
	data.HasPlan = false
	data.PlanJSON = ""
	data.ManualSubmitted = req.ManualSubmitted && (strings.TrimSpace(req.Pattern) != "" || !r.PostForm.Has("manual") || strings.TrimSpace(r.PostForm.Get("manual")) == "1")
	data.SnapshotURL = h.animeSnapshotURLForRequest(&snapshotReq)
	restoreAnimeSelectedStrategy(r, &data)
	applyAnimeGroupPreferencesToViewData(data.VoiceGroups, req.VoiceGroups)
	applyAnimeGroupPreferencesToViewData(data.SubtitleGroups, req.SubtitleGroups)
	applyAnimeEpisodeSelectionsToViewData(&data, req.EpisodeSelections)
	h.renderTemplate(w, r, http.StatusUnprocessableEntity, h.pages.animeAnalysis, data, "anime_analysis")
}

func (h *appHandler) renderAnimeAnalysisBadRequest(w http.ResponseWriter, r *http.Request, message string) {
	data := animeAnalysisViewData{
		StylesheetURL: h.prefix + staticBulmaSuffix,
		BackURL:       h.downloadsListURL(domain.CategoryAnime),
		ErrorMessage:  message,
	}
	h.renderTemplate(w, r, http.StatusBadRequest, h.pages.animeAnalysis, data, "anime_analysis")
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
	case errors.Is(err, domain.ErrAnalysisQBittorrentRejected):
		status = http.StatusBadGateway
		msg = "qBittorrent отклонил запрос данных аниме. Проверьте настройки клиента и журнал приложения."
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
		SelectedStrategy:          string(defaultStrategy),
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
		HasPreparedFinalization:   res.HasPreparedFinalization,
		ReusableEpisodesCount:     res.ReusableEpisodesCount,
		BuildEpisodesCount:        res.BuildEpisodesCount,
		PlanTitle:                 res.Title,
		PlanSeasonCode:            res.SeasonCode,
		PlanMatchedPattern:        res.MatchedPattern,
		PlanUnavailableReason:     res.PlanUnavailableReason,
		ExternalLookup:            h.buildExternalLookupBlock(res.Title, h.prefix+analysisLookupSuffix, lookupFilesLabelAnalysis),
	}

	if res.Plan != nil {
		populateAnimePlanViewData(&data, res.Plan, defaultStrategy)
		data.PlanJSON = marshalAnimePlanJSON(res.Plan, h.logger)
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
	selectedStrategy := plan.EffectiveStrategy()
	if selectedStrategy == "" {
		selectedStrategy = strategy
	}
	data.SelectedStrategy = string(selectedStrategy)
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

// animeSnapshotURLForRequest добавляет к ссылке на снимок текущие ручные правки, настройки групп и роли спорных видео.
func (h *appHandler) animeSnapshotURLForRequest(req *domain.AnimeAnalysisRequest) string {
	base := h.animeSnapshotURL(req.TorrentHash)
	hasTitle := strings.TrimSpace(req.Title) != ""
	hasSeason := strings.TrimSpace(req.Season) != ""
	if !req.ManualSubmitted && !hasTitle && !hasSeason && len(req.VoiceGroups) == 0 && len(req.SubtitleGroups) == 0 && len(req.EpisodeSelections) == 0 {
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
	appendAnimeGroupQuery(q, "vg", req.VoiceGroups)
	appendAnimeGroupQuery(q, "sg", req.SubtitleGroups)
	for _, sel := range req.EpisodeSelections {
		for _, v := range sel.Videos {
			q.Add("ep_role", fmt.Sprintf("%d:%s:%s", sel.EpisodeNumber, v.Role, v.Path))
		}
	}
	if len(q) == 0 {
		return base
	}
	return base + "&" + q.Encode()
}

func appendAnimeGroupQuery(q url.Values, key string, groups []domain.AnimeGroupPreference) {
	for _, g := range groups {
		enabled := "0"
		if g.Enabled {
			enabled = "1"
		}
		q.Add(key, fmt.Sprintf("%s:%d:%s", enabled, g.Order, g.Name))
	}
}

func parseAnimeRequestFromQuery(r *http.Request, hash string) domain.AnimeAnalysisRequest {
	q := r.URL.Query()
	req := domain.AnimeAnalysisRequest{
		TorrentHash:       hash,
		Title:             q.Get("title"),
		Season:            q.Get("season"),
		VoiceGroups:       parseAnimeGroupPrefsFromQuery(q["vg"]),
		SubtitleGroups:    parseAnimeGroupPrefsFromQuery(q["sg"]),
		EpisodeSelections: parseAnimeEpisodeSelectionsFromQuery(q["ep_role"]),
	}
	if q.Get("manual") == "1" && strings.TrimSpace(q.Get("pattern")) != "" {
		req.ManualSubmitted = true
		req.Pattern = q.Get("pattern")
	}
	return req
}

func parseAnimeGroupPrefsFromQuery(raw []string) []domain.AnimeGroupPreference {
	var prefs []domain.AnimeGroupPreference
	for i, item := range raw {
		parts := strings.SplitN(item, ":", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		order, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			order = i + 1
		}
		prefs = append(prefs, domain.AnimeGroupPreference{
			Name:    parts[2],
			Enabled: parts[0] == "1",
			Order:   order,
		})
	}
	return prefs
}

func parseAnimeEpisodeSelectionsFromQuery(raw []string) []domain.AnimeEpisodeSelection {
	byEp := make(map[int][]domain.AnimeVideoSelection)
	var epOrder []int
	for _, item := range raw {
		parts := strings.SplitN(item, ":", 3)
		if len(parts) != 3 || parts[2] == "" {
			continue
		}
		epNum, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		if _, exists := byEp[epNum]; !exists {
			epOrder = append(epOrder, epNum)
		}
		byEp[epNum] = append(byEp[epNum], domain.AnimeVideoSelection{
			Path: parts[2],
			Role: parseAnimeVideoRole(parts[1]),
		})
	}
	if len(epOrder) == 0 {
		return nil
	}
	out := make([]domain.AnimeEpisodeSelection, 0, len(epOrder))
	for _, epNum := range epOrder {
		out = append(out, domain.AnimeEpisodeSelection{
			EpisodeNumber: epNum,
			Videos:        byEp[epNum],
		})
	}
	return out
}

func resolveAnimePostManualSubmitted(r *http.Request) bool {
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

func parseAnimeAnalysisRequest(r *http.Request, hash string, manualSubmitted bool) domain.AnimeAnalysisRequest {
	return domain.AnimeAnalysisRequest{
		TorrentHash:       hash,
		ManualSubmitted:   manualSubmitted,
		Pattern:           r.PostForm.Get("pattern"),
		Title:             r.PostForm.Get("title"),
		Season:            r.PostForm.Get("season"),
		VoiceGroups:       parseAnimeGroupPreferencesFromPost(r, "voice_group"),
		SubtitleGroups:    parseAnimeGroupPreferencesFromPost(r, "sub_group"),
		EpisodeSelections: parseAnimeEpisodeSelectionsFromPost(r),
	}
}

func parseAnimeGroupPreferencesFromPost(r *http.Request, prefix string) []domain.AnimeGroupPreference {
	var prefs []domain.AnimeGroupPreference
	for i := 0; ; i++ {
		nameKey := fmt.Sprintf("%s_name_%d", prefix, i)
		if !r.PostForm.Has(nameKey) {
			break
		}
		name := r.PostForm.Get(nameKey)
		if name == "" {
			continue
		}
		enabledVal := strings.TrimSpace(r.PostForm.Get(fmt.Sprintf("%s_enabled_%d", prefix, i)))
		enabled := enabledVal == "1" || enabledVal == "true" || enabledVal == "on"
		order, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get(fmt.Sprintf("%s_order_%d", prefix, i))))
		if err != nil {
			order = i + 1
		}
		prefs = append(prefs, domain.AnimeGroupPreference{
			Name:    name,
			Enabled: enabled,
			Order:   order,
		})
	}
	return prefs
}

func parseAnimeEpisodeSelectionsFromPost(r *http.Request) []domain.AnimeEpisodeSelection {
	var selections []domain.AnimeEpisodeSelection
	for i := 0; ; i++ {
		epNumKey := fmt.Sprintf("ep_num_%d", i)
		if !r.PostForm.Has(epNumKey) {
			break
		}
		epNum, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get(epNumKey)))
		if err != nil {
			continue
		}

		var videos []domain.AnimeVideoSelection
		for j := 0; ; j++ {
			pathKey := fmt.Sprintf("ep_%d_path_%d", i, j)
			roleKey := fmt.Sprintf("ep_%d_role_%d", i, j)
			if !r.PostForm.Has(pathKey) && !r.PostForm.Has(roleKey) {
				break
			}
			path := r.PostForm.Get(pathKey)
			if path == "" {
				continue
			}
			videos = append(videos, domain.AnimeVideoSelection{
				Path: path,
				Role: parseAnimeVideoRole(r.PostForm.Get(roleKey)),
			})
		}

		selections = append(selections, domain.AnimeEpisodeSelection{
			EpisodeNumber: epNum,
			Videos:        videos,
		})
	}
	return selections
}

func parseAnimeVideoRole(raw string) domain.AnimeVideoRole {
	switch strings.TrimSpace(raw) {
	case string(domain.AnimeVideoRoleMain):
		return domain.AnimeVideoRoleMain
	case string(domain.AnimeVideoRoleExtra):
		return domain.AnimeVideoRoleExtra
	default:
		return domain.AnimeVideoRoleSkip
	}
}

func applyAnimeGroupPreferencesToViewData(groups []animeGroupView, prefs []domain.AnimeGroupPreference) {
	if len(groups) == 0 || len(prefs) == 0 {
		return
	}
	byName := make(map[string]domain.AnimeGroupPreference, len(prefs))
	for _, p := range prefs {
		byName[p.Name] = p
	}
	for i := range groups {
		if pref, ok := byName[groups[i].Name]; ok {
			groups[i].Enabled = pref.Enabled
			groups[i].Order = pref.Order
		}
	}
}

func applyAnimeEpisodeSelectionsToViewData(data *animeAnalysisViewData, selections []domain.AnimeEpisodeSelection) {
	if len(selections) == 0 || len(data.ConflictGroups) == 0 {
		return
	}
	byEp := make(map[int]map[string]domain.AnimeVideoRole, len(selections))
	for _, sel := range selections {
		if len(sel.Videos) == 0 {
			continue
		}
		roleByPath := make(map[string]domain.AnimeVideoRole, len(sel.Videos))
		for _, v := range sel.Videos {
			roleByPath[v.Path] = v.Role
		}
		byEp[sel.EpisodeNumber] = roleByPath
	}

	for i := range data.ConflictGroups {
		g := &data.ConflictGroups[i]
		roleByPath, ok := byEp[g.EpisodeNumber]
		if !ok {
			continue
		}
		for j := range g.Videos {
			role, hasRole := roleByPath[g.Videos[j].Path]
			if !hasRole {
				continue
			}
			g.Videos[j].IsMain = role == domain.AnimeVideoRoleMain
			g.Videos[j].IsExtra = role == domain.AnimeVideoRoleExtra
			g.Videos[j].IsSkip = role == domain.AnimeVideoRoleSkip
		}
	}
}

func parseAnimeStrategy(raw string) (domain.AnimeStrategy, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	switch domain.AnimeStrategy(trimmed) {
	case domain.StrategyFlatRename:
		return domain.StrategyFlatRename, nil
	case domain.StrategyRemux:
		return domain.StrategyRemux, nil
	default:
		return "", fmt.Errorf("%w: %q", domain.ErrAnimeProcInvalidStrategy, trimmed)
	}
}

func animeValidationMessage(err error) string {
	return seriesValidationMessage(err)
}
