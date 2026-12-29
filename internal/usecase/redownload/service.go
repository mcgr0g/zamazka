package redownload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"zamazka/internal/domain"
)

// Service обнаруживает, проверяет и применяет перезагрузки для фильмов, сериалов и аниме
// как из категорий ожидания, так и из целевых категорий после обогащения.
type Service struct {
	torrents     TorrentReader
	history      HistoryStore
	applier      PlanApplier
	planner      *planner
	opts         Options
	logger       *slog.Logger
	tickInterval time.Duration

	scanMu sync.Mutex

	failMu     sync.Mutex
	failedAuto map[string]string
	cache      *evalCache

	bgMu      sync.Mutex
	bgStarted bool
	bgWG      sync.WaitGroup
}

// NewService создаёт прикладной сервис перезагрузок.
func NewService(
	torrents TorrentReader,
	history HistoryStore,
	applier PlanApplier,
	mkv MKVChecker,
	parsers Parsers,
	opts *Options,
	logger *slog.Logger,
) *Service {
	var cfg Options
	if opts != nil {
		cfg = *opts
	}
	if cfg.Strategy == "" {
		cfg.Strategy = domain.RedownloadManual
	}
	if logger == nil {
		logger = slog.Default()
	}
	var tickInterval time.Duration
	if cfg.ScanIntervalMin > 0 {
		tickInterval = time.Duration(cfg.ScanIntervalMin) * time.Minute
	}
	return &Service{
		torrents:     torrents,
		history:      history,
		applier:      applier,
		planner:      &planner{torrents: torrents, mkv: mkv, parsers: parsers, opts: cfg},
		opts:         cfg,
		logger:       logger,
		tickInterval: tickInterval,
		failedAuto:   make(map[string]string),
		cache:        newEvalCache(cfg.FilesCacheTTL),
	}
}

type batchEvalOpts struct {
	useCache         bool
	bypassFilesCache bool
	candidatesDigest string
}

// EvaluateSection оценивает загрузки категории ожидания и ищет подтверждённые перезагрузки
// в целевой категории после обогащения, исключая все завершённые хеши из истории всех типов.
func (s *Service) EvaluateSection(
	ctx context.Context,
	contentType domain.DownloadCategory,
	pendingTorrents []TorrentDownload,
) (domain.RedownloadSectionResult, error) {
	result := domain.RedownloadSectionResult{
		Badges: make(map[string]domain.RedownloadBadge),
	}
	if s.torrents == nil {
		return result, domain.ErrRedownloadQBUnavailable
	}
	if s.history == nil {
		return result, errors.New("history store is required")
	}

	allDownloads, err := s.torrents.GetAllDownloads(ctx)
	if err != nil {
		return result, err
	}
	completedRaw, err := s.history.ListCompletedHashes(ctx)
	if err != nil {
		return result, err
	}
	candidates, err := s.history.ListCompletedForRedownload(ctx, contentType)
	if err != nil {
		return result, err
	}
	if len(candidates) == 0 {
		return result, nil
	}

	activeByHash := buildActiveIndex(allDownloads)
	s.cache.prune(activeByHash)
	completedSet := normalizeCompletedSet(completedRaw)
	candidatesDigest := computeCandidatesDigest(candidates)
	if candidatesDigest == "" {
		return result, nil
	}
	evalOpts := batchEvalOpts{
		useCache:         true,
		candidatesDigest: candidatesDigest,
	}
	pendingCat, enrichedCat := s.opts.Categories.pair(contentType)

	if err := s.evaluatePendingSection(ctx, contentType, pendingCat, pendingTorrents, allDownloads, candidates, activeByHash, completedSet, evalOpts, &result); err != nil {
		return result, err
	}
	if err := s.evaluateTargetSection(ctx, contentType, pendingCat, enrichedCat, allDownloads, candidates, activeByHash, completedSet, evalOpts, &result); err != nil {
		return result, err
	}

	sortTargetRedownloads(result.TargetItems)
	return result, nil
}

func (s *Service) evaluatePendingSection(
	ctx context.Context,
	contentType domain.DownloadCategory,
	pendingCat string,
	pendingTorrents, allDownloads []TorrentDownload,
	candidates []domain.RedownloadHistoryCandidate,
	activeByHash map[string]*TorrentDownload,
	completedSet map[string]struct{},
	evalOpts batchEvalOpts,
	result *domain.RedownloadSectionResult,
) error {
	items := pendingTorrents
	if items == nil {
		items = filterByCategory(allDownloads, pendingCat)
	}
	for i := range items {
		origHash := items[i].Hash
		normHash := normalizeHash(origHash)
		if _, done := completedSet[normHash]; done {
			continue
		}
		dl := mergePendingDownload(&items[i], activeByHash[normHash])
		eval, err := s.evaluateSingleTorrent(ctx, contentType, &dl, candidates, activeByHash, evalOpts)
		if err != nil {
			return err
		}
		if eval.Status == domain.RedownloadStatusReady || eval.Status == domain.RedownloadStatusBlocked {
			result.Badges[origHash] = buildRedownloadBadge(eval)
		}
	}
	return nil
}

func (s *Service) evaluateTargetSection(
	ctx context.Context,
	contentType domain.DownloadCategory,
	pendingCat, enrichedCat string,
	allDownloads []TorrentDownload,
	candidates []domain.RedownloadHistoryCandidate,
	activeByHash map[string]*TorrentDownload,
	completedSet map[string]struct{},
	evalOpts batchEvalOpts,
	result *domain.RedownloadSectionResult,
) error {
	if enrichedCat == "" || enrichedCat == pendingCat {
		return nil
	}
	for i := range allDownloads {
		dl := &allDownloads[i]
		if strings.TrimSpace(dl.Category) != enrichedCat {
			continue
		}
		if _, done := completedSet[normalizeHash(dl.Hash)]; done {
			continue
		}
		if !domain.IsDownloadCompleteForRedownload(dl.Progress, dl.State) {
			continue
		}
		eval, err := s.evaluateSingleTorrent(ctx, contentType, dl, candidates, activeByHash, evalOpts)
		if err != nil {
			return err
		}
		if eval.Status != domain.RedownloadStatusReady && eval.Status != domain.RedownloadStatusBlocked {
			continue
		}
		result.TargetItems = append(result.TargetItems, domain.TargetRedownloadItem{
			Hash:     dl.Hash,
			Name:     dl.Name,
			Category: dl.Category,
			SavePath: dl.SavePath,
			Size:     dl.Size,
			NumFiles: dl.NumFiles,
			AddedOn:  dl.AddedOn,
			State:    dl.State,
			Progress: dl.Progress,
			Badge:    buildRedownloadBadge(eval),
		})
	}
	return nil
}

// IsTargetRedownload подтверждает, что незарегистрированный торрент в целевой категории
// соответствует завершённой записи истории данного типа (второй слой защиты удаления).
func (s *Service) IsTargetRedownload(
	ctx context.Context,
	contentType domain.DownloadCategory,
	rawHash string,
) (bool, error) {
	hash := strings.TrimSpace(rawHash)
	_, enrichedCat := s.opts.Categories.pair(contentType)
	if hash == "" || enrichedCat == "" {
		return false, nil
	}
	if s.torrents == nil {
		return false, domain.ErrRedownloadQBUnavailable
	}
	if s.history == nil {
		return false, errors.New("history store is required")
	}

	completed, err := s.history.IsCompletedHash(ctx, hash)
	if err != nil || completed {
		return false, err
	}

	allDownloads, err := s.torrents.GetAllDownloads(ctx)
	if err != nil {
		return false, err
	}
	activeByHash := buildActiveIndex(allDownloads)
	dl := activeByHash[normalizeHash(hash)]
	if dl == nil || strings.TrimSpace(dl.Category) != enrichedCat {
		return false, nil
	}
	if !domain.IsDownloadCompleteForRedownload(dl.Progress, dl.State) {
		return false, nil
	}

	candidates, err := s.history.ListCompletedForRedownload(ctx, contentType)
	if err != nil || len(candidates) == 0 {
		return false, err
	}
	eval, err := s.evaluateSingleTorrent(ctx, contentType, dl, candidates, activeByHash, batchEvalOpts{})
	if err != nil {
		return false, err
	}
	return eval.Status == domain.RedownloadStatusReady || eval.Status == domain.RedownloadStatusBlocked, nil
}

// Inspect выполняет полную оценку загрузки из категории ожидания или целевой категории для экрана 10.
func (s *Service) Inspect(
	ctx context.Context,
	contentType domain.DownloadCategory,
	rawHash string,
) (*domain.RedownloadEvaluation, error) {
	hash := strings.TrimSpace(rawHash)
	if hash == "" {
		return nil, domain.ErrRedownloadNotFound
	}
	if s.torrents == nil {
		return nil, domain.ErrRedownloadQBUnavailable
	}
	if s.history == nil {
		return nil, errors.New("history store is required")
	}

	allDownloads, err := s.torrents.GetAllDownloads(ctx)
	if err != nil {
		return nil, err
	}
	completedRaw, err := s.history.ListCompletedHashes(ctx)
	if err != nil {
		return nil, err
	}

	activeByHash := buildActiveIndex(allDownloads)
	completedSet := normalizeCompletedSet(completedRaw)
	normHash := normalizeHash(hash)
	dl := activeByHash[normHash]
	if dl == nil {
		return nil, domain.ErrRedownloadNotFound
	}
	if _, done := completedSet[normHash]; done {
		return nil, domain.ErrRedownloadNotFound
	}

	fromTarget, ok := resolveInspectCategory(&s.opts.Categories, contentType, dl.Category)
	if !ok {
		return nil, domain.ErrRedownloadNotFound
	}

	candidates, err := s.history.ListCompletedForRedownload(ctx, contentType)
	if err != nil {
		return nil, err
	}
	eval, err := s.evaluateSingleTorrent(ctx, contentType, dl, candidates, activeByHash, batchEvalOpts{})
	if err != nil {
		return nil, err
	}
	if fromTarget && eval.Status == domain.RedownloadStatusNone {
		return nil, domain.ErrRedownloadNotFound
	}
	return eval, nil
}

// Apply повторно проверяет все предохранители, сверяет ревизию/снимок и делегирует применение (или DryRun).
func (s *Service) Apply(
	ctx context.Context,
	req *domain.RedownloadApplyRequest,
) (*domain.RedownloadApplyOutcome, error) {
	if req == nil {
		return nil, domain.ErrRedownloadNotFound
	}
	if s.applier == nil {
		return nil, errors.New("plan applier is required")
	}

	eval, err := s.Inspect(ctx, req.ContentType, req.TorrentHash)
	if err != nil {
		return nil, err
	}
	if statusErr := checkApplyStatus(eval); statusErr != nil {
		return nil, statusErr
	}
	if revErr := verifyReplaceTargetMatches(req, eval.Candidate); revErr != nil {
		return nil, revErr
	}
	if snapErr := verifyPlanSnapshotMatches(req, eval.FilesFingerprint); snapErr != nil {
		return nil, snapErr
	}

	outcome, err := s.applyEvaluated(ctx, eval, req.DryRun)
	if err != nil {
		return nil, err
	}
	if !req.DryRun {
		s.clearFailedAuto(req.TorrentHash)
		s.cache.invalidateHash(normalizeHash(req.TorrentHash))
	}
	return outcome, nil
}

// ScanAuto выполняет сериализованный проход автоматического применения перезагрузок
// по категориям ожидания и целевым категориям всех типов контента при strategy = "auto".
func (s *Service) ScanAuto(ctx context.Context) (domain.RedownloadScanSummary, error) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	var summary domain.RedownloadScanSummary
	if s.opts.Strategy != domain.RedownloadAuto {
		return summary, nil
	}
	if s.torrents == nil {
		return summary, domain.ErrRedownloadQBUnavailable
	}
	if s.history == nil {
		return summary, errors.New("history store is required")
	}
	if s.applier == nil {
		return summary, errors.New("plan applier is required")
	}

	allDownloads, err := s.torrents.GetAllDownloads(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "redownload auto scan aborted: failed to list downloads", "error", err)
		return summary, err
	}
	completedRaw, err := s.history.ListCompletedHashes(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "redownload auto scan aborted: failed to list completed hashes", "error", err)
		return summary, err
	}

	activeByHash := buildActiveIndex(allDownloads)
	completedSet := normalizeCompletedSet(completedRaw)
	s.pruneFailedAuto(activeByHash)
	s.cache.prune(activeByHash)

	contentTypes := []domain.DownloadCategory{
		domain.CategorySerial,
		domain.CategoryKino,
		domain.CategoryAnime,
	}
	for _, contentType := range contentTypes {
		if ctx.Err() != nil {
			return summary, ctx.Err()
		}
		s.scanAutoSection(ctx, contentType, allDownloads, activeByHash, completedSet, &summary)
	}

	s.logger.InfoContext(
		ctx,
		"redownload auto scan completed",
		"checked", summary.Checked,
		"applied", summary.Applied,
		"blocked", summary.Blocked,
		"skipped_failed", summary.SkippedFailed,
		"errors", summary.Errors,
	)
	return summary, nil
}

func (s *Service) scanAutoSection(
	ctx context.Context,
	contentType domain.DownloadCategory,
	allDownloads []TorrentDownload,
	activeByHash map[string]*TorrentDownload,
	completedSet map[string]struct{},
	summary *domain.RedownloadScanSummary,
) {
	pendingCat, enrichedCat := s.opts.Categories.pair(contentType)
	sectionTorrents := collectSectionDownloads(allDownloads, pendingCat, enrichedCat, completedSet)
	if len(sectionTorrents) == 0 {
		return
	}

	candidates, err := s.history.ListCompletedForRedownload(ctx, contentType)
	if err != nil {
		summary.Errors++
		s.logger.WarnContext(ctx, "redownload auto scan failed to load history candidates", "type", contentType, "error", err)
		return
	}
	if len(candidates) == 0 {
		return
	}
	candidatesDigest := computeCandidatesDigest(candidates)
	if candidatesDigest == "" {
		return
	}

	for i := range sectionTorrents {
		if ctx.Err() != nil {
			return
		}
		s.processAutoTorrent(ctx, contentType, &sectionTorrents[i], candidates, activeByHash, completedSet, candidatesDigest, summary)
	}
}

func (s *Service) processAutoTorrent(
	ctx context.Context,
	contentType domain.DownloadCategory,
	dl *TorrentDownload,
	candidates []domain.RedownloadHistoryCandidate,
	activeByHash map[string]*TorrentDownload,
	completedSet map[string]struct{},
	candidatesDigest string,
	summary *domain.RedownloadScanSummary,
) {
	if !domain.IsDownloadCompleteForRedownload(dl.Progress, dl.State) {
		return
	}
	summary.Checked++

	evalOpts := batchEvalOpts{
		useCache:         true,
		bypassFilesCache: s.hasFailedAuto(dl.Hash),
		candidatesDigest: candidatesDigest,
	}
	eval, err := s.evaluateSingleTorrent(ctx, contentType, dl, candidates, activeByHash, evalOpts)
	if err != nil {
		summary.Errors++
		s.logger.WarnContext(ctx, "redownload auto evaluation failed", "type", contentType, "hash", dl.Hash, "error", err)
		return
	}

	switch eval.Status {
	case domain.RedownloadStatusNone, domain.RedownloadStatusNotReady:
		return
	case domain.RedownloadStatusBlocked:
		summary.Blocked++
		oldHash := ""
		if eval.Candidate != nil {
			oldHash = eval.Candidate.TorrentHash
		}
		s.logger.InfoContext(
			ctx,
			"redownload auto skipped by safeguard",
			"type", contentType,
			"hash", dl.Hash,
			"old_hash", oldHash,
			"reason", eval.BlockReason,
		)
		return
	case domain.RedownloadStatusReady:
	}

	if s.isFailedAuto(dl.Hash, eval.FilesFingerprint) {
		summary.SkippedFailed++
		return
	}

	if _, err := s.applyEvaluated(ctx, eval, false); err != nil {
		summary.Errors++
		s.markFailedAuto(dl.Hash, eval.FilesFingerprint)
		s.logger.WarnContext(ctx, "redownload auto apply failed", "type", contentType, "hash", dl.Hash, "error", err)
		return
	}

	s.clearFailedAuto(dl.Hash)
	s.cache.invalidateHash(normalizeHash(dl.Hash))
	completedSet[normalizeHash(dl.Hash)] = struct{}{}
	summary.Applied++
	oldHash := ""
	if eval.Candidate != nil {
		oldHash = eval.Candidate.TorrentHash
	}
	s.logger.InfoContext(ctx, "redownload auto applied", "type", contentType, "hash", dl.Hash, "old_hash", oldHash)
}

// StartBackground запускает фоновый цикл проверки перезагрузок при strategy = "auto"
// и положительном интервале расписания; повторный вызов безопасен.
func (s *Service) StartBackground(ctx context.Context) {
	if s.opts.Strategy != domain.RedownloadAuto || s.tickInterval <= 0 {
		return
	}

	s.bgMu.Lock()
	if s.bgStarted {
		s.bgMu.Unlock()
		return
	}
	s.bgStarted = true
	s.bgWG.Add(1)
	s.bgMu.Unlock()

	go func() {
		defer s.bgWG.Done()
		if ctx.Err() != nil {
			return
		}

		s.logger.InfoContext(ctx, "redownload scanner started", "interval", s.tickInterval.String())
		defer s.logger.InfoContext(ctx, "redownload scanner stopped")

		_, _ = s.ScanAuto(ctx)

		ticker := time.NewTicker(s.tickInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				_, _ = s.ScanAuto(ctx)
			}
		}
	}()
}

// Wait ожидает завершения фоновой горутины проверки перезагрузок.
func (s *Service) Wait() {
	s.bgWG.Wait()
}

func (s *Service) evaluateSingleTorrent(
	ctx context.Context,
	contentType domain.DownloadCategory,
	dl *TorrentDownload,
	candidates []domain.RedownloadHistoryCandidate,
	activeByHash map[string]*TorrentDownload,
	evalOpts batchEvalOpts,
) (*domain.RedownloadEvaluation, error) {
	eval := &domain.RedownloadEvaluation{
		ContentType: contentType,
		Torrent:     toDomainTorrentInput(dl),
	}
	if !domain.IsDownloadCompleteForRedownload(dl.Progress, dl.State) {
		eval.Status = domain.RedownloadStatusNotReady
		eval.BlockReason = domain.BlockNotComplete
		eval.BlockDetail = "Загрузка ещё не завершена полностью или находится в состоянии проверки."
		return eval, nil
	}

	normHash := normalizeHash(dl.Hash)
	metaKey, cacheable := buildTorrentMetaKey(dl)
	now := time.Now()
	if evalOpts.useCache && !evalOpts.bypassFilesCache && cacheable && s.cache.isNoMatch(normHash, contentType, metaKey, evalOpts.candidatesDigest, now) {
		eval.Status = domain.RedownloadStatusNone
		return eval, nil
	}

	files, err := s.loadTorrentFiles(ctx, dl.Hash, normHash, metaKey, cacheable, evalOpts, now)
	if err != nil {
		return nil, err
	}
	snapshot := domain.BuildInputSnapshot(dl.Hash, files, s.opts.ParserVersion, s.opts.ConfigVersion)
	eval.FilesFingerprint = snapshot.FilesFingerprint

	match := domain.EvaluateRedownloadMatch(&eval.Torrent, files, candidates)
	eval.Diff = match.Diff
	eval.Candidate = match.Candidate
	eval.AmbiguousTitles = match.AmbiguousTitles

	if match.Status == domain.RedownloadStatusNone {
		if evalOpts.useCache && cacheable {
			s.cache.putNoMatch(normHash, contentType, metaKey, evalOpts.candidatesDigest, time.Now())
		}
		eval.Status = domain.RedownloadStatusNone
		return eval, nil
	}
	if match.Status == domain.RedownloadStatusBlocked {
		eval.Status = domain.RedownloadStatusBlocked
		eval.BlockReason = match.BlockReason
		eval.BlockDetail = match.Detail
		return eval, nil
	}

	if oldDL, live := activeByHash[normalizeHash(match.Candidate.TorrentHash)]; live {
		eval.Status = domain.RedownloadStatusBlocked
		eval.BlockReason = domain.BlockLiveOldTorrent
		eval.OldTorrentLive = true
		eval.OldTorrentCat = oldDL.Category
		eval.BlockDetail = "Прежняя загрузка всё ещё присутствует в qBittorrent. Удалите её вручную (при необходимости без файлов) и повторите проверку."
		return eval, nil
	}

	planRes, err := s.planner.buildPlanFromCandidate(ctx, contentType, dl, files, match.Candidate)
	if err != nil {
		return nil, err
	}
	if planRes.BlockReason != "" {
		eval.Status = domain.RedownloadStatusBlocked
		eval.BlockReason = planRes.BlockReason
		eval.BlockDetail = planRes.BlockDetail
		return eval, nil
	}

	eval.Status = domain.RedownloadStatusReady
	eval.MoviePlan = planRes.MoviePlan
	eval.SeriesPlan = planRes.SeriesPlan
	eval.AnimePlan = planRes.AnimePlan
	eval.RemuxReuseCount = planRes.RemuxReuseCount
	eval.RemuxBuildCount = planRes.RemuxBuildCount
	eval.RemuxSizeChanged = planRes.RemuxSizeChanged
	eval.RemuxNewEpisodes = planRes.RemuxNewEpisodes
	eval.Warnings = planRes.Warnings
	return eval, nil
}

func (s *Service) loadTorrentFiles(
	ctx context.Context,
	rawHash, normHash string,
	metaKey torrentMetaKey,
	cacheable bool,
	evalOpts batchEvalOpts,
	now time.Time,
) ([]domain.InputSnapshotFile, error) {
	if evalOpts.useCache && !evalOpts.bypassFilesCache && cacheable {
		if cached, ok := s.cache.getFiles(normHash, metaKey, now); ok {
			return cached, nil
		}
	}
	files, err := s.torrents.GetFiles(ctx, rawHash)
	if err != nil {
		return nil, err
	}
	if cacheable {
		s.cache.putFiles(normHash, metaKey, files, time.Now())
	}
	return files, nil
}

func (s *Service) hasFailedAuto(rawHash string) bool {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	_, ok := s.failedAuto[normalizeHash(rawHash)]
	return ok
}

func (s *Service) applyEvaluated(
	ctx context.Context,
	eval *domain.RedownloadEvaluation,
	dryRun bool,
) (*domain.RedownloadApplyOutcome, error) {
	replace := &domain.HistoryReplaceTarget{
		Key:              eval.Candidate.Key,
		OldHash:          eval.Candidate.TorrentHash,
		ExpectedRevision: eval.Candidate.Revision,
	}

	switch eval.ContentType {
	case domain.CategoryKino:
		return s.applyMovieEvaluated(ctx, eval, replace, dryRun)
	case domain.CategorySerial:
		return s.applySeriesEvaluated(ctx, eval, replace, dryRun)
	case domain.CategoryAnime:
		return s.applyAnimeEvaluated(ctx, eval, replace, dryRun)
	default:
		return nil, fmt.Errorf("%w: unsupported content type %q", domain.ErrRedownloadBlocked, eval.ContentType)
	}
}

func (s *Service) applyMovieEvaluated(
	ctx context.Context,
	eval *domain.RedownloadEvaluation,
	replace *domain.HistoryReplaceTarget,
	dryRun bool,
) (*domain.RedownloadApplyOutcome, error) {
	if eval.MoviePlan == nil {
		return nil, fmt.Errorf("%w: movie plan is missing", domain.ErrRedownloadBlocked)
	}
	planBytes, err := json.Marshal(eval.MoviePlan)
	if err != nil {
		return nil, fmt.Errorf("marshal movie redownload plan: %w", err)
	}
	res, err := s.applier.ApplyMovie(ctx, &domain.MovieApplyRequest{
		Plan:           *eval.MoviePlan,
		DryRun:         dryRun,
		ReplaceHistory: replace,
	})
	if err != nil {
		return nil, err
	}
	return &domain.RedownloadApplyOutcome{
		ContentType: domain.CategoryKino,
		ApplyResult: &res,
		Replace:     replace,
		PlanJSON:    string(planBytes),
	}, nil
}

func (s *Service) applySeriesEvaluated(
	ctx context.Context,
	eval *domain.RedownloadEvaluation,
	replace *domain.HistoryReplaceTarget,
	dryRun bool,
) (*domain.RedownloadApplyOutcome, error) {
	if eval.SeriesPlan == nil {
		return nil, fmt.Errorf("%w: series plan is missing", domain.ErrRedownloadBlocked)
	}
	planBytes, err := json.Marshal(eval.SeriesPlan)
	if err != nil {
		return nil, fmt.Errorf("marshal series redownload plan: %w", err)
	}
	res, err := s.applier.ApplySeries(ctx, &domain.SeriesApplyRequest{
		Plan:           *eval.SeriesPlan,
		DryRun:         dryRun,
		ReplaceHistory: replace,
	})
	if err != nil {
		return nil, err
	}
	return &domain.RedownloadApplyOutcome{
		ContentType: domain.CategorySerial,
		ApplyResult: &res,
		Replace:     replace,
		PlanJSON:    string(planBytes),
	}, nil
}

func (s *Service) applyAnimeEvaluated(
	ctx context.Context,
	eval *domain.RedownloadEvaluation,
	replace *domain.HistoryReplaceTarget,
	dryRun bool,
) (*domain.RedownloadApplyOutcome, error) {
	if eval.AnimePlan == nil {
		return nil, fmt.Errorf("%w: anime plan is missing", domain.ErrRedownloadBlocked)
	}
	planBytes, err := json.Marshal(eval.AnimePlan)
	if err != nil {
		return nil, fmt.Errorf("marshal anime redownload plan: %w", err)
	}
	res, err := s.applier.ApplyAnime(ctx, &domain.AnimeApplyRequest{
		Plan:           *eval.AnimePlan,
		Strategy:       eval.AnimePlan.EffectiveStrategy(),
		DryRun:         dryRun,
		ReplaceHistory: replace,
	})
	if err != nil {
		return nil, err
	}
	return &domain.RedownloadApplyOutcome{
		ContentType: domain.CategoryAnime,
		AnimeResult: &res,
		Replace:     replace,
		PlanJSON:    string(planBytes),
	}, nil
}

func (s *Service) isFailedAuto(rawHash, fingerprint string) bool {
	if fingerprint == "" {
		return false
	}
	s.failMu.Lock()
	defer s.failMu.Unlock()
	stored, ok := s.failedAuto[normalizeHash(rawHash)]
	return ok && stored == fingerprint
}

func (s *Service) markFailedAuto(rawHash, fingerprint string) {
	if fingerprint == "" {
		return
	}
	s.failMu.Lock()
	defer s.failMu.Unlock()
	s.failedAuto[normalizeHash(rawHash)] = fingerprint
}

func (s *Service) clearFailedAuto(rawHash string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	delete(s.failedAuto, normalizeHash(rawHash))
}

func (s *Service) pruneFailedAuto(activeByHash map[string]*TorrentDownload) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	for hash := range s.failedAuto {
		if _, alive := activeByHash[hash]; !alive {
			delete(s.failedAuto, hash)
		}
	}
}

func (c *Categories) pair(contentType domain.DownloadCategory) (pending, enriched string) {
	switch contentType {
	case domain.CategorySerial:
		return strings.TrimSpace(c.SeriesPending), strings.TrimSpace(c.SeriesEnriched)
	case domain.CategoryKino:
		return strings.TrimSpace(c.MoviePending), strings.TrimSpace(c.MovieEnriched)
	case domain.CategoryAnime:
		return strings.TrimSpace(c.AnimePending), strings.TrimSpace(c.AnimeEnriched)
	default:
		return "", ""
	}
}

func resolveInspectCategory(categories *Categories, contentType domain.DownloadCategory, rawCategory string) (fromTarget, ok bool) {
	pendingCat, enrichedCat := categories.pair(contentType)
	dlCat := strings.TrimSpace(rawCategory)
	if pendingCat != "" && dlCat == pendingCat {
		return false, true
	}
	if enrichedCat != "" && dlCat == enrichedCat {
		return true, true
	}
	return false, false
}

func checkApplyStatus(eval *domain.RedownloadEvaluation) error {
	switch eval.Status {
	case domain.RedownloadStatusNotReady:
		return domain.ErrRedownloadNotReady
	case domain.RedownloadStatusNone:
		return domain.ErrRedownloadNoMatch
	case domain.RedownloadStatusBlocked:
		return fmt.Errorf("%w: %s", domain.ErrRedownloadBlocked, eval.BlockReason)
	case domain.RedownloadStatusReady:
		if eval.Candidate == nil {
			return domain.ErrRedownloadNoMatch
		}
		return nil
	default:
		return domain.ErrRedownloadNoMatch
	}
}

func verifyReplaceTargetMatches(req *domain.RedownloadApplyRequest, cand *domain.RedownloadHistoryCandidate) error {
	if reqID := strings.TrimSpace(req.OldID); reqID != "" && reqID != cand.Key.ID {
		return domain.ErrRedownloadRevisionConflict
	}
	if reqOld := strings.TrimSpace(req.OldHash); reqOld != "" && !strings.EqualFold(reqOld, cand.TorrentHash) {
		return domain.ErrRedownloadRevisionConflict
	}
	if !req.ExpectedRevision.Empty() && req.ExpectedRevision != cand.Revision {
		return domain.ErrRedownloadRevisionConflict
	}
	return nil
}

func verifyPlanSnapshotMatches(req *domain.RedownloadApplyRequest, currentFingerprint string) error {
	trimmed := strings.TrimSpace(req.PlanJSON)
	if trimmed == "" {
		return nil
	}
	var fp string
	switch req.ContentType {
	case domain.CategoryKino:
		var plan domain.MovieRenamePlan
		if err := json.Unmarshal([]byte(trimmed), &plan); err != nil {
			return domain.ErrRedownloadSnapshotMismatch
		}
		fp = plan.Snapshot.FilesFingerprint
	case domain.CategorySerial:
		var plan domain.SeriesRenamePlan
		if err := json.Unmarshal([]byte(trimmed), &plan); err != nil {
			return domain.ErrRedownloadSnapshotMismatch
		}
		fp = plan.Snapshot.FilesFingerprint
	case domain.CategoryAnime:
		var plan domain.AnimeEnrichmentPlan
		if err := json.Unmarshal([]byte(trimmed), &plan); err != nil {
			return domain.ErrRedownloadSnapshotMismatch
		}
		fp = plan.Snapshot.FilesFingerprint
	default:
		return domain.ErrRedownloadSnapshotMismatch
	}
	if fp == "" || fp != currentFingerprint {
		return domain.ErrRedownloadSnapshotMismatch
	}
	return nil
}

func buildRedownloadBadge(eval *domain.RedownloadEvaluation) domain.RedownloadBadge {
	badge := domain.RedownloadBadge{
		Status:         eval.Status,
		BlockReason:    eval.BlockReason,
		SourceCategory: eval.Torrent.Category,
		Diff:           eval.Diff,
		ReuseCount:     eval.RemuxReuseCount,
		RebuildCount:   eval.RemuxBuildCount,
		SummaryText:    formatBadgeSummary(eval),
	}
	if eval.Candidate != nil {
		badge.HistoryKey = eval.Candidate.Key
		badge.HistoryTitle = firstNonEmpty(eval.Candidate.Title, eval.Candidate.Fact.Summary.Title)
		badge.HistorySub = formatHistorySub(eval.Candidate)
		badge.OldHash = eval.Candidate.TorrentHash
		badge.OldOrphaned = eval.Candidate.Orphaned
		badge.IsRemux = eval.Candidate.Key.ContentType == domain.CategoryAnime && eval.Candidate.Strategy == domain.StrategyRemux
	}
	return badge
}

func formatHistorySub(cand *domain.RedownloadHistoryCandidate) string {
	if sub := strings.TrimSpace(cand.Fact.Summary.Subtitle); sub != "" {
		return sub
	}
	switch cand.Key.ContentType {
	case domain.CategoryKino:
		return strings.TrimSpace(cand.Year)
	case domain.CategoryAnime:
		if cand.Season > 0 {
			return fmt.Sprintf("S%02d", cand.Season)
		}
	}
	return ""
}

func formatBadgeSummary(eval *domain.RedownloadEvaluation) string {
	if eval.Status == domain.RedownloadStatusBlocked {
		switch eval.BlockReason {
		case domain.BlockLiveOldTorrent:
			return "Прежняя загрузка всё ещё в qBittorrent"
		case domain.BlockRemuxTargetOverlap:
			return "Каталог загрузки совпадает с целевой категорией"
		case domain.BlockMovieMultipleVideos:
			return "В фильме больше одного видеофайла"
		case domain.BlockMissingAnimeGroup:
			return "Нет ранее выбранной группы озвучки или субтитров"
		case domain.BlockPatternMismatch:
			return "Прежний паттерн не подходит к новым файлам"
		case domain.BlockAmbiguousMatch:
			return "Найдено несколько похожих записей в истории"
		case domain.BlockInsufficientSimilarity:
			return "Недостаточное сходство с записью истории"
		default:
			return firstNonEmpty(eval.BlockDetail, "Перенос остановлен предохранителем")
		}
	}
	if eval.Candidate != nil && eval.Candidate.Key.ContentType == domain.CategoryAnime && eval.Candidate.Strategy == domain.StrategyRemux {
		return fmt.Sprintf("Готово: переиспользовать %d, собрать %d", eval.RemuxReuseCount, eval.RemuxBuildCount)
	}
	if eval.Candidate != nil {
		title := firstNonEmpty(eval.Candidate.Title, eval.Candidate.Fact.Summary.Title)
		if title != "" {
			return fmt.Sprintf("Похоже на перезагрузку: «%s»", title)
		}
	}
	return "Похоже на перезагрузку"
}

func toDomainTorrentInput(dl *TorrentDownload) domain.RedownloadTorrentInput {
	return domain.RedownloadTorrentInput{
		Hash:        dl.Hash,
		Name:        dl.Name,
		Category:    dl.Category,
		SavePath:    dl.SavePath,
		ContentPath: dl.ContentPath,
		Size:        dl.Size,
		NumFiles:    dl.NumFiles,
		AddedOn:     dl.AddedOn,
		State:       dl.State,
		Progress:    dl.Progress,
	}
}

func buildActiveIndex(all []TorrentDownload) map[string]*TorrentDownload {
	index := make(map[string]*TorrentDownload, len(all))
	for i := range all {
		key := normalizeHash(all[i].Hash)
		if key != "" {
			index[key] = &all[i]
		}
	}
	return index
}

func normalizeCompletedSet(raw map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(raw))
	for hash := range raw {
		if norm := normalizeHash(hash); norm != "" {
			out[norm] = struct{}{}
		}
	}
	return out
}

func normalizeHash(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func filterByCategory(all []TorrentDownload, category string) []TorrentDownload {
	cat := strings.TrimSpace(category)
	if cat == "" {
		return nil
	}
	var out []TorrentDownload
	for i := range all {
		if strings.TrimSpace(all[i].Category) == cat {
			out = append(out, all[i])
		}
	}
	return out
}

func collectSectionDownloads(
	all []TorrentDownload,
	pendingCat, enrichedCat string,
	completedSet map[string]struct{},
) []TorrentDownload {
	seen := make(map[string]struct{})
	var out []TorrentDownload
	for i := range all {
		cat := strings.TrimSpace(all[i].Category)
		if (pendingCat == "" || cat != pendingCat) && (enrichedCat == "" || cat != enrichedCat) {
			continue
		}
		norm := normalizeHash(all[i].Hash)
		if _, done := completedSet[norm]; done {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, all[i])
	}
	return out
}

func mergePendingDownload(pending, live *TorrentDownload) TorrentDownload {
	if live == nil {
		return *pending
	}
	merged := *pending
	merged.ContentPath = live.ContentPath
	merged.AutoTMM = live.AutoTMM
	merged.State = live.State
	merged.Progress = live.Progress
	merged.AddedOn = live.AddedOn
	if cat := strings.TrimSpace(live.Category); cat != "" {
		merged.Category = cat
	}
	if strings.TrimSpace(merged.SavePath) == "" {
		merged.SavePath = live.SavePath
	}
	if strings.TrimSpace(merged.Name) == "" {
		merged.Name = live.Name
	}
	if merged.Size == 0 {
		merged.Size = live.Size
	}
	if merged.NumFiles == 0 {
		merged.NumFiles = live.NumFiles
	}
	if len(merged.Tags) == 0 {
		merged.Tags = live.Tags
	}
	return merged
}

func sortTargetRedownloads(items []domain.TargetRedownloadItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].AddedOn != items[j].AddedOn {
			return items[i].AddedOn > items[j].AddedOn
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].Hash < items[j].Hash
	})
}
