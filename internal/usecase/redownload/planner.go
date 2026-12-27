package redownload

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const (
	reuseReasonSourceSizeChanged = "source_size_changed"
	reuseReasonNewEpisode        = "new_episode"
	defaultSeasonDigits          = "1"
	osNameDarwin                 = "darwin"
	osNameWindows                = "windows"
	parentDirToken               = ".."
)

type planBuildResult struct {
	BlockReason      domain.RedownloadBlockReason
	BlockDetail      string
	MoviePlan        *domain.MovieRenamePlan
	SeriesPlan       *domain.SeriesRenamePlan
	AnimePlan        *domain.AnimeEnrichmentPlan
	RemuxReuseCount  int
	RemuxBuildCount  int
	RemuxSizeChanged int
	RemuxNewEpisodes int
	Warnings         []string
}

type planner struct {
	torrents TorrentReader
	mkv      MKVChecker
	parsers  Parsers
	opts     Options
}

func (p *planner) buildPlanFromCandidate(
	ctx context.Context,
	contentType domain.DownloadCategory,
	dl *TorrentDownload,
	files []domain.InputSnapshotFile,
	cand *domain.RedownloadHistoryCandidate,
) (planBuildResult, error) {
	if dl == nil || cand == nil {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Отсутствуют данные загрузки или связанной записи истории.",
		}, nil
	}

	paths := extractFilePaths(files)
	snapshot := domain.BuildInputSnapshot(dl.Hash, files, p.opts.ParserVersion, p.opts.ConfigVersion)
	replaceTarget := &domain.HistoryReplaceTarget{
		Key:              cand.Key,
		OldHash:          cand.TorrentHash,
		ExpectedRevision: cand.Revision,
	}

	switch contentType {
	case domain.CategoryKino:
		return p.buildMoviePlan(paths, &snapshot, replaceTarget, cand), nil
	case domain.CategorySerial:
		return p.buildSeriesPlan(paths, &snapshot, replaceTarget, cand), nil
	case domain.CategoryAnime:
		return p.buildAnimePlan(ctx, dl, paths, &snapshot, replaceTarget, cand)
	default:
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Неподдерживаемый тип контента.",
		}, nil
	}
}

func (p *planner) buildMoviePlan(
	paths []string,
	snapshot *domain.InputSnapshot,
	replaceTarget *domain.HistoryReplaceTarget,
	cand *domain.RedownloadHistoryCandidate,
) planBuildResult {
	if p.parsers.Movie == nil {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Парсер фильмов не инициализирован.",
		}
	}
	classified := p.parsers.Movie.ClassifyMovieFiles(paths)
	if len(classified.VideoFiles) == 0 {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "В загрузке фильма не найдено видеофайлов.",
		}
	}
	if len(classified.VideoFiles) > 1 {
		return planBuildResult{
			BlockReason: domain.BlockMovieMultipleVideos,
			BlockDetail: fmt.Sprintf("В загрузке фильма обнаружено более одного видеофайла (%d) — выберите основной файл в обычном анализе.", len(classified.VideoFiles)),
		}
	}

	mainFile := classified.VideoFiles[0]
	title := firstNonEmpty(cand.Title, cand.Fact.Summary.Title)
	year := strings.TrimSpace(cand.Year)
	version := strings.TrimSpace(cand.Fact.MovieVersion)
	ext := path.Ext(domain.NormalizeSnapshotPath(mainFile))

	targetName, ok := mediaparse.FormatMovieTargetName(title, year, version, ext)
	if !ok {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Не удалось сформировать имя фильма из сохранённых метаданных истории.",
		}
	}

	targetPath := joinWithSourceDir(mainFile, targetName)
	mode := domain.ModeAuto
	if strings.TrimSpace(cand.CustomPattern) != "" {
		mode = domain.ModeManual
	}
	return planBuildResult{
		MoviePlan: &domain.MovieRenamePlan{
			TorrentHash:    snapshot.TorrentHash,
			MainSourceFile: mainFile,
			TargetName:     targetName,
			Title:          title,
			Year:           year,
			Mode:           mode,
			MatchedPattern: strings.TrimSpace(cand.CustomPattern),
			Snapshot:       *snapshot,
			Changes:        []domain.MovieRenameChange{{SourcePath: mainFile, TargetPath: targetPath}},
			ReplaceHistory: replaceTarget,
		},
	}
}

func (p *planner) buildSeriesPlan(
	paths []string,
	snapshot *domain.InputSnapshot,
	replaceTarget *domain.HistoryReplaceTarget,
	cand *domain.RedownloadHistoryCandidate,
) planBuildResult {
	if p.parsers.Series == nil {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Парсер сериалов не инициализирован.",
		}
	}
	classified := p.parsers.Series.ClassifyFiles(paths)
	if len(classified.VideoFiles) == 0 {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "В загрузке сериала не найдено видеофайлов.",
		}
	}

	customPat := strings.TrimSpace(cand.CustomPattern)
	var outcome mediaparse.SeriesParseOutcome
	if customPat != "" {
		outcome = p.parsers.Series.ParseSeriesWithPattern(classified.VideoFiles, customPat)
	} else {
		outcome = p.parsers.Series.ParseSeriesWithStrategies(classified.VideoFiles)
	}
	if outcome.MissingEpisodeToken || len(outcome.MatchedVideos) == 0 || len(outcome.UnrecognizedVideos) > 0 {
		return planBuildResult{
			BlockReason: domain.BlockPatternMismatch,
			BlockDetail: "Прежний паттерн не разобрал часть видеофайлов новой загрузки сериала.",
		}
	}

	matches := append([]mediaparse.SeriesVideoMatch(nil), outcome.MatchedVideos...)
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].EpisodeNum != matches[j].EpisodeNum {
			return matches[i].EpisodeNum < matches[j].EpisodeNum
		}
		return matches[i].Path < matches[j].Path
	})
	if hasDuplicateSeriesEpisode(matches) {
		return planBuildResult{
			BlockReason: domain.BlockPatternMismatch,
			BlockDetail: "Обнаружены дубликаты номеров серий при применении прежнего паттерна.",
		}
	}

	title := firstNonEmpty(cand.Title, cand.Fact.Summary.Title)
	season := extractSeasonDigits(cand.Fact.Summary.Subtitle, matches[0].Season)
	seasonNum, _ := strconv.Atoi(season)
	seasonCode := fmt.Sprintf("S%02d", max(seasonNum, 0))

	changes := make([]domain.SeriesRenameChange, 0, len(matches))
	detectedParts := make([]string, 0, len(matches))
	for i := range matches {
		m := &matches[i]
		epToken := firstNonEmpty(m.Episode, fmt.Sprintf("%02d", m.EpisodeNum))
		targetName, ok := mediaparse.FormatSeriesTargetName(title, season, epToken, path.Ext(domain.NormalizeSnapshotPath(m.Path)))
		if !ok {
			return planBuildResult{
				BlockReason: domain.BlockPresetInvalid,
				BlockDetail: fmt.Sprintf("Не удалось сформировать имя для серии %d.", m.EpisodeNum),
			}
		}
		changes = append(changes, domain.SeriesRenameChange{
			EpisodeNumber: m.EpisodeNum,
			SourcePath:    m.Path,
			TargetPath:    joinWithSourceDir(m.Path, targetName),
			TargetName:    targetName,
		})
		detectedParts = append(detectedParts, fmt.Sprintf("E%02d", m.EpisodeNum))
	}

	mode := domain.ModeAuto
	if customPat != "" {
		mode = domain.ModeManual
	}
	return planBuildResult{
		SeriesPlan: &domain.SeriesRenamePlan{
			TorrentHash:     snapshot.TorrentHash,
			Title:           title,
			Season:          season,
			SeasonCode:      seasonCode,
			Mode:            mode,
			MatchedPattern:  outcome.MatchedPattern,
			DetectedParts:   detectedParts,
			FirstTargetName: changes[0].TargetName,
			LastTargetName:  changes[len(changes)-1].TargetName,
			RangeSummary:    fmt.Sprintf("… распознано %d серий …", len(changes)),
			Snapshot:        *snapshot,
			Changes:         changes,
			ReplaceHistory:  replaceTarget,
		},
	}
}

func (p *planner) buildAnimePlan(
	ctx context.Context,
	dl *TorrentDownload,
	paths []string,
	snapshot *domain.InputSnapshot,
	replaceTarget *domain.HistoryReplaceTarget,
	cand *domain.RedownloadHistoryCandidate,
) (planBuildResult, error) {
	if p.parsers.Anime == nil {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "Парсер аниме не инициализирован.",
		}, nil
	}

	classified := p.parsers.Anime.ClassifyAnimeFiles(paths)
	if len(classified.VideoFiles) == 0 {
		return planBuildResult{
			BlockReason: domain.BlockPresetInvalid,
			BlockDetail: "В загрузке аниме не найдено видеофайлов.",
		}, nil
	}

	strategy := cand.Strategy
	if strategy == "" {
		strategy = domain.StrategyFlatRename
	}

	var targetCatSavePath string
	if strategy == domain.StrategyRemux {
		var (
			block *planBuildResult
			err   error
		)
		targetCatSavePath, block, err = p.checkRemuxTargetOverlap(ctx, dl)
		if err != nil {
			return planBuildResult{}, err
		}
		if block != nil {
			return *block, nil
		}
	}

	outcome, customPat := p.parseAnimeOutcome(&classified, dl.Name, cand.CustomPattern)
	if outcome.MissingEpisodeToken || len(outcome.MatchedVideos) != len(classified.VideoFiles) || len(outcome.MatchedVideos) == 0 {
		return planBuildResult{
			BlockReason: domain.BlockPatternMismatch,
			BlockDetail: "Прежний паттерн не разобрал часть видеофайлов новой загрузки аниме.",
		}, nil
	}

	videos := append([]mediaparse.AnimeMediaMatch(nil), outcome.MatchedVideos...)
	sort.Slice(videos, func(i, j int) bool {
		if videos[i].EpisodeNum != videos[j].EpisodeNum {
			return videos[i].EpisodeNum < videos[j].EpisodeNum
		}
		return videos[i].Path < videos[j].Path
	})
	if hasDuplicateAnimeEpisode(videos) {
		return planBuildResult{
			BlockReason: domain.BlockPatternMismatch,
			BlockDetail: "Обнаружены дубликаты номеров серий аниме при применении прежнего паттерна.",
		}, nil
	}

	title := firstNonEmpty(cand.Title, cand.Fact.Summary.Title)
	seasonNum := max(cand.Season, 1)
	seasonStr := strconv.Itoa(seasonNum)
	seasonCode := fmt.Sprintf("S%02d", seasonNum)

	episodes, blockRes := buildAnimeEpisodePlans(title, seasonStr, videos, &outcome, cand)
	if blockRes != nil {
		return *blockRes, nil
	}

	mode := domain.ModeAuto
	if customPat != "" {
		mode = domain.ModeManual
	}
	extraFiles := append([]string(nil), classified.ExtraVideos...)
	extraFiles = append(extraFiles, classified.ExtraTracks...)
	sort.Strings(extraFiles)
	fontFiles := append([]string(nil), classified.FontFiles...)
	sort.Strings(fontFiles)

	plan := &domain.AnimeEnrichmentPlan{
		TorrentHash:            snapshot.TorrentHash,
		Title:                  title,
		SeasonCode:             seasonCode,
		Mode:                   mode,
		DefaultStrategy:        strategy,
		SelectedStrategy:       strategy,
		MatchedPattern:         outcome.MatchedPattern,
		FirstTargetName:        episodes[0].RemuxTargetName,
		LastTargetName:         episodes[len(episodes)-1].RemuxTargetName,
		RangeSummary:           fmt.Sprintf("… распознано %d серий …", len(episodes)),
		PosterFile:             classified.PosterFile,
		ExtraFiles:             extraFiles,
		FontFiles:              fontFiles,
		SelectedVoiceGroups:    append([]string(nil), cand.VoiceGroups...),
		SelectedSubtitleGroups: append([]string(nil), cand.SubtitleGroups...),
		Episodes:               episodes,
		SkippedFiles:           collectSkippedAnimeTracks(&classified, episodes),
		Snapshot:               *snapshot,
		ReplaceHistory:         replaceTarget,
	}

	res := planBuildResult{AnimePlan: plan}
	if strategy == domain.StrategyRemux {
		p.applyRemuxReuse(ctx, targetCatSavePath, cand, plan, &res)
	}
	return res, nil
}

func (p *planner) checkRemuxTargetOverlap(ctx context.Context, dl *TorrentDownload) (targetCatSavePath string, block *planBuildResult, err error) {
	if p.torrents == nil {
		return "", nil, domain.ErrRedownloadQBUnavailable
	}
	targetCatSavePath, err = p.torrents.GetCategorySavePath(ctx, p.opts.Categories.AnimeEnriched)
	if err != nil {
		return "", nil, err
	}
	if pathsOverlap(dl.SavePath, targetCatSavePath) {
		return "", &planBuildResult{
			BlockReason: domain.BlockRemuxTargetOverlap,
			BlockDetail: "Каталог загрузки совпадает с каталогом целевой категории переупаковки — запись готовых файлов поверх исходника запрещена.",
		}, nil
	}
	return targetCatSavePath, nil, nil
}

func collectSkippedAnimeTracks(classified *mediaparse.AnimeClassification, episodes []domain.AnimeEpisodePlan) []string {
	selected := make(map[string]struct{})
	for i := range episodes {
		for j := range episodes[i].Tracks {
			norm := domain.NormalizeSnapshotPath(episodes[i].Tracks[j].SourcePath)
			if norm != "" {
				selected[norm] = struct{}{}
			}
		}
	}
	seen := make(map[string]struct{})
	var skipped []string
	addIfUnselected := func(paths []string) {
		for _, raw := range paths {
			norm := domain.NormalizeSnapshotPath(raw)
			if norm == "" {
				continue
			}
			if _, ok := selected[norm]; ok {
				continue
			}
			if _, dup := seen[norm]; dup {
				continue
			}
			seen[norm] = struct{}{}
			skipped = append(skipped, norm)
		}
	}
	addIfUnselected(classified.AudioFiles)
	addIfUnselected(classified.SubtitleFiles)
	sort.Strings(skipped)
	return skipped
}

func (p *planner) parseAnimeOutcome(
	classified *mediaparse.AnimeClassification,
	torrentName, rawPattern string,
) (outcome mediaparse.AnimeParseOutcome, customPat string) {
	customPat = strings.TrimSpace(rawPattern)
	if customPat != "" {
		return p.parsers.Anime.ParseAnimeWithPattern(*classified, torrentName, customPat), customPat
	}
	return p.parsers.Anime.ParseAnimeWithStrategies(*classified, torrentName), ""
}

func buildAnimeEpisodePlans(
	title, seasonStr string,
	videos []mediaparse.AnimeMediaMatch,
	outcome *mediaparse.AnimeParseOutcome,
	cand *domain.RedownloadHistoryCandidate,
) ([]domain.AnimeEpisodePlan, *planBuildResult) {
	audioByEp := groupMatchesByEpisode(outcome.MatchedAudio)
	subByEp := groupMatchesByEpisode(outcome.MatchedSubtitles)
	episodes := make([]domain.AnimeEpisodePlan, 0, len(videos))

	for i := range videos {
		v := &videos[i]
		epToken := firstNonEmpty(v.Episode, fmt.Sprintf("%02d", v.EpisodeNum))
		baseName, ok := mediaparse.FormatAnimeEpisodeBaseName(title, seasonStr, epToken)
		if !ok {
			return nil, &planBuildResult{
				BlockReason: domain.BlockPresetInvalid,
				BlockDetail: fmt.Sprintf("Не удалось сформировать имя для эпизода %d.", v.EpisodeNum),
			}
		}
		remuxTarget, _ := mediaparse.FormatAnimeRemuxTargetName(title, seasonStr, epToken)
		videoExt := path.Ext(domain.NormalizeSnapshotPath(v.Path))

		tracks, missingGroup, missingKind := resolveOrderedEpisodeTracks(
			title, seasonStr, epToken,
			cand.VoiceGroups, audioByEp[v.EpisodeNum], domain.AnimeTrackKindAudio,
			cand.SubtitleGroups, subByEp[v.EpisodeNum], domain.AnimeTrackKindSubtitles,
		)
		if missingGroup != "" {
			label := "озвучки"
			if missingKind == domain.AnimeTrackKindSubtitles {
				label = "субтитров"
			}
			return nil, &planBuildResult{
				BlockReason: domain.BlockMissingAnimeGroup,
				BlockDetail: fmt.Sprintf("Для эпизода E%02d отсутствует ранее выбранная группа %s «%s».", v.EpisodeNum, label, missingGroup),
			}
		}

		episodes = append(episodes, domain.AnimeEpisodePlan{
			EpisodeNumber:    v.EpisodeNum,
			EpisodeCode:      fmt.Sprintf("E%02d", v.EpisodeNum),
			VideoSourcePath:  v.Path,
			BaseTargetName:   baseName,
			RemuxTargetName:  remuxTarget,
			FlatVideoTarget:  baseName + videoExt,
			Tracks:           tracks,
			RemuxStatus:      domain.AnimeEpisodeRemuxStatusNeedsBuild,
			BuildFingerprint: domain.BuildEpisodeFingerprint(remuxTarget, v.Path, tracks, nil),
		})
	}
	return episodes, nil
}

func resolveOrderedEpisodeTracks(
	title, seasonStr, epToken string,
	voiceOrder []string, audioMatches []mediaparse.AnimeMediaMatch, audioKind domain.AnimeTrackKind,
	subOrder []string, subMatches []mediaparse.AnimeMediaMatch, subKind domain.AnimeTrackKind,
) (tracks []domain.AnimeEpisodeTrackPlan, missingGroup string, missingKind domain.AnimeTrackKind) {
	audioTracks, missAudio := appendGroupTracks(title, seasonStr, epToken, voiceOrder, audioMatches, audioKind)
	if missAudio != "" {
		return nil, missAudio, audioKind
	}
	subTracks, missSub := appendGroupTracks(title, seasonStr, epToken, subOrder, subMatches, subKind)
	if missSub != "" {
		return nil, missSub, subKind
	}
	tracks = make([]domain.AnimeEpisodeTrackPlan, 0, len(audioTracks)+len(subTracks))
	tracks = append(tracks, audioTracks...)
	tracks = append(tracks, subTracks...)
	return tracks, "", ""
}

func appendGroupTracks(
	title, seasonStr, epToken string,
	groupOrder []string,
	matches []mediaparse.AnimeMediaMatch,
	kind domain.AnimeTrackKind,
) (tracks []domain.AnimeEpisodeTrackPlan, missingGroup string) {
	if len(groupOrder) == 0 {
		return nil, ""
	}
	byGroup := make(map[string][]mediaparse.AnimeMediaMatch, len(matches))
	for i := range matches {
		key := strings.ToLower(strings.TrimSpace(matches[i].GroupName))
		byGroup[key] = append(byGroup[key], matches[i])
	}

	var result []domain.AnimeEpisodeTrackPlan
	for _, group := range groupOrder {
		trimmed := strings.TrimSpace(group)
		if trimmed == "" {
			continue
		}
		found := byGroup[strings.ToLower(trimmed)]
		if len(found) == 0 {
			return nil, trimmed
		}
		sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
		m := &found[0]
		flatName, _ := mediaparse.FormatAnimeTrackTargetName(
			title, seasonStr, epToken, m.Language, trimmed, path.Ext(domain.NormalizeSnapshotPath(m.Path)),
		)
		result = append(result, domain.AnimeEpisodeTrackPlan{
			Kind:           kind,
			Group:          trimmed,
			Language:       m.Language,
			SourcePath:     m.Path,
			FlatTargetName: flatName,
		})
	}
	return result, ""
}

func (p *planner) applyRemuxReuse(
	ctx context.Context,
	targetCatSavePath string,
	cand *domain.RedownloadHistoryCandidate,
	plan *domain.AnimeEnrichmentPlan,
	res *planBuildResult,
) {
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		ep.BuildFingerprint = domain.BuildEpisodeFingerprint(ep.RemuxTargetName, ep.VideoSourcePath, ep.Tracks, plan.FontFiles)
	}

	var oldPlan *domain.AnimeEnrichmentPlan
	if trimmed := strings.TrimSpace(cand.PlanJSON); trimmed != "" {
		var parsed domain.AnimeEnrichmentPlan
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			oldPlan = &parsed
		}
	}

	decisions := domain.EvaluateRemuxRedownloadReuse(&domain.RemuxRedownloadReuseInput{
		TargetCategorySavePath: targetCatSavePath,
		OldPlan:                oldPlan,
		NewPlan:                plan,
		OldArtifacts:           cand.Artifacts,
	})

	targetDir, dirErr := domain.BuildAnimeRemuxTargetDir(targetCatSavePath, plan.Title, plan.SeasonCode)
	dirAccessible := p.mkv != nil && dirErr == nil && p.mkv.CheckDir(ctx, targetDir) == nil

	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		dec := decisions[ep.EpisodeNumber]
		if dec.FingerprintAndSizesOK && dirAccessible {
			status, chkErr := p.mkv.CheckMKV(ctx, dec.TargetFilePath, dec.ExpectedMKVSize)
			if chkErr == nil && status == domain.RemuxFileIntact {
				ep.ReuseReady = true
				ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusReuseReady
				ep.ExistingTargetPath = dec.TargetFilePath
				res.RemuxReuseCount++
				continue
			}
		}

		res.RemuxBuildCount++
		switch dec.Reason {
		case reuseReasonSourceSizeChanged:
			ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsRebuild
			res.RemuxSizeChanged++
		case reuseReasonNewEpisode:
			ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsBuild
			res.RemuxNewEpisodes++
		default:
			ep.RemuxStatus = domain.AnimeEpisodeRemuxStatusNeedsRebuild
		}
	}

	plan.ReusableEpisodesCount = res.RemuxReuseCount
	plan.BuildEpisodesCount = res.RemuxBuildCount
}

func groupMatchesByEpisode(matches []mediaparse.AnimeMediaMatch) map[int][]mediaparse.AnimeMediaMatch {
	grouped := make(map[int][]mediaparse.AnimeMediaMatch)
	for i := range matches {
		ep := matches[i].EpisodeNum
		grouped[ep] = append(grouped[ep], matches[i])
	}
	return grouped
}

func hasDuplicateSeriesEpisode(matches []mediaparse.SeriesVideoMatch) bool {
	for i := 1; i < len(matches); i++ {
		if matches[i].EpisodeNum == matches[i-1].EpisodeNum {
			return true
		}
	}
	return false
}

func hasDuplicateAnimeEpisode(matches []mediaparse.AnimeMediaMatch) bool {
	for i := 1; i < len(matches); i++ {
		if matches[i].EpisodeNum == matches[i-1].EpisodeNum {
			return true
		}
	}
	return false
}

func extractSeasonDigits(subtitle, parsedSeason string) string {
	cleaned := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(subtitle), "S"), "s")
	if n, err := strconv.Atoi(cleaned); err == nil && n >= 0 {
		return strconv.Itoa(n)
	}
	parsed := strings.TrimSpace(parsedSeason)
	if n, err := strconv.Atoi(parsed); err == nil && n >= 0 {
		return strconv.Itoa(n)
	}
	return defaultSeasonDigits
}

func joinWithSourceDir(sourcePath, targetName string) string {
	dir := path.Dir(domain.NormalizeSnapshotPath(sourcePath))
	if dir == "." || dir == "" {
		return targetName
	}
	return path.Join(dir, targetName)
}

func extractFilePaths(files []domain.InputSnapshotFile) []string {
	paths := make([]string, 0, len(files))
	for i := range files {
		paths = append(paths, files[i].Path)
	}
	return paths
}

func pathsOverlap(a, b string) bool {
	ca := resolveOverlapComparablePath(a)
	cb := resolveOverlapComparablePath(b)
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == osNameDarwin || runtime.GOOS == osNameWindows {
		ca = strings.ToLower(ca)
		cb = strings.ToLower(cb)
	}
	return isSameOrSubdir(ca, cb) || isSameOrSubdir(cb, ca)
}

func resolveOverlapComparablePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = filepath.Clean(resolved)
	}
	return clean
}

func isSameOrSubdir(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != parentDirToken && !strings.HasPrefix(rel, parentDirToken+string(filepath.Separator)))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
