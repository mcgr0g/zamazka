package postactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const (
	kindEpisode    = "episode"
	kindTrack      = "track"
	kindPoster     = "poster"
	kindExtra      = "extra"
	kindMovie      = "movie"
	tempTagLen     = 8
	yearDigitCount = 4
)

var (
	seasonEpisodeCodeRe   = regexp.MustCompile(`(?i)S\d+E(\d+)`)
	fallbackEpisodeCodeRe = regexp.MustCompile(`(?i)(?:S\d+)?E(\d+)`)
)

// LoadEditForm загружает форму правки названия/паттерна с проверкой доступности и исходными именами.
func (s *Service) LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: invalid history key", domain.ErrPostActionInvalidRequest)
	}

	rec, err := s.repo.GetCompletedForPostActions(ctx, key)
	if err != nil {
		return nil, err
	}

	avail := s.inspectAvailability(ctx, rec)
	view := buildBaseEditView(rec, &avail)
	return view, nil
}

// PreviewRename рассчитывает план повторного переименования строго от исходных имён без мутаций.
func (s *Service) PreviewRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionEditView, error) {
	if req == nil || !req.Key.Valid() {
		return nil, fmt.Errorf("%w: invalid rename request", domain.ErrPostActionInvalidRequest)
	}

	rec, err := s.repo.GetCompletedForPostActions(ctx, req.Key)
	if err != nil {
		return nil, err
	}

	avail := s.inspectAvailability(ctx, rec)
	view := buildBaseEditView(rec, &avail)
	if !avail.available {
		return view, avail.err
	}

	plan, planErr := s.buildRenamePlan(ctx, rec, avail.torrentView, req)
	if planErr != nil {
		view.Title = strings.TrimSpace(req.Title)
		view.Year = strings.TrimSpace(req.Year)
		view.MovieVersion = strings.TrimSpace(req.MovieVersion)
		view.Season = strings.TrimSpace(req.Season)
		if pat := strings.TrimSpace(req.Pattern); pat != "" {
			view.Pattern = pat
			view.EditablePattern = pat
		}
		view.ValidationError = planErr.Error()
		return view, planErr
	}

	applyPlanToEditView(view, plan)
	return view, nil
}

// ApplyRename выполняет пробный запуск (DryRun) или фактическое переименование с обновлением истории.
func (s *Service) ApplyRename(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
	if req == nil || !req.Key.Valid() {
		return nil, fmt.Errorf("%w: invalid rename request", domain.ErrPostActionInvalidRequest)
	}
	if req.DryRun {
		return s.applyRenameDryRun(ctx, req)
	}
	if req.Revision.Empty() {
		return nil, fmt.Errorf("%w: revision is required", domain.ErrPostActionInvalidRequest)
	}

	rec, release, err := s.loadRecordForMutation(ctx, req.Key, req.Revision)
	if err != nil {
		s.logAction(ctx, req.Key, actionRename, "lock_revision", err)
		return nil, err
	}
	defer release()

	avail := s.inspectAvailability(ctx, rec)
	if !avail.available {
		s.logAction(ctx, req.Key, actionRename, "availability", avail.err)
		return nil, avail.err
	}

	plan, err := s.buildRenamePlan(ctx, rec, avail.torrentView, req)
	if err != nil {
		s.logAction(ctx, req.Key, actionRename, "plan", err)
		return nil, err
	}

	// После проверки ревизии, доступности и плана не обрываем мутации при закрытии браузера;
	// выполнение ограничивается контекстом жизненного цикла приложения и таймаутом.
	if err := ctx.Err(); err != nil {
		s.logAction(context.WithoutCancel(ctx), req.Key, actionRename, "pre_execute", err)
		return nil, err
	}
	mutCtx, cancelMut := s.mutationContext()
	defer cancelMut()
	return s.executeRenamePlan(mutCtx, rec, plan)
}

func (s *Service) applyRenameDryRun(ctx context.Context, req *domain.PostActionRenameRequest) (*domain.PostActionRenameOutcome, error) {
	rec, err := s.repo.GetCompletedForPostActions(ctx, req.Key)
	if err != nil {
		s.logAction(ctx, req.Key, actionRenameDryRun, "load", err)
		return nil, err
	}
	avail := s.inspectAvailability(ctx, rec)
	if !avail.available {
		s.logAction(ctx, req.Key, actionRenameDryRun, "availability", avail.err)
		return nil, avail.err
	}
	plan, err := s.buildRenamePlan(ctx, rec, avail.torrentView, req)
	if err != nil {
		s.logAction(ctx, req.Key, actionRenameDryRun, "plan", err)
		return nil, err
	}

	ops := append([]domain.PostActionPlannedRename(nil), plan.plannedRenames...)
	if plan.singleFilePosterRename != nil {
		ops = append(ops, *plan.singleFilePosterRename)
	}
	s.logAction(ctx, req.Key, actionRenameDryRun, "blueprint", nil,
		"operations_count", len(ops),
		"dir_will_move", plan.dirWillMove,
		"will_recreate_nfo", plan.willRecreateNFO,
	)

	return &domain.PostActionRenameOutcome{
		Key:              req.Key,
		DryRun:           true,
		Completed:        true,
		Title:            plan.title,
		Subtitle:         plan.subtitle,
		CurrentTargetDir: plan.currentTargetDir,
		NewTargetDir:     plan.newTargetDir,
		Operations:       ops,
		Warnings:         plan.warnings,
	}, nil
}

type plannedRemuxEpisode struct {
	episodeNum     int
	targetFilePath string
}

type computedRenamePlan struct {
	title                  string
	subtitle               string
	year                   string
	movieVersion           string
	seasonNum              int
	seasonCode             string
	pattern                string
	mode                   string
	currentTargetDir       string
	newTargetDir           string
	dirWillMove            bool
	isRemux                bool
	mediaRoot              string
	plannedRenames         []domain.PostActionPlannedRename
	singleFilePosterRename *domain.PostActionPlannedRename
	oldPosterArtifact      *domain.ExternalArtifact
	oldNFOArtifact         *domain.ExternalArtifact
	willRecreateNFO        bool
	newNFOPath             string
	newNFOEpisodeNum       int
	plannedRemuxEpisodes   []plannedRemuxEpisode
	hasChanges             bool
	warnings               []string
	updatedRenames         []domain.HistoryRename
}

func buildBaseEditView(rec *domain.PostActionRecord, avail *availabilityState) *domain.PostActionEditView {
	originals := make([]string, 0, len(rec.Completed.Fact.Renames))
	for i := range rec.Completed.Fact.Renames {
		originals = append(originals, rec.Completed.Fact.Renames[i].SourceName)
	}

	currentDir := rec.Completed.Fact.TargetPath
	if isRemuxRecord(rec) {
		currentDir = rec.TargetPath
	} else if currentDir == "" {
		currentDir = rec.SavePath
	}

	season := ""
	switch rec.Completed.Summary.Key.ContentType {
	case domain.CategorySerial:
		season = extractSerialSeasonLabel(rec)
	case domain.CategoryAnime:
		if rec.Season > 0 {
			season = fmt.Sprintf("S%02d", rec.Season)
		} else {
			season = rec.Completed.Fact.Summary.Subtitle
		}
	}

	nfoArt := findOwnNFOArtifact(rec)
	view := &domain.PostActionEditView{
		Key:              rec.Completed.Summary.Key,
		Revision:         rec.Completed.Summary.Revision,
		ContentType:      rec.Completed.Summary.Key.ContentType,
		Strategy:         rec.Strategy,
		Title:            rec.Title,
		Subtitle:         rec.Completed.Fact.Summary.Subtitle,
		Season:           season,
		Year:             rec.Year,
		MovieVersion:     firstNonEmpty(rec.MovieVersion, rec.Completed.Fact.MovieVersion),
		Pattern:          rec.CustomPattern,
		EditablePattern:  rec.CustomPattern,
		OriginalNames:    originals,
		Available:        avail.available,
		BlockedCode:      avail.blockedCode,
		BlockedReason:    avail.blockedReason,
		CurrentTargetDir: currentDir,
		PlannedTargetDir: currentDir,
		HasNFO:           nfoArt != nil,
	}
	if nfoArt != nil {
		view.NFOFileName = filepath.Base(nfoArt.FilePath)
	}
	return view
}

func applyPlanToEditView(view *domain.PostActionEditView, plan *computedRenamePlan) {
	view.Title = plan.title
	view.Subtitle = plan.subtitle
	view.Year = plan.year
	view.MovieVersion = plan.movieVersion
	if plan.seasonCode != "" {
		view.Season = plan.seasonCode
	}
	view.Pattern = plan.pattern
	view.EditablePattern = plan.pattern
	view.CurrentTargetDir = plan.currentTargetDir
	view.PlannedTargetDir = plan.newTargetDir
	view.DirWillMove = plan.dirWillMove
	view.WillRecreateNFO = plan.willRecreateNFO
	view.SingleFilePosterRename = plan.singleFilePosterRename
	view.PlannedRenames = plan.plannedRenames
	view.HasChanges = plan.hasChanges
	view.Warnings = plan.warnings
}

func (s *Service) buildRenamePlan(
	ctx context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	req *domain.PostActionRenameRequest,
) (*computedRenamePlan, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" || domain.SanitizePathComponent(title) == "" {
		return nil, fmt.Errorf("%w: title is required", domain.ErrPostActionInvalidInput)
	}

	effectivePattern := strings.TrimSpace(req.Pattern)
	if effectivePattern == "" {
		effectivePattern = strings.TrimSpace(rec.CustomPattern)
	}
	patternChanged := effectivePattern != "" && effectivePattern != strings.TrimSpace(rec.CustomPattern)

	mode := strings.TrimSpace(rec.Mode)
	if mode == "" {
		mode = string(domain.ModeAuto)
	}
	if patternChanged {
		mode = string(domain.ModeManual)
	}

	var (
		plan *computedRenamePlan
		err  error
	)
	switch rec.Completed.Summary.Key.ContentType {
	case domain.CategoryKino:
		plan, err = s.planKinoRename(ctx, rec, torrentView, title, req.Year, req.MovieVersion, effectivePattern, patternChanged, mode)
	case domain.CategorySerial:
		plan, err = s.planSerialRename(ctx, rec, torrentView, title, req.Season, effectivePattern, patternChanged, mode)
	case domain.CategoryAnime:
		if rec.Strategy == domain.StrategyRemux {
			plan, err = s.planAnimeRemuxRename(ctx, rec, title, req.Season, effectivePattern, patternChanged, mode)
		} else {
			plan, err = s.planAnimeFlatRename(ctx, rec, torrentView, title, req.Season, effectivePattern, patternChanged, mode)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported content type", domain.ErrPostActionInvalidRequest)
	}
	if err != nil {
		return nil, err
	}

	if err := s.attachNFOAndChangeFlags(ctx, rec, torrentView, plan, patternChanged); err != nil {
		return nil, err
	}
	return plan, nil
}

func (s *Service) planKinoRename(
	ctx context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	title, rawYear, rawVersion, pattern string,
	patternChanged bool,
	mode string,
) (*computedRenamePlan, error) {
	year := strings.TrimSpace(rawYear)
	if year != "" && !isFourDigits(year) {
		return nil, fmt.Errorf("%w: year must be empty or 4 digits", domain.ErrPostActionInvalidInput)
	}
	version := strings.TrimSpace(rawVersion)

	renames := rec.Completed.Fact.Renames
	if len(renames) == 0 {
		return nil, fmt.Errorf("%w: record has no renamed files", domain.ErrPostActionInvalidInput)
	}

	if patternChanged {
		if s.movieParser == nil {
			return nil, fmt.Errorf("%w: movie parser unavailable", domain.ErrPostActionInvalidPattern)
		}
		sources := extractSourceNames(renames)
		outcome := s.movieParser.ParseMovieWithPattern(sources, pattern)
		if len(outcome.UnrecognizedVideos) > 0 || len(outcome.MatchedVideos) != len(sources) {
			return nil, fmt.Errorf("%w: pattern did not match original movie filename", domain.ErrPostActionInvalidPattern)
		}
	}

	planned := make([]domain.PostActionPlannedRename, 0, len(renames))
	updatedRenames := make([]domain.HistoryRename, 0, len(renames))
	for i := range renames {
		r := renames[i]
		dir := dirOfRelPath(r.TargetName)
		ext := path.Ext(normalizeSlashPath(r.SourceName))
		newFile, ok := mediaparse.FormatMovieTargetName(title, year, version, ext)
		if !ok {
			return nil, fmt.Errorf("%w: cannot format movie target name", domain.ErrPostActionInvalidInput)
		}
		targetRel := joinRelPath(dir, newFile)
		planned = append(planned, domain.PostActionPlannedRename{
			SourcePath:  r.SourceName,
			CurrentPath: r.TargetName,
			TargetPath:  targetRel,
			Kind:        kindMovie,
		})
		updatedRenames = append(updatedRenames, domain.HistoryRename{
			SourceName: r.SourceName,
			TargetName: targetRel,
		})
	}

	if err := validateTorrentRenamePairs(planned, torrentView); err != nil {
		return nil, err
	}

	currentDir := firstNonEmpty(rec.Completed.Fact.TargetPath, rec.SavePath)
	plan := &computedRenamePlan{
		title:            title,
		subtitle:         year,
		year:             year,
		movieVersion:     version,
		pattern:          pattern,
		mode:             mode,
		currentTargetDir: currentDir,
		newTargetDir:     currentDir,
		plannedRenames:   planned,
		updatedRenames:   updatedRenames,
	}

	if err := s.attachSingleFilePosterRename(ctx, rec, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func (s *Service) planSerialRename(
	ctx context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	title, rawSeason, pattern string,
	patternChanged bool,
	mode string,
) (*computedRenamePlan, error) {
	seasonNum, seasonCode, err := resolveSeason(rawSeason, extractSerialSeasonLabel(rec))
	if err != nil {
		return nil, err
	}

	renames := rec.Completed.Fact.Renames
	if len(renames) == 0 {
		return nil, fmt.Errorf("%w: record has no renamed files", domain.ErrPostActionInvalidInput)
	}

	episodeBySource, err := s.resolveSerialEpisodes(rec, renames, pattern, patternChanged)
	if err != nil {
		return nil, err
	}

	seasonStr := strconv.Itoa(seasonNum)
	planned := make([]domain.PostActionPlannedRename, 0, len(renames))
	updatedRenames := make([]domain.HistoryRename, 0, len(renames))
	for i := range renames {
		r := renames[i]
		epNum, ok := episodeBySource[domain.NormalizeSnapshotPath(r.SourceName)]
		if !ok {
			return nil, fmt.Errorf("%w: missing episode number for %q", domain.ErrPostActionInvalidPattern, r.SourceName)
		}
		dir := dirOfRelPath(r.TargetName)
		ext := path.Ext(normalizeSlashPath(r.SourceName))
		newFile, ok := mediaparse.FormatSeriesTargetName(title, seasonStr, strconv.Itoa(epNum), ext)
		if !ok {
			return nil, fmt.Errorf("%w: cannot format series target name", domain.ErrPostActionInvalidInput)
		}
		targetRel := joinRelPath(dir, newFile)
		planned = append(planned, domain.PostActionPlannedRename{
			SourcePath:  r.SourceName,
			CurrentPath: r.TargetName,
			TargetPath:  targetRel,
			Kind:        kindEpisode,
			EpisodeCode: fmt.Sprintf("E%02d", epNum),
		})
		updatedRenames = append(updatedRenames, domain.HistoryRename{
			SourceName: r.SourceName,
			TargetName: targetRel,
		})
	}

	if err := validateTorrentRenamePairs(planned, torrentView); err != nil {
		return nil, err
	}

	currentDir := firstNonEmpty(rec.Completed.Fact.TargetPath, rec.SavePath)
	plan := &computedRenamePlan{
		title:            title,
		subtitle:         seasonCode,
		seasonNum:        seasonNum,
		seasonCode:       seasonCode,
		pattern:          pattern,
		mode:             mode,
		currentTargetDir: currentDir,
		newTargetDir:     currentDir,
		plannedRenames:   planned,
		updatedRenames:   updatedRenames,
	}

	if len(planned) == 1 {
		if err := s.attachSingleFilePosterRename(ctx, rec, plan); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (s *Service) resolveSerialEpisodes(
	rec *domain.PostActionRecord,
	renames []domain.HistoryRename,
	pattern string,
	patternChanged bool,
) (map[string]int, error) {
	result := make(map[string]int, len(renames))
	if patternChanged {
		if s.seriesParser == nil {
			return nil, fmt.Errorf("%w: series parser unavailable", domain.ErrPostActionInvalidPattern)
		}
		sources := extractSourceNames(renames)
		outcome := s.seriesParser.ParseSeriesWithPattern(sources, pattern)
		if outcome.MissingEpisodeToken {
			return nil, fmt.Errorf("%w: pattern must contain %%e", domain.ErrPostActionInvalidPattern)
		}
		if len(outcome.UnrecognizedVideos) > 0 || len(outcome.MatchedVideos) != len(sources) {
			return nil, fmt.Errorf("%w: pattern did not match all original episode filenames", domain.ErrPostActionInvalidPattern)
		}
		seen := make(map[int]string, len(outcome.MatchedVideos))
		for i := range outcome.MatchedVideos {
			m := outcome.MatchedVideos[i]
			if prev, dup := seen[m.EpisodeNum]; dup {
				return nil, fmt.Errorf("%w: duplicate episode %d for %q and %q", domain.ErrPostActionInvalidPattern, m.EpisodeNum, prev, m.Path)
			}
			seen[m.EpisodeNum] = m.Path
			result[domain.NormalizeSnapshotPath(m.Path)] = m.EpisodeNum
		}
		return result, nil
	}

	if strings.TrimSpace(rec.PlanJSON) != "" {
		var sp domain.SeriesRenamePlan
		if err := json.Unmarshal([]byte(rec.PlanJSON), &sp); err == nil {
			for i := range sp.Changes {
				result[domain.NormalizeSnapshotPath(sp.Changes[i].SourcePath)] = sp.Changes[i].EpisodeNumber
			}
		}
	}

	for i := range renames {
		key := domain.NormalizeSnapshotPath(renames[i].SourceName)
		if _, ok := result[key]; ok {
			continue
		}
		if epNum, ok := extractEpisodeNumberFromName(renames[i].TargetName); ok {
			result[key] = epNum
		}
	}
	return result, nil
}

func (s *Service) planAnimeFlatRename(
	_ context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	title, rawSeason, pattern string,
	patternChanged bool,
	mode string,
) (*computedRenamePlan, error) {
	if strings.TrimSpace(rec.PlanJSON) == "" {
		return nil, fmt.Errorf("%w: anime enrichment plan is missing", domain.ErrPostActionInvalidInput)
	}
	var ap domain.AnimeEnrichmentPlan
	if err := json.Unmarshal([]byte(rec.PlanJSON), &ap); err != nil {
		return nil, fmt.Errorf("%w: decode anime enrichment plan: %w", domain.ErrPostActionInvalidInput, err)
	}

	seasonNum, seasonCode, err := resolveSeason(rawSeason, firstNonEmpty(ap.SeasonCode, strconv.Itoa(rec.Season)))
	if err != nil {
		return nil, err
	}

	epNums, err := s.resolveAnimePlanEpisodes(&ap, pattern, patternChanged)
	if err != nil {
		return nil, err
	}

	currentBySource := make(map[string]string, len(rec.Completed.Fact.Renames))
	for i := range rec.Completed.Fact.Renames {
		r := rec.Completed.Fact.Renames[i]
		currentBySource[domain.NormalizeSnapshotPath(r.SourceName)] = r.TargetName
	}

	commonRoot := computeCommonRoot(collectAnimePlanPaths(&ap))
	usedTargets := make(map[string]struct{})
	movingSources := collectAnimeMovingSources(&ap)
	reserveAnimeNonMovingTargets(&ap, movingSources, usedTargets)

	candidates, err := buildFlatCandidates(&ap, epNums, commonRoot, title, strconv.Itoa(seasonNum), currentBySource)
	if err != nil {
		return nil, err
	}

	planned, updatedRenames := assignFlatPlannedTargets(candidates, usedTargets)
	if err := validateTorrentRenamePairs(planned, torrentView); err != nil {
		return nil, err
	}

	currentDir := firstNonEmpty(rec.Completed.Fact.TargetPath, rec.SavePath)
	return &computedRenamePlan{
		title:            title,
		subtitle:         seasonCode,
		seasonNum:        seasonNum,
		seasonCode:       seasonCode,
		pattern:          pattern,
		mode:             mode,
		currentTargetDir: currentDir,
		newTargetDir:     currentDir,
		plannedRenames:   planned,
		updatedRenames:   updatedRenames,
	}, nil
}

func (s *Service) resolveAnimePlanEpisodes(ap *domain.AnimeEnrichmentPlan, pattern string, patternChanged bool) ([]int, error) {
	videoPaths := make([]string, 0, len(ap.Episodes))
	epNums := make([]int, len(ap.Episodes))
	for i := range ap.Episodes {
		videoPaths = append(videoPaths, ap.Episodes[i].VideoSourcePath)
		epNums[i] = ap.Episodes[i].EpisodeNumber
	}
	if !patternChanged {
		return epNums, nil
	}

	parsedMap, err := s.parseAnimeVideosByPattern(videoPaths, pattern)
	if err != nil {
		return nil, err
	}
	for i := range ap.Episodes {
		epNums[i] = parsedMap[domain.NormalizeSnapshotPath(ap.Episodes[i].VideoSourcePath)]
	}
	return epNums, nil
}

func (s *Service) parseAnimeVideosByPattern(videoPaths []string, pattern string) (map[string]int, error) {
	if s.animeParser == nil {
		return nil, fmt.Errorf("%w: anime parser unavailable", domain.ErrPostActionInvalidPattern)
	}
	outcome := s.animeParser.ParseAnimeWithPattern(mediaparse.AnimeClassification{
		VideoFiles: videoPaths,
	}, "", pattern)
	if outcome.MissingEpisodeToken {
		return nil, fmt.Errorf("%w: pattern must contain %%e", domain.ErrPostActionInvalidPattern)
	}
	if len(outcome.UnrecognizedMedia) > 0 || len(outcome.MatchedVideos) != len(videoPaths) {
		return nil, fmt.Errorf("%w: pattern did not match all original anime episode filenames", domain.ErrPostActionInvalidPattern)
	}
	seen := make(map[int]string, len(outcome.MatchedVideos))
	parsed := make(map[string]int, len(outcome.MatchedVideos))
	for i := range outcome.MatchedVideos {
		m := outcome.MatchedVideos[i]
		if prev, dup := seen[m.EpisodeNum]; dup {
			return nil, fmt.Errorf("%w: duplicate episode %d for %q and %q", domain.ErrPostActionInvalidPattern, m.EpisodeNum, prev, m.Path)
		}
		seen[m.EpisodeNum] = m.Path
		parsed[domain.NormalizeSnapshotPath(m.Path)] = m.EpisodeNum
	}
	return parsed, nil
}

type flatCandidate struct {
	kind        string
	src         string
	cur         string
	dir         string
	fileName    string
	episodeCode string
}

func buildFlatCandidates(
	ap *domain.AnimeEnrichmentPlan,
	epNums []int,
	commonRoot, title, seasonStr string,
	currentBySource map[string]string,
) ([]flatCandidate, error) {
	candidates := make([]flatCandidate, 0, len(ap.Episodes)+len(ap.ExtraFiles)+1)
	for i := range ap.Episodes {
		ep := &ap.Episodes[i]
		src := normalizeSlashPath(ep.VideoSourcePath)
		epStr := strconv.Itoa(epNums[i])
		base, ok := mediaparse.FormatAnimeEpisodeBaseName(title, seasonStr, epStr)
		if !ok {
			return nil, fmt.Errorf("%w: cannot format anime episode base name", domain.ErrPostActionInvalidInput)
		}
		ext := path.Ext(src)
		fileName := domain.SanitizePathComponent(base + ext)
		cur := firstNonEmpty(currentBySource[domain.NormalizeSnapshotPath(src)], src)
		candidates = append(candidates, flatCandidate{
			kind:        kindEpisode,
			src:         src,
			cur:         cur,
			dir:         commonRoot,
			fileName:    fileName,
			episodeCode: fmt.Sprintf("E%02d", epNums[i]),
		})
	}
	for i := range ap.Episodes {
		ep := &ap.Episodes[i]
		epStr := strconv.Itoa(epNums[i])
		for j := range ep.Tracks {
			tr := &ep.Tracks[j]
			src := normalizeSlashPath(tr.SourcePath)
			ext := path.Ext(src)
			trackName, ok := mediaparse.FormatAnimeTrackTargetName(title, seasonStr, epStr, tr.Language, tr.Group, ext)
			if !ok {
				return nil, fmt.Errorf("%w: cannot format anime track name", domain.ErrPostActionInvalidInput)
			}
			cur := firstNonEmpty(currentBySource[domain.NormalizeSnapshotPath(src)], src)
			candidates = append(candidates, flatCandidate{
				kind:        kindTrack,
				src:         src,
				cur:         cur,
				dir:         commonRoot,
				fileName:    trackName,
				episodeCode: fmt.Sprintf("E%02d", epNums[i]),
			})
		}
	}
	if posterSrc := normalizeSlashPath(ap.PosterFile); posterSrc != "" {
		ext := strings.ToLower(path.Ext(posterSrc))
		if ext == "" {
			ext = ".jpg"
		}
		cur := firstNonEmpty(currentBySource[domain.NormalizeSnapshotPath(posterSrc)], posterSrc)
		candidates = append(candidates, flatCandidate{
			kind:     kindPoster,
			src:      posterSrc,
			cur:      cur,
			dir:      commonRoot,
			fileName: "poster" + ext,
		})
	}
	extrasDir := joinRelPath(commonRoot, extrasDirName)
	for _, rawExtra := range ap.ExtraFiles {
		extraSrc := normalizeSlashPath(rawExtra)
		if extraSrc == "" {
			continue
		}
		baseName := domain.SanitizePathComponent(path.Base(extraSrc))
		if baseName == "" {
			baseName = "extra" + path.Ext(extraSrc)
		}
		cur := firstNonEmpty(currentBySource[domain.NormalizeSnapshotPath(extraSrc)], extraSrc)
		candidates = append(candidates, flatCandidate{
			kind:     kindExtra,
			src:      extraSrc,
			cur:      cur,
			dir:      extrasDir,
			fileName: baseName,
		})
	}
	return candidates, nil
}

func assignFlatPlannedTargets(candidates []flatCandidate, usedTargets map[string]struct{}) ([]domain.PostActionPlannedRename, []domain.HistoryRename) {
	assigned := make([]string, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		desired := joinRelPath(c.dir, c.fileName)
		key := strings.ToLower(desired)
		if domain.NormalizeSnapshotPath(c.cur) == domain.NormalizeSnapshotPath(desired) {
			if _, exists := usedTargets[key]; !exists {
				usedTargets[key] = struct{}{}
				assigned[i] = c.cur
			}
		}
	}

	planned := make([]domain.PostActionPlannedRename, 0, len(candidates))
	renames := make([]domain.HistoryRename, 0, len(candidates))
	for i := range candidates {
		c := &candidates[i]
		target := assigned[i]
		if target == "" {
			target = uniqueTargetRelPath(c.dir, c.fileName, usedTargets)
		}
		planned = append(planned, domain.PostActionPlannedRename{
			SourcePath:  c.src,
			CurrentPath: c.cur,
			TargetPath:  target,
			Kind:        c.kind,
			EpisodeCode: c.episodeCode,
		})
		renames = append(renames, domain.HistoryRename{
			SourceName: c.src,
			TargetName: target,
		})
	}
	return planned, renames
}

func (s *Service) planAnimeRemuxRename(
	ctx context.Context,
	rec *domain.PostActionRecord,
	title, rawSeason, pattern string,
	patternChanged bool,
	mode string,
) (*computedRenamePlan, error) {
	mediaRoot := resolveRemuxMediaRoot(rec)
	if mediaRoot == "" || strings.TrimSpace(rec.TargetPath) == "" {
		return nil, fmt.Errorf("%w: media root or target path missing", domain.ErrPostActionRemuxMissing)
	}

	seasonFallback := ""
	if rec.Season > 0 {
		seasonFallback = fmt.Sprintf("S%02d", rec.Season)
	}
	seasonFallback = firstNonEmpty(seasonFallback, rec.Completed.Fact.Summary.Subtitle)
	seasonNum, seasonCode, err := resolveSeason(rawSeason, seasonFallback)
	if err != nil {
		return nil, err
	}

	currentTargetDir := filepath.Clean(rec.TargetPath)
	newTargetDir, err := domain.BuildAnimeRemuxTargetDir(mediaRoot, title, seasonCode)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrPostActionInvalidInput, err)
	}
	if strings.TrimSpace(rec.SavePath) != "" && isSameOrWithinPath(rec.SavePath, newTargetDir) {
		return nil, fmt.Errorf("%w: remux target directory overlaps source save path", domain.ErrPostActionTargetConflict)
	}

	episodes := resolveRemuxEpisodes(rec)
	if len(episodes) == 0 {
		return nil, fmt.Errorf("%w: remux episodes missing", domain.ErrPostActionRemuxMissing)
	}

	newEpNums, err := s.resolveRemuxEpisodeNumbers(episodes, pattern, patternChanged)
	if err != nil {
		return nil, err
	}

	dirWillMove := !pathsEqual(currentTargetDir, newTargetDir)
	planned, updatedRenames, plannedRemux, err := buildRemuxEpisodeMoves(episodes, title, seasonNum, newTargetDir, newEpNums)
	if err != nil {
		return nil, err
	}
	assetPlanned, assetRenames := buildRemuxAssetMoves(rec, newTargetDir)
	planned = append(planned, assetPlanned...)
	updatedRenames = append(updatedRenames, assetRenames...)

	if err := s.validateRemuxMoveTargets(ctx, rec.Completed.Summary.TorrentHash, mediaRoot, planned); err != nil {
		return nil, err
	}

	return &computedRenamePlan{
		title:                title,
		subtitle:             seasonCode,
		seasonNum:            seasonNum,
		seasonCode:           seasonCode,
		pattern:              pattern,
		mode:                 mode,
		currentTargetDir:     currentTargetDir,
		newTargetDir:         newTargetDir,
		dirWillMove:          dirWillMove,
		isRemux:              true,
		mediaRoot:            mediaRoot,
		plannedRenames:       planned,
		updatedRenames:       updatedRenames,
		plannedRemuxEpisodes: plannedRemux,
	}, nil
}

func (s *Service) resolveRemuxEpisodeNumbers(
	episodes []resolvedRemuxEpisode,
	pattern string,
	patternChanged bool,
) ([]int, error) {
	newEpNums := make([]int, len(episodes))
	origVideos := make([]string, len(episodes))
	for i := range episodes {
		newEpNums[i] = episodes[i].episodeNum
		origVideos[i] = episodes[i].sourcePath
	}
	if !patternChanged {
		for i := range episodes {
			if !episodes[i].hasEpisodeNum {
				return nil, fmt.Errorf("%w: cannot determine episode number for remux file %q", domain.ErrPostActionRemuxMissing, filepath.Base(episodes[i].currentPath))
			}
		}
		return newEpNums, nil
	}
	for i := range origVideos {
		if origVideos[i] == "" {
			return nil, fmt.Errorf("%w: original video path missing for remux episode", domain.ErrPostActionRemuxMissing)
		}
	}
	parsedMap, parseErr := s.parseAnimeVideosByPattern(origVideos, pattern)
	if parseErr != nil {
		return nil, parseErr
	}
	for i := range episodes {
		newEpNums[i] = parsedMap[domain.NormalizeSnapshotPath(episodes[i].sourcePath)]
	}
	return newEpNums, nil
}

func buildRemuxEpisodeMoves(
	episodes []resolvedRemuxEpisode,
	title string,
	seasonNum int,
	newTargetDir string,
	newEpNums []int,
) ([]domain.PostActionPlannedRename, []domain.HistoryRename, []plannedRemuxEpisode, error) {
	seasonStr := strconv.Itoa(seasonNum)
	planned := make([]domain.PostActionPlannedRename, 0, len(episodes))
	updatedRenames := make([]domain.HistoryRename, 0, len(episodes))
	plannedRemux := make([]plannedRemuxEpisode, 0, len(episodes))

	for i := range episodes {
		ep := episodes[i]
		epNum := newEpNums[i]
		targetName, ok := mediaparse.FormatAnimeRemuxTargetName(title, seasonStr, strconv.Itoa(epNum))
		if !ok {
			return nil, nil, nil, fmt.Errorf("%w: cannot format remux target name", domain.ErrPostActionInvalidInput)
		}
		targetAbs := filepath.Join(newTargetDir, targetName)
		planned = append(planned, domain.PostActionPlannedRename{
			SourcePath:  ep.sourcePath,
			CurrentPath: ep.currentPath,
			TargetPath:  targetAbs,
			Kind:        string(domain.ArtifactRemuxEpisode),
			EpisodeCode: fmt.Sprintf("E%02d", epNum),
		})
		updatedRenames = append(updatedRenames, domain.HistoryRename{
			SourceName: firstNonEmpty(ep.sourcePath, ep.currentPath),
			TargetName: targetAbs,
		})
		plannedRemux = append(plannedRemux, plannedRemuxEpisode{
			episodeNum:     epNum,
			targetFilePath: targetAbs,
		})
	}
	return planned, updatedRenames, plannedRemux, nil
}

func buildRemuxAssetMoves(rec *domain.PostActionRecord, newTargetDir string) ([]domain.PostActionPlannedRename, []domain.HistoryRename) {
	var planned []domain.PostActionPlannedRename
	var renames []domain.HistoryRename
	for i := range rec.Completed.Artifacts {
		art := &rec.Completed.Artifacts[i]
		var targetAbs string
		switch art.Kind {
		case domain.ArtifactRemuxPoster, domain.ArtifactPosterFile:
			targetAbs = filepath.Join(newTargetDir, filepath.Base(art.FilePath))
		case domain.ArtifactRemuxExtra:
			targetAbs = filepath.Join(newTargetDir, extrasDirName, filepath.Base(art.FilePath))
		default:
			continue
		}
		src := firstNonEmpty(art.SourcePath, art.FilePath)
		planned = append(planned, domain.PostActionPlannedRename{
			SourcePath:  src,
			CurrentPath: filepath.Clean(art.FilePath),
			TargetPath:  targetAbs,
			Kind:        string(art.Kind),
		})
		renames = append(renames, domain.HistoryRename{
			SourceName: src,
			TargetName: targetAbs,
		})
	}
	return planned, renames
}

func (s *Service) validateRemuxMoveTargets(ctx context.Context, hash, mediaRoot string, planned []domain.PostActionPlannedRename) error {
	seenTargets := make(map[string]struct{}, len(planned))
	seenSources := make(map[string]struct{}, len(planned))
	for i := range planned {
		p := &planned[i]
		if !isPathWithinRoot(mediaRoot, p.TargetPath) {
			return fmt.Errorf("%w: target %q escapes media root", domain.ErrPostActionInvalidInput, p.TargetPath)
		}
		srcKey := normalizePathKey(p.CurrentPath)
		dstKey := normalizePathKey(p.TargetPath)
		if _, dup := seenSources[srcKey]; dup {
			return fmt.Errorf("%w: duplicate source path %q", domain.ErrPostActionTargetConflict, p.CurrentPath)
		}
		seenSources[srcKey] = struct{}{}
		if _, dup := seenTargets[dstKey]; dup {
			return fmt.Errorf("%w: duplicate target path %q", domain.ErrPostActionTargetConflict, p.TargetPath)
		}
		seenTargets[dstKey] = struct{}{}
	}

	foreign, err := s.repo.ListForeignExternalPaths(ctx, hash, mediaRoot)
	if err != nil {
		return err
	}
	foreignNorm := normalizeForeignMap(foreign)
	for i := range planned {
		dstKey := normalizePathKey(planned[i].TargetPath)
		if owner, ok := foreignNorm[dstKey]; ok {
			return fmt.Errorf("%w: target %q belongs to another download %s", domain.ErrPostActionTargetConflict, planned[i].TargetPath, owner)
		}
	}
	return nil
}

func (s *Service) attachSingleFilePosterRename(
	ctx context.Context,
	rec *domain.PostActionRecord,
	plan *computedRenamePlan,
) error {
	posterArt := findOwnPosterArtifact(rec)
	if posterArt == nil || posterArt.Kind != domain.ArtifactPosterFile {
		return nil
	}
	if len(plan.plannedRenames) != 1 {
		return nil
	}
	cleanSave := filepath.Clean(rec.SavePath)
	if !pathsEqual(filepath.Dir(posterArt.FilePath), cleanSave) {
		return nil
	}

	oldVideoBase := path.Base(normalizeSlashPath(plan.plannedRenames[0].CurrentPath))
	oldStem := strings.TrimSuffix(oldVideoBase, path.Ext(oldVideoBase))
	posterBase := filepath.Base(posterArt.FilePath)
	posterExt := filepath.Ext(posterBase)
	expectedOldPoster := oldStem + "-poster" + posterExt

	if !strings.EqualFold(posterBase, expectedOldPoster) {
		return nil
	}

	newVideoBase := path.Base(normalizeSlashPath(plan.plannedRenames[0].TargetPath))
	newStem := strings.TrimSuffix(newVideoBase, path.Ext(newVideoBase))
	newPosterAbs := filepath.Join(cleanSave, newStem+"-poster"+posterExt)
	if pathsEqual(posterArt.FilePath, newPosterAbs) {
		return nil
	}

	foreign, err := s.repo.ListForeignExternalPaths(ctx, rec.Completed.Summary.TorrentHash, cleanSave)
	if err != nil {
		return err
	}
	if owner, ok := normalizeForeignMap(foreign)[normalizePathKey(newPosterAbs)]; ok {
		return fmt.Errorf("%w: poster target %q belongs to another download %s", domain.ErrPostActionTargetConflict, newPosterAbs, owner)
	}

	plan.oldPosterArtifact = posterArt
	plan.singleFilePosterRename = &domain.PostActionPlannedRename{
		SourcePath:  posterArt.FilePath,
		CurrentPath: filepath.Clean(posterArt.FilePath),
		TargetPath:  newPosterAbs,
		Kind:        string(domain.ArtifactPosterFile),
	}
	return nil
}

func (s *Service) attachNFOAndChangeFlags(
	ctx context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	plan *computedRenamePlan,
	patternChanged bool,
) error {
	oldNFO := findOwnNFOArtifact(rec)
	if oldNFO != nil {
		if err := s.attachNFORecreationPlan(ctx, rec, torrentView, plan, oldNFO); err != nil {
			return err
		}
	}

	plan.hasChanges = hasRenamePlanChanges(rec, plan, patternChanged)
	if oldNFO != nil && plan.hasChanges {
		plan.willRecreateNFO = true
	}
	return nil
}

func (s *Service) attachNFORecreationPlan(
	ctx context.Context,
	rec *domain.PostActionRecord,
	torrentView *domain.PostActionTorrentView,
	plan *computedRenamePlan,
	oldNFO *domain.ExternalArtifact,
) error {
	videoAbs, epNum, err := resolvePlannedSingleEpisodeForNFO(rec, plan)
	if err != nil {
		return err
	}
	newNFOAbs := replaceExtWithNFO(videoAbs)
	root := filepath.Clean(rec.SavePath)
	if plan.isRemux {
		root = plan.mediaRoot
	} else if torrentView != nil && torrentPathCollidesWithFile(root, newNFOAbs, torrentView, "") {
		return fmt.Errorf("%w: nfo target collides with torrent file", domain.ErrPostActionTargetConflict)
	}

	foreign, err := s.repo.ListForeignExternalPaths(ctx, rec.Completed.Summary.TorrentHash, root)
	if err != nil {
		return err
	}
	if owner, ok := normalizeForeignMap(foreign)[normalizePathKey(newNFOAbs)]; ok {
		return fmt.Errorf("%w: nfo target %q belongs to another download %s", domain.ErrPostActionTargetConflict, newNFOAbs, owner)
	}

	plan.oldNFOArtifact = oldNFO
	plan.newNFOPath = newNFOAbs
	plan.newNFOEpisodeNum = epNum
	return nil
}

func hasRenamePlanChanges(rec *domain.PostActionRecord, plan *computedRenamePlan, patternChanged bool) bool {
	if plan.dirWillMove || plan.singleFilePosterRename != nil || plan.title != rec.Title || patternChanged {
		return true
	}
	ct := rec.Completed.Summary.Key.ContentType
	if ct == domain.CategoryKino {
		if plan.year != rec.Year || plan.movieVersion != firstNonEmpty(rec.MovieVersion, rec.Completed.Fact.MovieVersion) {
			return true
		}
	} else if plan.seasonNum != rec.Season && plan.seasonCode != rec.Completed.Fact.Summary.Subtitle {
		return true
	}
	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if plan.isRemux && !pathsEqual(p.CurrentPath, p.TargetPath) {
			return true
		}
		if !plan.isRemux && domain.NormalizeSnapshotPath(p.CurrentPath) != domain.NormalizeSnapshotPath(p.TargetPath) {
			return true
		}
	}
	return false
}

func resolvePlannedSingleEpisodeForNFO(rec *domain.PostActionRecord, plan *computedRenamePlan) (videoAbs string, epNum int, err error) {
	if plan.isRemux {
		if len(plan.plannedRemuxEpisodes) != 1 {
			return "", 0, fmt.Errorf("%w: cannot recreate nfo for %d remux episodes", domain.ErrPostActionNFONotEligible, len(plan.plannedRemuxEpisodes))
		}
		return plan.plannedRemuxEpisodes[0].targetFilePath, plan.plannedRemuxEpisodes[0].episodeNum, nil
	}

	cleanSave := filepath.Clean(rec.SavePath)
	if rec.Completed.Summary.Key.ContentType == domain.CategorySerial {
		if len(plan.plannedRenames) != 1 {
			return "", 0, fmt.Errorf("%w: cannot recreate nfo for %d serial episodes", domain.ErrPostActionNFONotEligible, len(plan.plannedRenames))
		}
		epCode := strings.TrimPrefix(plan.plannedRenames[0].EpisodeCode, "E")
		num, convErr := strconv.Atoi(epCode)
		if convErr != nil {
			num = 1
		}
		return filepath.Join(cleanSave, filepath.FromSlash(normalizeSlashPath(plan.plannedRenames[0].TargetPath))), num, nil
	}

	for i := range plan.plannedRenames {
		if plan.plannedRenames[i].Kind == kindEpisode {
			epCode := strings.TrimPrefix(plan.plannedRenames[i].EpisodeCode, "E")
			num, convErr := strconv.Atoi(epCode)
			if convErr != nil {
				num = 1
			}
			return filepath.Join(cleanSave, filepath.FromSlash(normalizeSlashPath(plan.plannedRenames[i].TargetPath))), num, nil
		}
	}
	return "", 0, fmt.Errorf("%w: single episode video path not found", domain.ErrPostActionNFONotEligible)
}

func validateTorrentRenamePairs(planned []domain.PostActionPlannedRename, view *domain.PostActionTorrentView) error {
	movingSources, err := collectValidatedMovingSources(planned)
	if err != nil {
		return err
	}
	if !hasMovingOverlap(planned, movingSources) {
		pairs := make([]domain.RenamePair, 0, len(planned))
		for i := range planned {
			pairs = append(pairs, domain.RenamePair{
				SourcePath: planned[i].CurrentPath,
				TargetPath: planned[i].TargetPath,
			})
		}
		if err := domain.ValidateRenamePairs(pairs); err != nil {
			return fmt.Errorf("%w: %w", domain.ErrPostActionTargetConflict, err)
		}
	}
	return checkTorrentNonMovingCollisions(planned, movingSources, view)
}

func collectValidatedMovingSources(planned []domain.PostActionPlannedRename) (map[string]struct{}, error) {
	seenSources := make(map[string]struct{}, len(planned))
	seenTargets := make(map[string]struct{}, len(planned))
	movingSources := make(map[string]struct{}, len(planned))
	for i := range planned {
		p := &planned[i]
		if err := domain.ValidateRelativeRenamePath(p.TargetPath); err != nil {
			return nil, fmt.Errorf("%w: %w", domain.ErrPostActionInvalidInput, err)
		}
		normSrc := domain.NormalizeSnapshotPath(p.CurrentPath)
		normDst := domain.NormalizeSnapshotPath(p.TargetPath)
		if normSrc == "" {
			return nil, fmt.Errorf("%w: current path is empty", domain.ErrPostActionInvalidInput)
		}
		if _, dup := seenSources[normSrc]; dup {
			return nil, fmt.Errorf("%w: duplicate source path %q", domain.ErrPostActionTargetConflict, p.CurrentPath)
		}
		seenSources[normSrc] = struct{}{}
		if _, dup := seenTargets[normDst]; dup {
			return nil, fmt.Errorf("%w: duplicate target path %q", domain.ErrPostActionTargetConflict, p.TargetPath)
		}
		seenTargets[normDst] = struct{}{}
		if normSrc != normDst {
			movingSources[normSrc] = struct{}{}
		}
	}
	return movingSources, nil
}

func hasMovingOverlap(planned []domain.PostActionPlannedRename, movingSources map[string]struct{}) bool {
	for i := range planned {
		normSrc := domain.NormalizeSnapshotPath(planned[i].CurrentPath)
		normDst := domain.NormalizeSnapshotPath(planned[i].TargetPath)
		if normSrc == normDst {
			continue
		}
		if _, ok := movingSources[normDst]; ok {
			return true
		}
	}
	return false
}

func checkTorrentNonMovingCollisions(planned []domain.PostActionPlannedRename, movingSources map[string]struct{}, view *domain.PostActionTorrentView) error {
	if view == nil {
		return nil
	}
	for i := range planned {
		normSrc := domain.NormalizeSnapshotPath(planned[i].CurrentPath)
		normDst := domain.NormalizeSnapshotPath(planned[i].TargetPath)
		if normSrc == normDst {
			continue
		}
		if _, isMoving := movingSources[normDst]; isMoving {
			continue
		}
		for j := range view.Files {
			if domain.NormalizeSnapshotPath(view.Files[j].Path) == normDst {
				return fmt.Errorf("%w: target path %q collides with existing torrent file", domain.ErrPostActionTargetConflict, planned[i].TargetPath)
			}
		}
	}
	return nil
}

func (s *Service) executeRenamePlan(ctx context.Context, rec *domain.PostActionRecord, plan *computedRenamePlan) (*domain.PostActionRenameOutcome, error) {
	key := rec.Completed.Summary.Key
	hash := strings.TrimSpace(rec.Completed.Summary.TorrentHash)

	outcome := &domain.PostActionRenameOutcome{
		Key:              key,
		Title:            plan.title,
		Subtitle:         plan.subtitle,
		CurrentTargetDir: plan.currentTargetDir,
		NewTargetDir:     plan.newTargetDir,
		Operations:       append([]domain.PostActionPlannedRename(nil), plan.plannedRenames...),
		Warnings:         append([]string(nil), plan.warnings...),
	}
	if plan.singleFilePosterRename != nil {
		outcome.Operations = append(outcome.Operations, *plan.singleFilePosterRename)
	}

	var (
		executedSteps   []domain.PostActionStep
		movedRemuxByDst map[string]domain.FileIdentity
		newPosterID     domain.FileIdentity
		execErr         error
	)

	if plan.isRemux {
		executedSteps, movedRemuxByDst, execErr = s.executeRemuxFileMoves(ctx, plan, outcome)
	} else {
		executedSteps, newPosterID, execErr = s.executeTorrentRenames(ctx, rec, hash, plan, outcome)
	}
	if execErr != nil {
		s.logAction(ctx, key, actionRename, "execute_renames", execErr)
		return outcome, execErr
	}

	nfoRoot := filepath.Clean(rec.SavePath)
	if plan.isRemux {
		nfoRoot = plan.mediaRoot
	}
	nfoIdentity, nfoErr := s.recreateNFOAfterRename(ctx, key, nfoRoot, plan, outcome, &executedSteps)

	oldPrivateDirs := collectScopePrivateDirs(rec.Completed.Fact.Scopes, plan.mediaRoot)
	dbUpdate := buildRenameDBUpdate(rec, plan, movedRemuxByDst, newPosterID, nfoIdentity, nfoErr == nil)

	if dbErr := s.repo.UpdateCompletedPostActions(ctx, dbUpdate); dbErr != nil {
		outcome.ExternalSucceeded = true
		outcome.HistoryUpdated = false
		outcome.Completed = false
		outcome.ExecutedSteps = executedSteps
		outcome.FailedStepLabel = "update history"
		outcome.RemainingSteps = append(outcome.RemainingSteps, domain.PostActionStep{
			Kind:    domain.PostActionStepUpdateHistory,
			Outcome: domain.PostActionStepError,
			Label:   "update history",
			Message: dbErr.Error(),
		})
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionHistorySaveFailed, dbErr)
		s.logAction(ctx, key, actionRename, "db_commit", wrapped)
		return outcome, wrapped
	}

	executedSteps = append(executedSteps, domain.PostActionStep{
		Kind:    domain.PostActionStepUpdateHistory,
		Outcome: domain.PostActionStepDone,
		Label:   "update history",
	})
	outcome.NewRevision = dbUpdate.NewRevision
	outcome.HistoryUpdated = true

	if plan.isRemux && plan.dirWillMove && len(oldPrivateDirs) > 0 {
		s.cleanupOldRemuxDirs(ctx, key, plan.mediaRoot, oldPrivateDirs, outcome, &executedSteps)
	}

	outcome.ExecutedSteps = executedSteps
	if nfoErr != nil {
		outcome.Completed = false
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, nfoErr)
		s.logAction(ctx, key, actionRename, "recreate_nfo", wrapped)
		return outcome, wrapped
	}

	outcome.Completed = true
	s.logAction(ctx, key, actionRename, "done", nil, "operations_count", len(outcome.Operations))
	return outcome, nil
}

func (s *Service) recreateNFOAfterRename(
	ctx context.Context,
	key domain.HistoryKey,
	nfoRoot string,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
	executedSteps *[]domain.PostActionStep,
) (domain.FileIdentity, error) {
	if !plan.willRecreateNFO {
		return domain.FileIdentity{}, nil
	}
	nfo := buildEpisodeNFO(plan.title, plan.seasonNum, plan.newNFOEpisodeNum)
	nfoIdentity, nfoErr := s.files.WriteEpisodeNFO(ctx, nfoRoot, plan.newNFOPath, nfo)
	if nfoErr != nil {
		step := domain.PostActionStep{
			Kind:       domain.PostActionStepRecreateNFO,
			Outcome:    domain.PostActionStepError,
			SourcePath: plan.oldNFOArtifact.FilePath,
			TargetPath: plan.newNFOPath,
			Label:      fmt.Sprintf("recreate nfo %s", filepath.Base(plan.newNFOPath)),
			Message:    nfoErr.Error(),
		}
		outcome.RemainingSteps = append(outcome.RemainingSteps, step)
		outcome.FailedStepLabel = step.Label
		outcome.Warnings = append(outcome.Warnings, "Файлы переименованы, но nfo-файл не пересоздан — повторите создание с карточки.")
		return domain.FileIdentity{}, nfoErr
	}

	*executedSteps = append(*executedSteps, domain.PostActionStep{
		Kind:       domain.PostActionStepRecreateNFO,
		Outcome:    domain.PostActionStepDone,
		SourcePath: plan.oldNFOArtifact.FilePath,
		TargetPath: plan.newNFOPath,
		Label:      fmt.Sprintf("recreate nfo %s", filepath.Base(plan.newNFOPath)),
	})
	if !pathsEqual(plan.oldNFOArtifact.FilePath, plan.newNFOPath) {
		alreadyAbsent, rmErr := s.files.RemoveFile(ctx, nfoRoot, plan.oldNFOArtifact.FilePath)
		if rmErr != nil {
			outcome.Warnings = append(outcome.Warnings, fmt.Sprintf("Не удалось удалить прежний nfo-файл %s.", filepath.Base(plan.oldNFOArtifact.FilePath)))
			s.logAction(ctx, key, actionRename, "remove_old_nfo", rmErr)
		} else {
			stOutcome := domain.PostActionStepDone
			if alreadyAbsent {
				stOutcome = domain.PostActionStepAlreadyAbsent
			}
			*executedSteps = append(*executedSteps, domain.PostActionStep{
				Kind:       domain.PostActionStepRemoveOldNFO,
				Outcome:    stOutcome,
				SourcePath: plan.oldNFOArtifact.FilePath,
				Label:      fmt.Sprintf("remove old nfo %s", filepath.Base(plan.oldNFOArtifact.FilePath)),
			})
		}
	}
	return nfoIdentity, nil
}

func (s *Service) cleanupOldRemuxDirs(
	ctx context.Context,
	key domain.HistoryKey,
	mediaRoot string,
	oldPrivateDirs []string,
	outcome *domain.PostActionRenameOutcome,
	executedSteps *[]domain.PostActionStep,
) {
	cleanupResults := s.files.RemoveEmptyDirs(ctx, mediaRoot, oldPrivateDirs)
	for i := range cleanupResults {
		cr := cleanupResults[i]
		if cr.Err != nil {
			outcome.Warnings = append(outcome.Warnings, fmt.Sprintf("Не удалось удалить пустой каталог %s.", filepath.Base(cr.Dir)))
			s.logAction(ctx, key, actionRename, "cleanup_dir", cr.Err, "dir", cr.Dir)
			continue
		}
		stOutcome := domain.PostActionStepDone
		if cr.AlreadyAbsent {
			stOutcome = domain.PostActionStepAlreadyAbsent
		} else if cr.NotEmpty {
			stOutcome = domain.PostActionStepNotPerformed
		}
		*executedSteps = append(*executedSteps, domain.PostActionStep{
			Kind:       domain.PostActionStepCleanupDir,
			Outcome:    stOutcome,
			SourcePath: cr.Dir,
			Label:      fmt.Sprintf("cleanup dir %s", filepath.Base(cr.Dir)),
		})
	}
}

type orderedRenameStep struct {
	from  string
	to    string
	label string
}

func (s *Service) executeTorrentRenames(
	ctx context.Context,
	rec *domain.PostActionRecord,
	hash string,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
) (executed []domain.PostActionStep, posterID domain.FileIdentity, err error) {
	mutating := make([]orderedRenameStep, 0, len(plan.plannedRenames))
	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if domain.NormalizeSnapshotPath(p.CurrentPath) == domain.NormalizeSnapshotPath(p.TargetPath) {
			continue
		}
		mutating = append(mutating, orderedRenameStep{
			from:  p.CurrentPath,
			to:    p.TargetPath,
			label: fmt.Sprintf("rename %s -> %s", p.CurrentPath, p.TargetPath),
		})
	}

	seq := resolveTorrentRenameSequence(mutating)
	for i := range seq {
		st := seq[i]
		if renameErr := s.torrents.RenameFile(ctx, hash, st.from, st.to); renameErr != nil {
			stepOutcome := domain.PostActionStepError
			if errors.Is(renameErr, domain.ErrPostActionQBOutcomeUnknown) {
				stepOutcome = domain.PostActionStepUnknown
			}
			remaining := make([]domain.PostActionStep, 0, len(seq)-i+1)
			remaining = append(remaining, domain.PostActionStep{
				Kind:       domain.PostActionStepRenameFile,
				Outcome:    stepOutcome,
				SourcePath: st.from,
				TargetPath: st.to,
				Label:      st.label,
				Message:    renameErr.Error(),
			})
			for j := i + 1; j < len(seq); j++ {
				remaining = append(remaining, domain.PostActionStep{
					Kind:       domain.PostActionStepRenameFile,
					Outcome:    domain.PostActionStepNotPerformed,
					SourcePath: seq[j].from,
					TargetPath: seq[j].to,
					Label:      seq[j].label,
				})
			}
			if plan.singleFilePosterRename != nil {
				remaining = append(remaining, domain.PostActionStep{
					Kind:       domain.PostActionStepRenamePoster,
					Outcome:    domain.PostActionStepNotPerformed,
					SourcePath: plan.singleFilePosterRename.CurrentPath,
					TargetPath: plan.singleFilePosterRename.TargetPath,
					Label:      fmt.Sprintf("rename poster %s", filepath.Base(plan.singleFilePosterRename.TargetPath)),
				})
			}
			outcome.ExecutedSteps = executed
			outcome.RemainingSteps = remaining
			outcome.FailedStepLabel = st.label
			return executed, domain.FileIdentity{}, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, renameErr)
		}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepRenameFile,
			Outcome:    domain.PostActionStepDone,
			SourcePath: st.from,
			TargetPath: st.to,
			Label:      st.label,
		})
	}

	if plan.singleFilePosterRename != nil {
		pr := plan.singleFilePosterRename
		moved, mvErr := s.files.RenameFiles(ctx, filepath.Clean(rec.SavePath), []domain.PostActionFileMove{
			{
				SourcePath: pr.CurrentPath,
				TargetPath: pr.TargetPath,
				Kind:       string(domain.ArtifactPosterFile),
			},
		})
		if mvErr != nil {
			step := domain.PostActionStep{
				Kind:       domain.PostActionStepRenamePoster,
				Outcome:    domain.PostActionStepError,
				SourcePath: pr.CurrentPath,
				TargetPath: pr.TargetPath,
				Label:      fmt.Sprintf("rename poster %s -> %s", filepath.Base(pr.CurrentPath), filepath.Base(pr.TargetPath)),
				Message:    mvErr.Error(),
			}
			outcome.ExecutedSteps = executed
			outcome.RemainingSteps = []domain.PostActionStep{step}
			outcome.FailedStepLabel = step.Label
			return executed, domain.FileIdentity{}, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, mvErr)
		}
		if len(moved) > 0 {
			posterID = moved[0].Identity
		}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepRenamePoster,
			Outcome:    domain.PostActionStepDone,
			SourcePath: pr.CurrentPath,
			TargetPath: pr.TargetPath,
			Label:      fmt.Sprintf("rename poster %s -> %s", filepath.Base(pr.CurrentPath), filepath.Base(pr.TargetPath)),
		})
	}

	return executed, posterID, nil
}

func (s *Service) executeRemuxFileMoves(
	ctx context.Context,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
) (executed []domain.PostActionStep, movedByDst map[string]domain.FileIdentity, err error) {
	moves := make([]domain.PostActionFileMove, 0, len(plan.plannedRenames))
	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if pathsEqual(p.CurrentPath, p.TargetPath) {
			continue
		}
		moves = append(moves, domain.PostActionFileMove{
			SourcePath: p.CurrentPath,
			TargetPath: p.TargetPath,
			Kind:       p.Kind,
		})
	}
	if len(moves) == 0 {
		return nil, map[string]domain.FileIdentity{}, nil
	}

	results, mvErr := s.files.RenameFiles(ctx, plan.mediaRoot, moves)
	movedByDst = make(map[string]domain.FileIdentity, len(results))
	movedSrcSet := make(map[string]struct{}, len(results))
	for i := range results {
		r := results[i]
		movedByDst[normalizePathKey(r.TargetPath)] = r.Identity
		movedSrcSet[normalizePathKey(r.SourcePath)] = struct{}{}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepMoveArtifact,
			Outcome:    domain.PostActionStepDone,
			SourcePath: r.SourcePath,
			TargetPath: r.TargetPath,
			Label:      fmt.Sprintf("move %s -> %s", filepath.Base(r.SourcePath), filepath.Base(r.TargetPath)),
		})
	}

	if mvErr != nil {
		var remaining []domain.PostActionStep
		firstFailed := ""
		for i := range moves {
			m := moves[i]
			if _, ok := movedSrcSet[normalizePathKey(m.SourcePath)]; ok {
				continue
			}
			stOutcome := domain.PostActionStepNotPerformed
			msg := ""
			if firstFailed == "" {
				stOutcome = domain.PostActionStepError
				msg = mvErr.Error()
				firstFailed = fmt.Sprintf("move %s -> %s", filepath.Base(m.SourcePath), filepath.Base(m.TargetPath))
			}
			remaining = append(remaining, domain.PostActionStep{
				Kind:       domain.PostActionStepMoveArtifact,
				Outcome:    stOutcome,
				SourcePath: m.SourcePath,
				TargetPath: m.TargetPath,
				Label:      fmt.Sprintf("move %s -> %s", filepath.Base(m.SourcePath), filepath.Base(m.TargetPath)),
				Message:    msg,
			})
		}
		outcome.ExecutedSteps = executed
		outcome.RemainingSteps = remaining
		outcome.FailedStepLabel = firstFailed
		return executed, movedByDst, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, mvErr)
	}

	return executed, movedByDst, nil
}

// resolveTorrentRenameSequence упорядочивает переименования в qBittorrent:
// цепочки A->B, B->C идут с конца (B->C, A->B), а циклы A<->B разрываются
// через уникальное временное имя в том же каталоге.
func resolveTorrentRenameSequence(steps []orderedRenameStep) []orderedRenameStep {
	if len(steps) <= 1 {
		return steps
	}

	n := len(steps)
	srcIndex := make(map[string]int, n)
	reserved := make(map[string]struct{}, n*2)
	for i := range steps {
		normSrc := domain.NormalizeSnapshotPath(steps[i].from)
		normDst := domain.NormalizeSnapshotPath(steps[i].to)
		srcIndex[normSrc] = i
		reserved[strings.ToLower(normSrc)] = struct{}{}
		reserved[strings.ToLower(normDst)] = struct{}{}
	}

	// nextIdx[i] — индекс шага, освобождающего целевой путь steps[i].to, либо -1.
	nextIdx := make([]int, n)
	hasIncoming := make([]bool, n)
	for i := range steps {
		if j, ok := srcIndex[domain.NormalizeSnapshotPath(steps[i].to)]; ok && j != i {
			nextIdx[i] = j
			hasIncoming[j] = true
		} else {
			nextIdx[i] = -1
		}
	}

	emitted := make([]bool, n)
	out := emitRenameChains(steps, nextIdx, hasIncoming, emitted)
	return append(out, emitRenameCycles(steps, nextIdx, emitted, reserved)...)
}

func emitRenameChains(steps []orderedRenameStep, nextIdx []int, hasIncoming, emitted []bool) []orderedRenameStep {
	var out []orderedRenameStep
	for i := range steps {
		if hasIncoming[i] || emitted[i] {
			continue
		}
		var chain []int
		for cur := i; cur != -1 && !emitted[cur]; cur = nextIdx[cur] {
			chain = append(chain, cur)
			emitted[cur] = true
		}
		for k := len(chain) - 1; k >= 0; k-- {
			out = append(out, steps[chain[k]])
		}
	}
	return out
}

func emitRenameCycles(steps []orderedRenameStep, nextIdx []int, emitted []bool, reserved map[string]struct{}) []orderedRenameStep {
	var out []orderedRenameStep
	tmpSeq := 0
	for i := range steps {
		if emitted[i] {
			continue
		}
		var cycle []int
		for cur := i; cur != -1 && !emitted[cur]; cur = nextIdx[cur] {
			cycle = append(cycle, cur)
			emitted[cur] = true
		}
		if len(cycle) == 0 {
			continue
		}
		first := steps[cycle[0]]
		tmpSeq++
		tmpPath := uniqueTempRelPath(first.from, tmpSeq, reserved)
		out = append(out, orderedRenameStep{
			from:  first.from,
			to:    tmpPath,
			label: fmt.Sprintf("rename temp %s -> %s", first.from, tmpPath),
		})
		for k := len(cycle) - 1; k >= 1; k-- {
			out = append(out, steps[cycle[k]])
		}
		out = append(out, orderedRenameStep{
			from:  tmpPath,
			to:    first.to,
			label: fmt.Sprintf("rename temp %s -> %s", tmpPath, first.to),
		})
	}
	return out
}

func uniqueTempRelPath(refPath string, seq int, reserved map[string]struct{}) string {
	dir := dirOfRelPath(refPath)
	ext := path.Ext(normalizeSlashPath(refPath))
	tag := domain.NewUUIDv7()
	if len(tag) > tempTagLen {
		tag = tag[len(tag)-tempTagLen:]
	}
	for n := seq; ; n++ {
		name := fmt.Sprintf(".zamazka-tmp-%s-%d%s", tag, n, ext)
		cand := joinRelPath(dir, name)
		key := strings.ToLower(domain.NormalizeSnapshotPath(cand))
		if _, used := reserved[key]; !used {
			reserved[key] = struct{}{}
			return cand
		}
	}
}

func buildRenameDBUpdate(
	rec *domain.PostActionRecord,
	plan *computedRenamePlan,
	movedRemuxByDst map[string]domain.FileIdentity,
	newPosterID domain.FileIdentity,
	newNFOID domain.FileIdentity,
	nfoUpdated bool,
) *domain.PostActionDBUpdate {
	key := rec.Completed.Summary.Key
	hash := rec.Completed.Summary.TorrentHash
	newRev := domain.HistoryRevision(domain.NewUUIDv7())

	fact := rec.Completed.Fact
	fact.Revision = newRev
	fact.Renames = plan.updatedRenames
	fact.Summary.Title = plan.title
	fact.Summary.Subtitle = plan.subtitle
	if key.ContentType == domain.CategoryKino {
		fact.MovieVersion = plan.movieVersion
	}

	var (
		removePaths []string
		upserts     []domain.ExternalArtifact
	)

	if plan.isRemux {
		rm, up := applyRemuxArtifactUpdates(rec, plan, movedRemuxByDst, &fact)
		removePaths = append(removePaths, rm...)
		upserts = append(upserts, up...)
	}

	if plan.singleFilePosterRename != nil && plan.oldPosterArtifact != nil {
		removePaths = append(removePaths, plan.oldPosterArtifact.FilePath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType,
			TorrentHash: hash,
			Kind:        domain.ArtifactPosterFile,
			FilePath:    plan.singleFilePosterRename.TargetPath,
			Identity:    newPosterID,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactPosterFile, plan.singleFilePosterRename.TargetPath, newPosterID, plan.oldPosterArtifact.FilePath)
	}

	if plan.willRecreateNFO && nfoUpdated && plan.oldNFOArtifact != nil {
		if !pathsEqual(plan.oldNFOArtifact.FilePath, plan.newNFOPath) {
			removePaths = append(removePaths, plan.oldNFOArtifact.FilePath)
		}
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType,
			TorrentHash: hash,
			Kind:        domain.ArtifactNFOFile,
			FilePath:    plan.newNFOPath,
			Identity:    newNFOID,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactNFOFile, plan.newNFOPath, newNFOID, plan.oldNFOArtifact.FilePath)
		fact.Summary.HasNFO = true
	}

	updateFirstAndLastTargets(&fact.Summary, plan.plannedRenames)

	targetPathCol := rec.TargetPath
	if plan.isRemux {
		targetPathCol = plan.newTargetDir
	}

	return &domain.PostActionDBUpdate{
		Key:                 key,
		ExpectedRevision:    rec.Completed.Summary.Revision,
		NewRevision:         newRev,
		Title:               plan.title,
		Year:                plan.year,
		Season:              plan.seasonNum,
		Mode:                plan.mode,
		CustomPattern:       plan.pattern,
		PosterURL:           rec.PosterURL,
		TargetPath:          targetPathCol,
		Fact:                fact,
		UpsertArtifacts:     upserts,
		RemoveArtifactPaths: removePaths,
	}
}

func applyRemuxArtifactUpdates(
	rec *domain.PostActionRecord,
	plan *computedRenamePlan,
	movedRemuxByDst map[string]domain.FileIdentity,
	fact *domain.EnrichmentFact,
) (removePaths []string, upserts []domain.ExternalArtifact) {
	key := rec.Completed.Summary.Key
	hash := rec.Completed.Summary.TorrentHash
	fact.TargetPath = plan.newTargetDir
	fact.Summary.BasePath = plan.newTargetDir
	hasExtras := false

	oldEpByPath := make(map[string]domain.ExternalArtifact)
	for i := range rec.Completed.Artifacts {
		art := rec.Completed.Artifacts[i]
		if art.Kind == domain.ArtifactRemuxEpisode {
			oldEpByPath[normalizePathKey(art.FilePath)] = art
			continue
		}
		targetAbs, isExtra := remuxNonEpisodeTarget(art.Kind, plan.newTargetDir, art.FilePath)
		if isExtra {
			hasExtras = true
		}
		if targetAbs == "" || pathsEqual(art.FilePath, targetAbs) {
			continue
		}
		id := resolveMovedIdentity(movedRemuxByDst, targetAbs, art.Identity)
		removePaths = append(removePaths, art.FilePath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType, TorrentHash: hash, Kind: art.Kind,
			FilePath: targetAbs, SourcePath: art.SourcePath, Identity: id,
		})
		fact.Files = upsertFactFile(fact.Files, art.Kind, targetAbs, id, art.FilePath)
	}

	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if p.Kind != string(domain.ArtifactRemuxEpisode) || pathsEqual(p.CurrentPath, p.TargetPath) {
			continue
		}
		oldArt := oldEpByPath[normalizePathKey(p.CurrentPath)]
		id := resolveMovedIdentity(movedRemuxByDst, p.TargetPath, oldArt.Identity)
		removePaths = append(removePaths, p.CurrentPath)
		upserts = append(upserts, domain.ExternalArtifact{
			ContentType: key.ContentType, TorrentHash: hash, Kind: domain.ArtifactRemuxEpisode,
			FilePath: p.TargetPath, SourcePath: firstNonEmpty(oldArt.SourcePath, p.SourcePath), Identity: id,
		})
		fact.Files = upsertFactFile(fact.Files, domain.ArtifactRemuxEpisode, p.TargetPath, id, p.CurrentPath)
	}

	newPrivateDirs := collectRemuxPrivateDirs(plan.mediaRoot, plan.newTargetDir, hasExtras)
	fact.Scopes = updateRemuxScopePrivateDirs(fact.Scopes, plan.mediaRoot, newPrivateDirs)
	return removePaths, upserts
}

func remuxNonEpisodeTarget(kind domain.ExternalArtifactKind, newTargetDir, oldPath string) (targetAbs string, isExtra bool) {
	switch kind {
	case domain.ArtifactRemuxPoster, domain.ArtifactPosterFile:
		return filepath.Join(newTargetDir, filepath.Base(oldPath)), false
	case domain.ArtifactRemuxExtra:
		return filepath.Join(newTargetDir, extrasDirName, filepath.Base(oldPath)), true
	default:
		return "", false
	}
}

func resolveMovedIdentity(movedByDst map[string]domain.FileIdentity, targetAbs string, fallback domain.FileIdentity) domain.FileIdentity {
	if newID, ok := movedByDst[normalizePathKey(targetAbs)]; ok {
		return newID
	}
	return fallback
}

func updateFirstAndLastTargets(summary *domain.HistorySummaryData, planned []domain.PostActionPlannedRename) {
	var first, last string
	for i := range planned {
		p := &planned[i]
		if p.Kind != kindEpisode && p.Kind != kindMovie && p.Kind != string(domain.ArtifactRemuxEpisode) {
			continue
		}
		name := path.Base(strings.ReplaceAll(p.TargetPath, "\\", "/"))
		if first == "" {
			first = name
		}
		last = name
	}
	if first != "" {
		summary.FirstTargetName = first
		summary.LastTargetName = last
	}
}

func collectRemuxPrivateDirs(mediaRoot, targetDir string, hasExtras bool) []string {
	cleanRoot := filepath.Clean(mediaRoot)
	cleanTarget := filepath.Clean(targetDir)
	seen := make(map[string]struct{})
	var dirs []string
	add := func(d string) {
		c := filepath.Clean(d)
		if !isPathWithinRoot(cleanRoot, c) {
			return
		}
		if _, ok := seen[c]; ok {
			return
		}
		seen[c] = struct{}{}
		dirs = append(dirs, c)
	}
	if hasExtras {
		add(filepath.Join(cleanTarget, extrasDirName))
	}
	add(cleanTarget)
	add(filepath.Dir(cleanTarget))
	sort.Strings(dirs)
	return dirs
}

func collectScopePrivateDirs(scopes []domain.HistoryScope, mediaRoot string) []string {
	if mediaRoot == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var dirs []string
	for i := range scopes {
		sc := &scopes[i]
		if sc.MediaRoot == "" || !pathsEqual(sc.MediaRoot, mediaRoot) {
			continue
		}
		for _, d := range sc.PrivateDirs {
			if !isPathWithinRoot(mediaRoot, d) {
				continue
			}
			key := normalizePathKey(d)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			dirs = append(dirs, filepath.Clean(d))
		}
	}
	return dirs
}

func updateRemuxScopePrivateDirs(scopes []domain.HistoryScope, mediaRoot string, newDirs []string) []domain.HistoryScope {
	updated := false
	out := make([]domain.HistoryScope, len(scopes))
	for i := range scopes {
		out[i] = scopes[i]
		if out[i].MediaRoot != "" && pathsEqual(out[i].MediaRoot, mediaRoot) {
			out[i].PrivateDirs = newDirs
			updated = true
		}
	}
	if !updated {
		out = append(out, domain.HistoryScope{
			Root:        filepath.Clean(mediaRoot),
			MediaRoot:   filepath.Clean(mediaRoot),
			PrivateDirs: newDirs,
		})
	}
	return out
}

func extractSerialSeasonLabel(rec *domain.PostActionRecord) string {
	if strings.TrimSpace(rec.PlanJSON) != "" {
		var sp domain.SeriesRenamePlan
		if err := json.Unmarshal([]byte(rec.PlanJSON), &sp); err == nil {
			if s := firstNonEmpty(sp.SeasonCode, sp.Season); s != "" {
				return s
			}
		}
	}
	return rec.Completed.Fact.Summary.Subtitle
}

func resolveSeason(raw, fallback string) (num int, code string, err error) {
	chosen := strings.TrimSpace(raw)
	if chosen == "" {
		chosen = strings.TrimSpace(fallback)
	}
	if chosen == "" {
		return 0, "", fmt.Errorf("%w: season is required", domain.ErrPostActionInvalidInput)
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(chosen, "S"), "s")
	n, convErr := strconv.Atoi(trimmed)
	if convErr != nil || n < 0 {
		return 0, "", fmt.Errorf("%w: invalid season %q", domain.ErrPostActionInvalidInput, chosen)
	}
	return n, fmt.Sprintf("S%02d", n), nil
}

func isFourDigits(s string) bool {
	if len(s) != yearDigitCount {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractSourceNames(renames []domain.HistoryRename) []string {
	out := make([]string, 0, len(renames))
	for i := range renames {
		out = append(out, renames[i].SourceName)
	}
	return out
}

func extractEpisodeNumberFromName(name string) (int, bool) {
	base := path.Base(normalizeSlashPath(name))
	if matches := seasonEpisodeCodeRe.FindAllStringSubmatch(base, -1); len(matches) > 0 {
		n, err := strconv.Atoi(matches[len(matches)-1][1])
		if err == nil && n >= 0 {
			return n, true
		}
	}
	m := fallbackEpisodeCodeRe.FindStringSubmatch(base)
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func computeCommonRoot(paths []string) string {
	var commonRoot string
	for _, raw := range paths {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			continue
		}
		parts := strings.Split(clean, "/")
		if len(parts) < 2 || parts[0] == "" {
			return ""
		}
		if commonRoot == "" {
			commonRoot = parts[0]
			continue
		}
		if parts[0] != commonRoot {
			return ""
		}
	}
	return commonRoot
}

func collectAnimePlanPaths(plan *domain.AnimeEnrichmentPlan) []string {
	var paths []string
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		paths = append(paths, ep.VideoSourcePath)
		for j := range ep.Tracks {
			paths = append(paths, ep.Tracks[j].SourcePath)
		}
	}
	if plan.PosterFile != "" {
		paths = append(paths, plan.PosterFile)
	}
	paths = append(paths, plan.ExtraFiles...)
	paths = append(paths, plan.FontFiles...)
	paths = append(paths, plan.SkippedFiles...)
	return paths
}

func collectAnimeMovingSources(plan *domain.AnimeEnrichmentPlan) map[string]struct{} {
	moving := make(map[string]struct{})
	add := func(raw string) {
		if clean := normalizeSlashPath(raw); clean != "" {
			moving[strings.ToLower(clean)] = struct{}{}
		}
	}
	for i := range plan.Episodes {
		add(plan.Episodes[i].VideoSourcePath)
		for j := range plan.Episodes[i].Tracks {
			add(plan.Episodes[i].Tracks[j].SourcePath)
		}
	}
	add(plan.PosterFile)
	for _, rawExtra := range plan.ExtraFiles {
		add(rawExtra)
	}
	return moving
}

func reserveAnimeNonMovingTargets(plan *domain.AnimeEnrichmentPlan, moving, used map[string]struct{}) {
	reserve := func(raw string) {
		clean := normalizeSlashPath(raw)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, isMoving := moving[key]; isMoving {
			return
		}
		used[key] = struct{}{}
	}
	for i := range plan.Snapshot.Files {
		reserve(plan.Snapshot.Files[i].Path)
	}
	for _, p := range plan.SkippedFiles {
		reserve(p)
	}
	for _, p := range plan.FontFiles {
		reserve(p)
	}
}

func uniqueTargetRelPath(dir, fileName string, used map[string]struct{}) string {
	ext := path.Ext(fileName)
	stem := strings.TrimSuffix(fileName, ext)
	candidate := joinRelPath(dir, fileName)
	if _, exists := used[strings.ToLower(candidate)]; !exists {
		used[strings.ToLower(candidate)] = struct{}{}
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		candidate = joinRelPath(dir, numbered)
		if _, exists := used[strings.ToLower(candidate)]; !exists {
			used[strings.ToLower(candidate)] = struct{}{}
			return candidate
		}
	}
}

func normalizeForeignMap(raw map[string]string) map[string]string {
	out := make(map[string]string, len(raw))
	for p, owner := range raw {
		out[normalizePathKey(p)] = owner
	}
	return out
}
