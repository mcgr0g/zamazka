package postactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	actionRename       = "rename"
	actionRenameDryRun = "rename_dry_run"
	actionPoster       = "poster"
	actionNFOSave      = "nfo_save"
	actionNFODelete    = "nfo_delete"

	parentDirSegment       = ".."
	extrasDirName          = "extras"
	baseLogAttrsCount      = 8
	defaultMutationTimeout = 2 * time.Minute
)

// Dependencies содержит зависимости прикладного сервиса пост-действий.
type Dependencies struct {
	Repo            Repository
	Torrents        TorrentOperations
	Fetcher         PosterFetcher
	Files           FileOperations
	Guard           MutationGuard
	MovieParser     MovieParser
	SeriesParser    SeriesParser
	AnimeParser     AnimeParser
	LifecycleCtx    context.Context
	MutationTimeout time.Duration
	Log             *slog.Logger
}

// Service координирует проверку доступности, повторное переименование, постеры и nfo-файлы.
type Service struct {
	lifecycleCtx    context.Context
	mutationTimeout time.Duration
	repo            Repository
	torrents        TorrentOperations
	fetcher         PosterFetcher
	files           FileOperations
	guard           MutationGuard
	movieParser     MovieParser
	seriesParser    SeriesParser
	animeParser     AnimeParser
	log             *slog.Logger
}

// NewService создаёт прикладной сервис действий после обогащения.
func NewService(deps *Dependencies) (*Service, error) {
	if deps == nil {
		return nil, errors.New("postactions dependencies are required")
	}
	if deps.Repo == nil {
		return nil, errors.New("postactions repository is required")
	}
	if deps.Files == nil {
		return nil, errors.New("postactions file operations are required")
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	lifecycleCtx := deps.LifecycleCtx
	if lifecycleCtx == nil {
		lifecycleCtx = context.Background()
	}
	mutationTimeout := deps.MutationTimeout
	if mutationTimeout <= 0 {
		mutationTimeout = defaultMutationTimeout
	}

	return &Service{
		lifecycleCtx:    lifecycleCtx,
		mutationTimeout: mutationTimeout,
		repo:            deps.Repo,
		torrents:        deps.Torrents,
		fetcher:         deps.Fetcher,
		files:           deps.Files,
		guard:           deps.Guard,
		movieParser:     deps.MovieParser,
		seriesParser:    deps.SeriesParser,
		animeParser:     deps.AnimeParser,
		log:             log,
	}, nil
}

func (s *Service) mutationContext() (context.Context, context.CancelFunc) {
	base := s.lifecycleCtx
	if base == nil {
		base = context.Background()
	}
	timeout := s.mutationTimeout
	if timeout <= 0 {
		timeout = defaultMutationTimeout
	}
	return context.WithTimeout(base, timeout)
}

func (s *Service) lockMutation(ctx context.Context, hash string) (func(), error) {
	if s.guard == nil || strings.TrimSpace(hash) == "" {
		return func() {}, nil
	}
	return s.guard.Lock(ctx, hash)
}

func (s *Service) loadRecordForMutation(ctx context.Context, key domain.HistoryKey, expectedRev domain.HistoryRevision) (*domain.PostActionRecord, func(), error) {
	initial, err := s.repo.GetCompletedForPostActions(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	hash := strings.TrimSpace(initial.Completed.Summary.TorrentHash)
	release, err := s.lockMutation(ctx, hash)
	if err != nil {
		return nil, nil, err
	}

	rec, err := s.repo.GetCompletedForPostActions(ctx, key)
	if err != nil {
		release()
		return nil, nil, err
	}
	if rec.Completed.Summary.Revision != expectedRev {
		release()
		return nil, nil, fmt.Errorf("%w: %s", domain.ErrHistoryRevisionConflict, key)
	}
	return rec, release, nil
}

type availabilityState struct {
	available     bool
	blockedCode   domain.PostActionBlockedCode
	blockedReason string
	torrentView   *domain.PostActionTorrentView
	err           error
}

// InspectCardState проверяет доступность пост-действий, состояние постера и применимость nfo-файла для карточки.
func (s *Service) InspectCardState(ctx context.Context, key domain.HistoryKey) (*domain.PostActionCardState, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: invalid history key", domain.ErrPostActionInvalidRequest)
	}

	rec, err := s.repo.GetCompletedForPostActions(ctx, key)
	if err != nil {
		return nil, err
	}

	avail := s.inspectAvailability(ctx, rec)
	isRemux := isRemuxRecord(rec)

	state := &domain.PostActionCardState{
		Available:     avail.available,
		BlockedCode:   avail.blockedCode,
		BlockedReason: avail.blockedReason,
		Revision:      rec.Completed.Summary.Revision,
		CustomPattern: rec.CustomPattern,
		PosterURL:     rec.PosterURL,
		IsRemux:       isRemux,
	}

	if avail.torrentView != nil {
		state.IsSingleFileTorrent = isSingleFileTorrent(avail.torrentView)
	}

	if posterArt := findOwnPosterArtifact(rec); posterArt != nil {
		state.HasPoster = true
		state.PosterFileName = filepath.Base(posterArt.FilePath)
	} else {
		state.HasPoster = rec.Completed.Fact.Summary.HasPoster
	}

	if nfoArt := findOwnNFOArtifact(rec); nfoArt != nil {
		state.HasNFO = true
		state.NFOFileName = filepath.Base(nfoArt.FilePath)
	}

	eligible, reason, _ := evaluateNFOEligibility(rec)
	state.NFOEligible = eligible
	if !eligible {
		state.NFOIneligibleReason = reason
	}

	return state, nil
}

func (s *Service) inspectAvailability(ctx context.Context, rec *domain.PostActionRecord) availabilityState {
	if isRemuxRecord(rec) {
		return s.inspectRemuxAvailability(ctx, rec)
	}
	return s.inspectTorrentAvailability(ctx, rec)
}

func (s *Service) inspectRemuxAvailability(ctx context.Context, rec *domain.PostActionRecord) availabilityState {
	mediaRoot := resolveRemuxMediaRoot(rec)
	if mediaRoot == "" || strings.TrimSpace(rec.TargetPath) == "" {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedRemuxMissing,
			blockedReason: "Каталог медиатеки переупаковки не определён в записи истории.",
			err:           fmt.Errorf("%w: media root or target directory missing", domain.ErrPostActionRemuxMissing),
		}
	}

	episodePaths := collectRemuxEpisodePaths(rec)
	if len(episodePaths) == 0 {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedRemuxMissing,
			blockedReason: "В записи истории не найдены файлы эпизодов переупаковки.",
			err:           fmt.Errorf("%w: no remux episode paths registered", domain.ErrPostActionRemuxMissing),
		}
	}

	missing, err := s.files.CheckFilesExist(ctx, mediaRoot, episodePaths)
	if err != nil {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedRemuxMissing,
			blockedReason: "Не удалось проверить каталог медиатеки и файлы переупаковки на диске.",
			err:           fmt.Errorf("%w: %w", domain.ErrPostActionRemuxMissing, err),
		}
	}
	if len(missing) > 0 {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedRemuxMissing,
			blockedReason: fmt.Sprintf("В каталоге медиатеки отсутствуют готовые файлы переупаковки (%d шт.).", len(missing)),
			err:           fmt.Errorf("%w: missing %d file(s)", domain.ErrPostActionRemuxMissing, len(missing)),
		}
	}

	return availabilityState{available: true}
}

func (s *Service) inspectTorrentAvailability(ctx context.Context, rec *domain.PostActionRecord) availabilityState {
	if s.torrents == nil {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedQBUnavailable,
			blockedReason: "Подключение к qBittorrent недоступно.",
			err:           domain.ErrPostActionQBUnavailable,
		}
	}

	hash := strings.TrimSpace(rec.Completed.Summary.TorrentHash)
	view, err := s.torrents.InspectWithFiles(ctx, hash)
	if err != nil {
		if errors.Is(err, domain.ErrPostActionTorrentAbsent) {
			return availabilityState{
				blockedCode:   domain.PostActionBlockedTorrentAbsent,
				blockedReason: "Загрузка отсутствует в qBittorrent.",
				err:           err,
			}
		}
		wrapped := err
		if !errors.Is(err, domain.ErrPostActionQBUnavailable) {
			wrapped = fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, err)
		}
		return availabilityState{
			blockedCode:   domain.PostActionBlockedQBUnavailable,
			blockedReason: "Нет связи с qBittorrent — повторите попытку позже.",
			err:           wrapped,
		}
	}
	if !view.Present {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedTorrentAbsent,
			blockedReason: "Загрузка отсутствует в qBittorrent.",
			err:           fmt.Errorf("%w: %s", domain.ErrPostActionTorrentAbsent, hash),
		}
	}

	if missing := findMissingTorrentFiles(&rec.Completed.Fact, &view); len(missing) > 0 {
		return availabilityState{
			blockedCode:   domain.PostActionBlockedFilesDiverged,
			blockedReason: fmt.Sprintf("Текущие файлы загрузки в qBittorrent не соответствуют истории (не найдено: %d).", len(missing)),
			torrentView:   &view,
			err:           fmt.Errorf("%w: missing %d file(s)", domain.ErrPostActionFilesDiverged, len(missing)),
		}
	}

	return availabilityState{
		available:   true,
		torrentView: &view,
	}
}

func findMissingTorrentFiles(fact *domain.EnrichmentFact, view *domain.PostActionTorrentView) []string {
	present := make(map[string]struct{}, len(view.Files))
	for i := range view.Files {
		norm := domain.NormalizeSnapshotPath(view.Files[i].Path)
		if norm != "" {
			present[norm] = struct{}{}
		}
	}

	var missing []string
	for i := range fact.Renames {
		target := strings.TrimSpace(fact.Renames[i].TargetName)
		if target == "" {
			continue
		}
		norm := domain.NormalizeSnapshotPath(target)
		if _, ok := present[norm]; !ok {
			missing = append(missing, target)
		}
	}
	return missing
}

func isRemuxRecord(rec *domain.PostActionRecord) bool {
	return rec != nil &&
		rec.Completed.Summary.Key.ContentType == domain.CategoryAnime &&
		rec.Strategy == domain.StrategyRemux
}

func resolveRemuxMediaRoot(rec *domain.PostActionRecord) string {
	for i := range rec.Completed.Fact.Scopes {
		if mr := strings.TrimSpace(rec.Completed.Fact.Scopes[i].MediaRoot); mr != "" {
			return filepath.Clean(mr)
		}
	}
	cleanTarget := strings.TrimSpace(rec.TargetPath)
	if cleanTarget == "" {
		return ""
	}
	parent := filepath.Dir(filepath.Clean(cleanTarget))
	grandParent := filepath.Dir(parent)
	if grandParent == "" || grandParent == parent {
		return ""
	}
	return filepath.Clean(grandParent)
}

type resolvedRemuxEpisode struct {
	episodeNum    int
	hasEpisodeNum bool
	currentPath   string
	sourcePath    string
}

type remuxSourceLookups struct {
	factByPath   map[string]string
	renameByPath map[string]string
	renameByBase map[string]string
	planEpBySrc  map[string]int
	planSrcByEp  map[int]string
}

func buildRemuxSourceLookups(rec *domain.PostActionRecord) remuxSourceLookups {
	lookups := remuxSourceLookups{
		factByPath:   make(map[string]string),
		renameByPath: make(map[string]string),
		renameByBase: make(map[string]string),
		planEpBySrc:  make(map[string]int),
		planSrcByEp:  make(map[int]string),
	}
	for i := range rec.Completed.Fact.Files {
		f := &rec.Completed.Fact.Files[i]
		if f.Kind == domain.ArtifactRemuxEpisode && strings.TrimSpace(f.SourcePath) != "" && strings.TrimSpace(f.Path) != "" {
			lookups.factByPath[normalizePathKey(f.Path)] = strings.TrimSpace(f.SourcePath)
		}
	}
	for i := range rec.Completed.Fact.Renames {
		rn := &rec.Completed.Fact.Renames[i]
		src := strings.TrimSpace(rn.SourceName)
		tgt := strings.TrimSpace(rn.TargetName)
		if src == "" || tgt == "" {
			continue
		}
		lookups.renameByPath[normalizePathKey(tgt)] = src
		lookups.renameByBase[strings.ToLower(filepath.Base(tgt))] = src
	}
	if strings.TrimSpace(rec.PlanJSON) != "" {
		var ap domain.AnimeEnrichmentPlan
		if json.Unmarshal([]byte(rec.PlanJSON), &ap) == nil {
			for i := range ap.Episodes {
				ep := &ap.Episodes[i]
				if normSrc := domain.NormalizeSnapshotPath(ep.VideoSourcePath); normSrc != "" {
					lookups.planEpBySrc[normSrc] = ep.EpisodeNumber
				}
				if strings.TrimSpace(ep.VideoSourcePath) != "" {
					lookups.planSrcByEp[ep.EpisodeNumber] = strings.TrimSpace(ep.VideoSourcePath)
				}
			}
		}
	}
	return lookups
}

func resolveRemuxEpisodeSource(art *domain.ExternalArtifact, currentPath string, lookups *remuxSourceLookups) string {
	if src := strings.TrimSpace(art.SourcePath); src != "" {
		return src
	}
	pathKey := normalizePathKey(currentPath)
	if src := lookups.factByPath[pathKey]; src != "" {
		return src
	}
	if src := lookups.renameByPath[pathKey]; src != "" {
		return src
	}
	return lookups.renameByBase[strings.ToLower(filepath.Base(currentPath))]
}

func resolveRemuxEpisodes(rec *domain.PostActionRecord) []resolvedRemuxEpisode {
	if rec == nil {
		return nil
	}
	var episodeArtifacts []domain.ExternalArtifact
	for i := range rec.Completed.Artifacts {
		art := &rec.Completed.Artifacts[i]
		if art.Kind == domain.ArtifactRemuxEpisode && strings.TrimSpace(art.FilePath) != "" {
			episodeArtifacts = append(episodeArtifacts, *art)
		}
	}
	if len(episodeArtifacts) == 0 {
		return nil
	}

	lookups := buildRemuxSourceLookups(rec)
	episodes := make([]resolvedRemuxEpisode, 0, len(episodeArtifacts))
	for i := range episodeArtifacts {
		art := &episodeArtifacts[i]
		currentPath := filepath.Clean(strings.TrimSpace(art.FilePath))
		sourcePath := resolveRemuxEpisodeSource(art, currentPath, &lookups)

		epNum, hasEpNum := extractEpisodeNumberFromName(filepath.Base(currentPath))
		if !hasEpNum && sourcePath != "" {
			if plannedNum, ok := lookups.planEpBySrc[domain.NormalizeSnapshotPath(sourcePath)]; ok {
				epNum = plannedNum
				hasEpNum = true
			}
		}
		if sourcePath == "" && hasEpNum {
			sourcePath = lookups.planSrcByEp[epNum]
		}
		episodes = append(episodes, resolvedRemuxEpisode{
			episodeNum:    epNum,
			hasEpisodeNum: hasEpNum,
			currentPath:   currentPath,
			sourcePath:    sourcePath,
		})
	}

	sort.Slice(episodes, func(i, j int) bool {
		if episodes[i].hasEpisodeNum != episodes[j].hasEpisodeNum {
			return episodes[i].hasEpisodeNum
		}
		if episodes[i].episodeNum != episodes[j].episodeNum {
			return episodes[i].episodeNum < episodes[j].episodeNum
		}
		return normalizePathKey(episodes[i].currentPath) < normalizePathKey(episodes[j].currentPath)
	})
	return episodes
}

func collectRemuxEpisodePaths(rec *domain.PostActionRecord) []string {
	episodes := resolveRemuxEpisodes(rec)
	if len(episodes) == 0 {
		return nil
	}
	paths := make([]string, 0, len(episodes))
	for i := range episodes {
		paths = append(paths, episodes[i].currentPath)
	}
	return paths
}

func isSingleFileTorrent(view *domain.PostActionTorrentView) bool {
	if view == nil {
		return false
	}
	cleanSave := strings.TrimSpace(view.SavePath)
	cleanContent := strings.TrimSpace(view.ContentPath)
	if cleanSave != "" && cleanContent != "" {
		rel, err := filepath.Rel(filepath.Clean(cleanSave), filepath.Clean(cleanContent))
		if err != nil || rel == "." || rel == parentDirSegment || strings.HasPrefix(rel, parentDirSegment+string(filepath.Separator)) {
			return false
		}
		if strings.Contains(normalizeSlashPath(rel), "/") {
			return false
		}
		if len(view.Files) == 1 {
			return !strings.Contains(normalizeSlashPath(view.Files[0].Path), "/")
		}
		return len(view.Files) == 0
	}
	if len(view.Files) == 1 {
		return !strings.Contains(normalizeSlashPath(view.Files[0].Path), "/")
	}
	return false
}

func findOwnPosterArtifact(rec *domain.PostActionRecord) *domain.ExternalArtifact {
	var remuxPoster *domain.ExternalArtifact
	for i := range rec.Completed.Artifacts {
		art := &rec.Completed.Artifacts[i]
		if art.Kind == domain.ArtifactPosterFile {
			return art
		}
		if art.Kind == domain.ArtifactRemuxPoster && remuxPoster == nil {
			remuxPoster = art
		}
	}
	return remuxPoster
}

func findOwnNFOArtifact(rec *domain.PostActionRecord) *domain.ExternalArtifact {
	for i := range rec.Completed.Artifacts {
		art := &rec.Completed.Artifacts[i]
		if art.Kind == domain.ArtifactNFOFile {
			return art
		}
	}
	return nil
}

func ensureRootScope(scopes []domain.HistoryScope, root string) []domain.HistoryScope {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	if cleanRoot == "" {
		return scopes
	}
	for i := range scopes {
		if scopes[i].Root != "" && pathsEqual(scopes[i].Root, cleanRoot) {
			return scopes
		}
	}
	return append(scopes, domain.HistoryScope{Root: cleanRoot})
}

func upsertFactFile(files []domain.HistoryFactFile, kind domain.ExternalArtifactKind, filePath string, id domain.FileIdentity, replaceOldPath string) []domain.HistoryFactFile {
	out := make([]domain.HistoryFactFile, 0, len(files)+1)
	replaced := false
	for i := range files {
		f := files[i]
		if replaceOldPath != "" && pathsEqual(f.Path, replaceOldPath) {
			continue
		}
		if pathsEqual(f.Path, filePath) {
			f.Kind = kind
			f.Path = filePath
			f.Identity = id
			replaced = true
		}
		out = append(out, f)
	}
	if !replaced {
		out = append(out, domain.HistoryFactFile{
			Kind:     kind,
			Path:     filePath,
			Identity: id,
		})
	}
	return out
}

func removeFactFile(files []domain.HistoryFactFile, targetPath string) []domain.HistoryFactFile {
	out := make([]domain.HistoryFactFile, 0, len(files))
	for i := range files {
		if pathsEqual(files[i].Path, targetPath) {
			continue
		}
		out = append(out, files[i])
	}
	return out
}

func normalizeSlashPath(raw string) string {
	return strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
}

func dirOfRelPath(rel string) string {
	d := path.Dir(normalizeSlashPath(rel))
	if d == "." || d == "/" {
		return ""
	}
	return d
}

func joinRelPath(parts ...string) string {
	nonEmpty := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	return path.Join(nonEmpty...)
}

func isCaseInsensitiveOS() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

func normalizePathKey(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if isCaseInsensitiveOS() {
		return strings.ToLower(clean)
	}
	return clean
}

func pathsEqual(a, b string) bool {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == "" || cb == "" {
		return false
	}
	return normalizePathKey(ca) == normalizePathKey(cb)
}

func isPathWithinRoot(root, target string) bool {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	cleanTarget := filepath.Clean(strings.TrimSpace(target))
	if cleanRoot == "" || cleanTarget == "" {
		return false
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != parentDirSegment && !strings.HasPrefix(rel, parentDirSegment+string(filepath.Separator))
}

func isSameOrWithinPath(a, b string) bool {
	if pathsEqual(a, b) {
		return true
	}
	return isPathWithinRoot(a, b) || isPathWithinRoot(b, a)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Service) logAction(ctx context.Context, key domain.HistoryKey, action, stage string, err error, extra ...any) {
	attrs := make([]any, 0, baseLogAttrsCount+len(extra))
	attrs = append(attrs,
		"content_type", key.ContentType,
		"id", key.ID,
		"action", action,
		"stage", stage,
	)
	if err != nil {
		attrs = append(attrs, "error_class", classifyLogError(err), "error", err)
	}
	attrs = append(attrs, extra...)
	if err != nil {
		s.log.WarnContext(ctx, "post-action failed", attrs...)
		return
	}
	s.log.InfoContext(ctx, "post-action completed", attrs...)
}

var logErrorClasses = []struct {
	target error
	class  string
}{
	{domain.ErrHistoryRevisionConflict, "revision_conflict"},
	{domain.ErrPostActionQBUnavailable, "qb_unavailable"},
	{domain.ErrPostActionQBOutcomeUnknown, "qb_outcome_unknown"},
	{domain.ErrPostActionQBRejected, "qb_rejected"},
	{domain.ErrPostActionTorrentAbsent, "torrent_absent"},
	{domain.ErrPostActionFilesDiverged, "files_diverged"},
	{domain.ErrPostActionRemuxMissing, "remux_missing"},
	{domain.ErrPostActionInvalidPattern, "invalid_pattern"},
	{domain.ErrPostActionInvalidInput, "invalid_input"},
	{domain.ErrPostActionTargetConflict, "target_conflict"},
	{domain.ErrPostActionInvalidPosterURL, "invalid_poster_url"},
	{domain.ErrPostActionPosterURLBlocked, "poster_url_blocked"},
	{domain.ErrPostActionPosterTooLarge, "poster_too_large"},
	{domain.ErrPostActionPosterInvalidImage, "poster_invalid_image"},
	{domain.ErrPostActionPosterFetchFailed, "poster_fetch_failed"},
	{domain.ErrPostActionNFONotEligible, "nfo_not_eligible"},
	{domain.ErrPostActionPartialFailure, "partial_failure"},
	{domain.ErrPostActionHistorySaveFailed, "history_save_failed"},
	{domain.ErrPostActionFilesystemFailed, "filesystem_failed"},
}

func classifyLogError(err error) string {
	if err == nil {
		return ""
	}
	for _, entry := range logErrorClasses {
		if errors.Is(err, entry.target) {
			return entry.class
		}
	}
	return "unexpected_error"
}
