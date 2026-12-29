package postactions

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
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
