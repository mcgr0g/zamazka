package postactions

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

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
