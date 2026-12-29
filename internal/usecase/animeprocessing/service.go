package animeprocessing

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zamazka/internal/domain"
)

const (
	defaultRemuxTag            = "zamazano"
	defaultMoveWaitTimeout     = 30 * time.Second
	defaultMovePollInterval    = 200 * time.Millisecond
	defaultSyncMutationTimeout = 2 * time.Minute
	defaultMaxConcurrentRemux  = 1
)

// Service координирует обработку сложных аниме-загрузок по стратегиям flat_rename и remux.
type Service struct {
	bgCtx               context.Context //nolint:containedctx // хранит жизненный контекст приложения для фоновых задач remux
	torrents            TorrentClient
	history             HistoryStore
	remuxer             RemuxRunner
	checker             RemuxArtifactChecker
	disk                DiskSpaceChecker
	capturer            ScopeCapturer
	cleaner             ScopeCleaner
	stageChecker        RemuxStageChecker
	guard               MutationGuard
	opts                Options
	log                 *slog.Logger
	moveWaitTimeout     time.Duration
	movePollInterval    time.Duration
	syncMutationTimeout time.Duration
	remuxSem            chan struct{}

	mu            sync.Mutex
	active        map[string]context.CancelFunc
	reservedPaths map[string]string
	wg            sync.WaitGroup
}

// NewService создаёт прикладной сервис обработки сложных аниме-загрузок.
//
//nolint:gocritic // hugeParam: контракт конструктора сервиса принимает Options по значению
func NewService(
	bgCtx context.Context,
	torrents TorrentClient,
	history HistoryStore,
	remuxer RemuxRunner,
	checker RemuxArtifactChecker,
	disk DiskSpaceChecker,
	opts Options,
	log *slog.Logger,
) *Service {
	if bgCtx == nil {
		bgCtx = context.Background()
	}
	opts.PendingCategory = strings.TrimSpace(opts.PendingCategory)
	opts.EnrichedCategory = strings.TrimSpace(opts.EnrichedCategory)
	opts.RemuxTag = strings.TrimSpace(opts.RemuxTag)
	if opts.DefaultStrategy == "" {
		opts.DefaultStrategy = domain.StrategyFlatRename
	}
	if opts.RemuxTag == "" {
		opts.RemuxTag = defaultRemuxTag
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	syncTimeout := opts.SyncMutationTimeout
	if syncTimeout <= 0 {
		syncTimeout = defaultSyncMutationTimeout
	}
	maxConcurrent := opts.MaxConcurrentRemux
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrentRemux
	}

	return &Service{
		bgCtx:               bgCtx,
		torrents:            torrents,
		history:             history,
		remuxer:             remuxer,
		checker:             checker,
		disk:                disk,
		opts:                opts,
		log:                 log,
		moveWaitTimeout:     defaultMoveWaitTimeout,
		movePollInterval:    defaultMovePollInterval,
		syncMutationTimeout: syncTimeout,
		remuxSem:            make(chan struct{}, maxConcurrent),
		active:              make(map[string]context.CancelFunc),
		reservedPaths:       make(map[string]string),
	}
}

func (s *Service) acquireRemuxSlot(ctx context.Context, hash string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if s.remuxSem == nil {
		return nil
	}
	select {
	case s.remuxSem <- struct{}{}:
		return nil
	default:
	}
	s.log.InfoContext(ctx, "background remux queued; waiting for active remux slot", "hash", hash)
	select {
	case s.remuxSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) releaseRemuxSlot() {
	if s.remuxSem != nil {
		<-s.remuxSem
	}
}

func (s *Service) syncMutationContext() (context.Context, context.CancelFunc) {
	base := s.bgCtx
	if base == nil {
		base = context.Background()
	}
	timeout := s.syncMutationTimeout
	if timeout <= 0 {
		timeout = defaultSyncMutationTimeout
	}
	return context.WithTimeout(base, timeout)
}

// SetScopeCapturer подключает адаптер фиксации идентичности созданных внешних файлов.
func (s *Service) SetScopeCapturer(capturer ScopeCapturer) {
	s.capturer = capturer
}

// SetScopeCleaner подключает адаптер безопасного удаления замещённых внешних артефактов.
func (s *Service) SetScopeCleaner(cleaner ScopeCleaner) {
	s.cleaner = cleaner
}

// SetRemuxStageChecker подключает проверку подготовленных артефактов переупаковки перед публикацией.
func (s *Service) SetRemuxStageChecker(checker RemuxStageChecker) {
	s.stageChecker = checker
}

// SetMutationGuard подключает координацию взаимного исключения мутаций по хешу загрузки.
func (s *Service) SetMutationGuard(guard MutationGuard) {
	s.guard = guard
}

func (s *Service) lockMutation(ctx context.Context, hash string) (func(), error) {
	if s.guard == nil {
		return func() {}, nil
	}
	return s.guard.Lock(ctx, hash)
}

func normalizeHashKey(hash string) string {
	return strings.ToLower(strings.TrimSpace(hash))
}

func (s *Service) lockMutationPair(ctx context.Context, hashA, hashB string) (func(), error) {
	if s.guard == nil {
		return func() {}, nil
	}
	a := normalizeHashKey(hashA)
	b := normalizeHashKey(hashB)
	if b == "" || a == b {
		return s.guard.Lock(ctx, a)
	}
	if a == "" {
		return s.guard.Lock(ctx, b)
	}
	if b < a {
		a, b = b, a
	}
	releaseA, err := s.guard.Lock(ctx, a)
	if err != nil {
		return nil, err
	}
	releaseB, err := s.guard.Lock(ctx, b)
	if err != nil {
		releaseA()
		return nil, err
	}
	return func() {
		releaseB()
		releaseA()
	}, nil
}

func resolveAnimeReplaceTarget(req *domain.AnimeProcessRequest) *domain.HistoryReplaceTarget {
	if req == nil {
		return nil
	}
	if req.ReplaceHistory != nil {
		return req.ReplaceHistory
	}
	return req.Plan.ReplaceHistory
}

func replaceOldHash(target *domain.HistoryReplaceTarget) string {
	if target == nil {
		return ""
	}
	return strings.TrimSpace(target.OldHash)
}

// RecoverRemuxFinalizations пытается завершить только подготовленные стадии переупаковки
// без запуска и проверки наличия mkvmerge.
func (s *Service) RecoverRemuxFinalizations(ctx context.Context) (int, error) {
	if s.history == nil {
		return 0, errors.New("history store is required")
	}
	if s.stageChecker == nil {
		return 0, errors.New("remux stage checker is required to recover staged completions")
	}
	stages, err := s.history.ListRemuxFinalizations(ctx)
	if err != nil {
		return 0, fmt.Errorf("list remux finalizations: %w", err)
	}

	completed := 0
	for i := range stages {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return completed, ctxErr
		}
		stage := &stages[i]
		if stage.TorrentHash == "" || stage.ID.Empty() {
			continue
		}
		done, lockErr := s.recoverStageWithLock(ctx, stage)
		if lockErr != nil {
			return completed, lockErr
		}
		if done {
			completed++
		}
	}
	return completed, nil
}

func (s *Service) recoverStageWithLock(ctx context.Context, stage *domain.RemuxCompletion) (bool, error) {
	release, lockErr := s.lockMutationPair(ctx, stage.TorrentHash, replaceOldHash(stage.ReplaceHistory))
	if lockErr != nil {
		return false, lockErr
	}
	defer release()

	cancel, ok := s.tryAcquireActive(stage.TorrentHash)
	if !ok {
		return false, nil
	}
	defer func() {
		cancel()
		s.releaseActive(stage.TorrentHash)
	}()
	return s.recoverSingleRemuxStage(ctx, stage), nil
}

func (s *Service) recoverSingleRemuxStage(ctx context.Context, stage *domain.RemuxCompletion) bool {
	current, err := s.history.GetRemuxFinalization(ctx, stage.TorrentHash)
	if err != nil {
		s.recordRecoveryFailure(ctx, stage.TorrentHash, fmt.Sprintf("read staged remux finalization: %v", err))
		s.log.WarnContext(ctx, "failed to re-read remux finalization under lock",
			"hash", stage.TorrentHash, "stage_id", stage.ID, "error", err)
		return false
	}
	if current == nil || current.ID != stage.ID {
		return false
	}

	outcome, reason, checkErr := s.stageChecker.CheckStagedArtifacts(ctx, current)
	if checkErr != nil || outcome != RemuxStageCheckOK {
		msg := formatRecoveryCheckReason(outcome, reason, checkErr)
		s.recordRecoveryFailure(ctx, current.TorrentHash, msg)
		s.log.WarnContext(ctx, "skipped remux finalization recovery",
			"hash", current.TorrentHash, "stage_id", current.ID, "outcome", outcome, "reason", reason, "error", checkErr)
		return false
	}
	if _, _, err := s.finalizeRemuxCompletion(ctx, current); err != nil {
		s.recordRecoveryFailure(ctx, current.TorrentHash, err.Error())
		s.log.WarnContext(ctx, "failed to recover remux finalization",
			"hash", current.TorrentHash, "stage_id", current.ID, "error", err)
		return false
	}
	return true
}

func formatRecoveryCheckReason(outcome RemuxStageCheckOutcome, reason string, checkErr error) string {
	switch {
	case reason != "" && checkErr != nil:
		return fmt.Sprintf("remux finalization check failed (%s): %s: %v", outcome, reason, checkErr)
	case reason != "":
		return fmt.Sprintf("remux finalization check failed (%s): %s", outcome, reason)
	case checkErr != nil:
		return fmt.Sprintf("remux finalization check failed: %v", checkErr)
	default:
		return fmt.Sprintf("remux finalization check failed: %s", outcome)
	}
}

func (s *Service) recordRecoveryFailure(ctx context.Context, hash, reason string) {
	statusCtx, statusCancel := context.WithTimeout(context.WithoutCancel(ctx), statusUpdateTimeout)
	defer statusCancel()
	if err := s.history.UpdateAnimeProcessingStatus(statusCtx, hash, string(domain.StatusProcessing), reason, false); err != nil {
		s.log.WarnContext(statusCtx, "failed to persist remux recovery reason", "hash", hash, "error", err)
	}
}

// Wait ожидает завершения всех активных фоновых задач переупаковки.
func (s *Service) Wait() {
	s.wg.Wait()
}

// RetryAnimeRemux запускает повторную переупаковку по сохранённому плану обогащения из истории
// или завершает/сбрасывает уже подготовленную стадию финализации без проверки mkvmerge.
func (s *Service) RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error) {
	return s.RetryAnimeRemuxWithVerifier(ctx, hash, nil)
}

// RetryAnimeRemuxWithVerifier выполняет проверку подготовленной стадии, чтение сохранённого плана
// и опциональную верификацию verifyPlan под единым захватом MutationGuard без окна TOCTOU.
// Если подготовленная стадия была сброшена (RemuxStageReset) и задан verifyPlan, пересборка
// продолжается под той же блокировкой после успешной проверки плана и снимка.
func (s *Service) RetryAnimeRemuxWithVerifier(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (domain.AnimeProcessResult, error) {
	trimmedHash := strings.TrimSpace(hash)
	if trimmedHash == "" {
		return domain.AnimeProcessResult{}, errors.New("torrent hash is required")
	}
	if s.history == nil {
		return domain.AnimeProcessResult{}, errors.New("history store is required")
	}
	if s.isActive(trimmedHash) {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
	}

	release, lockErr := s.lockMutation(ctx, trimmedHash)
	if lockErr != nil {
		return domain.AnimeProcessResult{}, lockErr
	}
	transferred := false
	defer func() {
		if !transferred && release != nil {
			release()
		}
	}()

	stagedRes, handled, upgraded, newRelease, stageErr := s.checkStagedRetryWithUpgrade(ctx, trimmedHash, verifyPlan, release)
	release = newRelease
	if handled || stageErr != nil {
		return stagedRes, stageErr
	}
	if s.isActive(trimmedHash) {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
	}
	resUpgrade, plan, planRelease, err := s.loadRetryPlanWithUpgrade(ctx, trimmedHash, upgraded, verifyPlan, release)
	release = planRelease
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}
	if resUpgrade != nil {
		return *resUpgrade, nil
	}

	dl, err := s.loadDownloadForRemux(ctx, trimmedHash)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	res, err := s.startRemux(ctx, &dl, &plan, false, release)
	if err == nil {
		transferred = true
	}
	return res, err
}

func (s *Service) loadRetryPlanWithUpgrade(
	ctx context.Context,
	hash string,
	upgraded bool,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
	release func(),
) (stagedRes *domain.AnimeProcessResult, plan domain.AnimeEnrichmentPlan, curRelease func(), err error) {
	curRelease = release
	plan, err = s.loadAndVerifyRetryPlanLocked(ctx, hash, verifyPlan)
	if err != nil {
		return nil, domain.AnimeEnrichmentPlan{}, curRelease, err
	}
	if !upgraded && s.guard != nil && replaceOldHash(plan.ReplaceHistory) != "" {
		curRelease()
		return s.upgradeRetryPlanWithPairLock(ctx, hash, replaceOldHash(plan.ReplaceHistory), verifyPlan)
	}
	return nil, plan, curRelease, nil
}

func (s *Service) upgradeRetryPlanWithPairLock(
	ctx context.Context,
	hash, oldHash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (stagedRes *domain.AnimeProcessResult, plan domain.AnimeEnrichmentPlan, release func(), err error) {
	release, err = s.lockMutationPair(ctx, hash, oldHash)
	if err != nil {
		return nil, domain.AnimeEnrichmentPlan{}, nil, err
	}
	res, handled, stErr := s.handleStagedRetryLocked(ctx, hash, verifyPlan)
	if stErr != nil {
		return nil, domain.AnimeEnrichmentPlan{}, release, stErr
	}
	if handled {
		return &res, domain.AnimeEnrichmentPlan{}, release, nil
	}
	if s.isActive(hash) {
		return nil, domain.AnimeEnrichmentPlan{}, release, domain.ErrAnimeProcAlreadyActive
	}
	plan, err = s.loadAndVerifyRetryPlanLocked(ctx, hash, verifyPlan)
	if err != nil {
		return nil, domain.AnimeEnrichmentPlan{}, release, err
	}
	return nil, plan, release, nil
}

func (s *Service) checkStagedRetryWithUpgrade(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
	release func(),
) (res domain.AnimeProcessResult, handled, upgraded bool, curRelease func(), err error) {
	curRelease = release
	staged, loadErr := s.history.GetRemuxFinalization(ctx, hash)
	if loadErr != nil {
		return domain.AnimeProcessResult{}, false, false, curRelease, fmt.Errorf("load remux finalization: %w", loadErr)
	}
	if staged == nil {
		return domain.AnimeProcessResult{}, false, false, curRelease, nil
	}
	if s.guard != nil && replaceOldHash(staged.ReplaceHistory) != "" {
		curRelease()
		var lockErr error
		curRelease, lockErr = s.lockMutationPair(ctx, hash, replaceOldHash(staged.ReplaceHistory))
		if lockErr != nil {
			return domain.AnimeProcessResult{}, false, true, nil, lockErr
		}
		stRes, stHandled, stErr := s.handleStagedRetryLocked(ctx, hash, verifyPlan)
		return stRes, stHandled, true, curRelease, stErr
	}
	retryRes, retryErr := s.retryStagedRemux(ctx, hash, staged)
	if retryErr != nil {
		return domain.AnimeProcessResult{}, false, false, curRelease, retryErr
	}
	if retryRes.State != domain.AnimeProcessStateRemuxStageReset || verifyPlan == nil {
		return retryRes, true, false, curRelease, nil
	}
	return domain.AnimeProcessResult{}, false, false, curRelease, nil
}

func (s *Service) handleStagedRetryLocked(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (domain.AnimeProcessResult, bool, error) {
	staged, err := s.history.GetRemuxFinalization(ctx, hash)
	if err != nil {
		return domain.AnimeProcessResult{}, false, fmt.Errorf("load remux finalization: %w", err)
	}
	if staged == nil {
		return domain.AnimeProcessResult{}, false, nil
	}
	res, retryErr := s.retryStagedRemux(ctx, hash, staged)
	if retryErr != nil {
		return domain.AnimeProcessResult{}, false, retryErr
	}
	if res.State != domain.AnimeProcessStateRemuxStageReset || verifyPlan == nil {
		return res, true, nil
	}
	return domain.AnimeProcessResult{}, false, nil
}

func (s *Service) loadDownloadForRemux(ctx context.Context, hash string) (TorrentDownload, error) {
	if s.torrents == nil {
		return TorrentDownload{}, domain.ErrAnimeProcQBittorrentUnavailable
	}
	dl, err := s.torrents.GetDownload(ctx, hash)
	if err != nil {
		return TorrentDownload{}, err
	}
	dl.SavePath = strings.TrimSpace(dl.SavePath)
	if dl.SavePath == "" {
		return TorrentDownload{}, domain.ErrAnimeProcSourcePathMissing
	}
	return dl, nil
}

func (s *Service) loadAndVerifyRetryPlanLocked(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (domain.AnimeEnrichmentPlan, error) {
	if verifyPlan == nil {
		if depErr := s.validateRemuxDependencies(); depErr != nil {
			return domain.AnimeEnrichmentPlan{}, depErr
		}
	}

	anime, err := s.history.GetAnimeByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, domain.ErrAnimeProcNoRetryPlan) {
			return domain.AnimeEnrichmentPlan{}, domain.ErrAnimeProcNoRetryPlan
		}
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("load anime retry plan: %w", err)
	}
	if verifyPlan != nil {
		if verifyErr := verifyPlan(ctx, anime); verifyErr != nil {
			return domain.AnimeEnrichmentPlan{}, verifyErr
		}
		if depErr := s.validateRemuxDependencies(); depErr != nil {
			return domain.AnimeEnrichmentPlan{}, depErr
		}
	}

	return decodeRetryRemuxPlan(hash, anime)
}

func decodeRetryRemuxPlan(hash string, anime *domain.Anime) (domain.AnimeEnrichmentPlan, error) {
	if anime == nil || strings.TrimSpace(anime.PlanJSON) == "" {
		return domain.AnimeEnrichmentPlan{}, domain.ErrAnimeProcNoRetryPlan
	}
	if anime.Strategy != "" && anime.Strategy != string(domain.StrategyRemux) {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: saved strategy %q is not remux", domain.ErrAnimeProcNoRetryPlan, anime.Strategy)
	}

	var plan domain.AnimeEnrichmentPlan
	if unmarshalErr := json.Unmarshal([]byte(anime.PlanJSON), &plan); unmarshalErr != nil {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: decode saved plan: %w", domain.ErrAnimeProcNoRetryPlan, unmarshalErr)
	}
	if strings.TrimSpace(plan.TorrentHash) == "" {
		plan.TorrentHash = hash
	}
	plan.SelectedStrategy = domain.StrategyRemux
	if valErr := validateProcessPlan(&plan); valErr != nil {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: invalid saved plan: %w", domain.ErrAnimeProcNoRetryPlan, valErr)
	}
	return plan, nil
}

// RecoverStaleProcessing переводит зависшие после аварийного завершения задачи remux в состояние ошибки,
// сохраняя уже собранные поэпизодные контрольные точки для последующего повтора.
func (s *Service) RecoverStaleProcessing(ctx context.Context) (int64, error) {
	if s.history == nil {
		return 0, errors.New("history store is required")
	}
	recovered, err := s.history.RecoverStaleAnimeProcessing(ctx)
	if err != nil {
		return 0, fmt.Errorf("recover stale anime processing: %w", err)
	}
	if recovered > 0 {
		s.log.WarnContext(ctx, "recovered stale anime processing tasks", "count", recovered)
	}
	return recovered, nil
}

func (s *Service) isActive(hash string) bool {
	key := normalizeHashKey(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.active[key]
	return ok
}

func (s *Service) tryAcquireActive(hash string) (context.CancelFunc, bool) {
	key := normalizeHashKey(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = make(map[string]context.CancelFunc)
	}
	if _, exists := s.active[key]; exists {
		return nil, false
	}
	_, cancel := context.WithCancel(s.bgCtx)
	s.active[key] = cancel
	return cancel, true
}

func (s *Service) releaseActive(hash string) {
	key := normalizeHashKey(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, key)
	for pathKey, owner := range s.reservedPaths {
		if owner == key {
			delete(s.reservedPaths, pathKey)
		}
	}
}

func (s *Service) reservedOwner(targetPath, excludeHash string) string {
	key := normalizeTargetPathKey(targetPath)
	if key == "" {
		return ""
	}
	excludeKey := normalizeHashKey(excludeHash)
	s.mu.Lock()
	defer s.mu.Unlock()
	owner := s.reservedPaths[key]
	if owner == "" || owner == excludeKey {
		return ""
	}
	return owner
}

func (s *Service) reservedPosterInDir(targetDir, excludeHash string) string {
	dirKey := normalizeTargetPathKey(targetDir)
	if dirKey == "" {
		return ""
	}
	excludeKey := normalizeHashKey(excludeHash)
	s.mu.Lock()
	defer s.mu.Unlock()
	for pathKey, owner := range s.reservedPaths {
		if owner == "" || owner == excludeKey {
			continue
		}
		if filepath.Dir(pathKey) == dirKey && isSeasonPosterFileName(filepath.Base(pathKey)) {
			return owner
		}
	}
	return ""
}

func (s *Service) tryAcquireRemuxJob(
	hash string,
	built *remuxBuildPlan,
) (jobCtx context.Context, cancel context.CancelFunc, posterWarning string, err error) {
	hashKey := normalizeHashKey(hash)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.active == nil {
		s.active = make(map[string]context.CancelFunc)
	}
	if s.reservedPaths == nil {
		s.reservedPaths = make(map[string]string)
	}
	if _, exists := s.active[hashKey]; exists {
		return nil, nil, "", domain.ErrAnimeProcAlreadyActive
	}

	toReserve, err := s.collectEpisodeAndExtraReservationsLocked(hashKey, built)
	if err != nil {
		return nil, nil, "", err
	}

	if built.poster != nil && !built.poster.SkipCopy {
		posterKey, warn := s.checkPosterReservationLocked(hashKey, built)
		if warn != "" {
			posterWarning = warn
		} else if posterKey != "" {
			toReserve = append(toReserve, posterKey)
		}
	}

	for _, key := range toReserve {
		if key != "" {
			s.reservedPaths[key] = hashKey
		}
	}

	jobCtx, cancel = context.WithCancel(s.bgCtx)
	s.active[hashKey] = cancel
	return jobCtx, cancel, posterWarning, nil
}

func (s *Service) collectEpisodeAndExtraReservationsLocked(hashKey string, built *remuxBuildPlan) ([]string, error) {
	toReserve := make([]string, 0, len(built.episodes)+len(built.extras)+1)
	for i := range built.episodes {
		key := normalizeTargetPathKey(built.episodes[i].TargetFilePath)
		if owner := s.reservedPaths[key]; owner != "" && owner != hashKey {
			return nil, fmt.Errorf("%w: episode path %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, built.episodes[i].TargetFilePath, owner)
		}
		toReserve = append(toReserve, key)
	}
	for i := range built.extras {
		key := normalizeTargetPathKey(built.extras[i].targetAbs)
		if owner := s.reservedPaths[key]; owner != "" && owner != hashKey {
			return nil, fmt.Errorf("%w: extra path %q is actively reserved by %s", domain.ErrAnimeProcTargetPathConflict, built.extras[i].targetAbs, owner)
		}
		toReserve = append(toReserve, key)
	}
	return toReserve, nil
}

func (s *Service) checkPosterReservationLocked(hashKey string, built *remuxBuildPlan) (posterKey, warning string) {
	posterKey = normalizeTargetPathKey(built.poster.targetAbs)
	posterDirKey := filepath.Dir(posterKey)
	posterConflict := s.reservedPaths[posterKey]
	if posterConflict == hashKey {
		posterConflict = ""
	}
	if posterConflict == "" {
		for pathKey, owner := range s.reservedPaths {
			if owner != "" && owner != hashKey && filepath.Dir(pathKey) == posterDirKey && isSeasonPosterFileName(filepath.Base(pathKey)) {
				posterConflict = owner
				break
			}
		}
	}
	if posterConflict != "" {
		built.poster.SkipCopy = true
		built.poster.ReuseReady = false
		built.poster.SharedNotice = fmt.Sprintf(
			"Постер сезона %q уже занят другой активной сборкой — копирование постера пропущено.",
			built.poster.targetAbs,
		)
		removeOpKind(&built.ops, opKindPoster)
		return "", built.poster.SharedNotice
	}
	return posterKey, ""
}

// ProcessAnime запускает обработку подтверждённого плана сложной аниме-загрузки.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) ProcessAnime(ctx context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	return s.ProcessAnimeWithVerifier(ctx, req, nil)
}

// ProcessAnimeWithVerifier запускает обработку плана сложной аниме-загрузки, выполняя опциональную
// проверку предусловий verify (например, сверку InputSnapshot) под захваченным MutationGuard до любых мутаций.
//
//nolint:gocritic // hugeParam: контракт публичного сервиса принимает структуру запроса по значению
func (s *Service) ProcessAnimeWithVerifier(
	ctx context.Context,
	req domain.AnimeProcessRequest,
	verify func(ctx context.Context) error,
) (domain.AnimeProcessResult, error) {
	if err := validateProcessPlan(&req.Plan); err != nil {
		return domain.AnimeProcessResult{}, err
	}

	strategy, err := s.resolveStrategy(req.Strategy, &req.Plan)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}

	if s.torrents == nil {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcQBittorrentUnavailable
	}

	replaceTarget := resolveAnimeReplaceTarget(&req)
	req.ReplaceHistory = replaceTarget
	req.Plan.ReplaceHistory = replaceTarget

	hash := strings.TrimSpace(req.Plan.TorrentHash)
	if req.DryRun {
		return s.dispatchAnimeProcess(ctx, hash, strategy, &req, nil)
	}

	if s.isActive(hash) {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcAlreadyActive
	}
	release, lockErr := s.lockMutationPair(ctx, hash, replaceOldHash(replaceTarget))
	if lockErr != nil {
		return domain.AnimeProcessResult{}, lockErr
	}
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()

	if stageErr := s.ensureNoPreparedRemuxStage(ctx, hash); stageErr != nil {
		return domain.AnimeProcessResult{}, stageErr
	}
	if verify != nil {
		if verifyErr := verify(ctx); verifyErr != nil {
			return domain.AnimeProcessResult{}, verifyErr
		}
	}
	res, procErr := s.dispatchAnimeProcess(ctx, hash, strategy, &req, release)
	if procErr == nil && strategy == domain.StrategyRemux {
		transferred = true
	}
	return res, procErr
}

func (s *Service) dispatchAnimeProcess(
	ctx context.Context,
	hash string,
	strategy domain.AnimeStrategy,
	req *domain.AnimeProcessRequest,
	release func(),
) (domain.AnimeProcessResult, error) {
	dl, err := s.torrents.GetDownload(ctx, hash)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}
	dl.SavePath = strings.TrimSpace(dl.SavePath)
	if dl.SavePath == "" {
		return domain.AnimeProcessResult{}, domain.ErrAnimeProcSourcePathMissing
	}

	switch strategy {
	case domain.StrategyFlatRename:
		return s.executeFlatRename(ctx, &dl, req)
	case domain.StrategyRemux:
		return s.startRemux(ctx, &dl, &req.Plan, req.DryRun, release)
	default:
		return domain.AnimeProcessResult{}, fmt.Errorf("%w: %q", domain.ErrAnimeProcInvalidStrategy, strategy)
	}
}

func (s *Service) resolveStrategy(explicit domain.AnimeStrategy, plan *domain.AnimeEnrichmentPlan) (domain.AnimeStrategy, error) {
	strategy := explicit
	if strategy == "" {
		strategy = plan.EffectiveStrategy()
	}
	if strategy == "" {
		strategy = s.opts.DefaultStrategy
	}
	if strategy != domain.StrategyFlatRename && strategy != domain.StrategyRemux {
		return "", fmt.Errorf("%w: %q", domain.ErrAnimeProcInvalidStrategy, strategy)
	}
	return strategy, nil
}

func validateProcessPlan(plan *domain.AnimeEnrichmentPlan) error {
	if plan == nil {
		return fmt.Errorf("%w: enrichment plan is required", domain.ErrApplyInvalidPlan)
	}
	if strings.TrimSpace(plan.TorrentHash) == "" {
		return fmt.Errorf("%w: torrent hash is required", domain.ErrApplyInvalidPlan)
	}
	if strings.TrimSpace(plan.Title) == "" {
		return fmt.Errorf("%w: anime title is required", domain.ErrApplyInvalidPlan)
	}
	if domain.SanitizePathComponent(plan.Title) == "" {
		return fmt.Errorf("%w: anime title is invalid", domain.ErrApplyInvalidPlan)
	}
	if strings.TrimSpace(plan.SeasonCode) == "" {
		return fmt.Errorf("%w: season code is required", domain.ErrApplyInvalidPlan)
	}
	if len(plan.Episodes) == 0 {
		return fmt.Errorf("%w: at least one episode is required", domain.ErrApplyInvalidPlan)
	}
	for i := range plan.Episodes {
		if strings.TrimSpace(plan.Episodes[i].VideoSourcePath) == "" {
			return fmt.Errorf("%w: episode %d video source path is required", domain.ErrApplyInvalidPlan, plan.Episodes[i].EpisodeNumber)
		}
	}
	return nil
}

func normalizeProcessMode(mode domain.ProcessMode) string {
	if strings.TrimSpace(string(mode)) == string(domain.ModeManual) {
		return string(domain.ModeManual)
	}
	return string(domain.ModeAuto)
}

func newUUIDv7() string {
	const (
		uuidLen     = 16
		versionBits = 0x70
		versionMask = 0x0f
		variantBits = 0x80
		variantMask = 0x3f
		timeBytes   = 6
		tsBufLen    = 8
	)

	var raw [uuidLen]byte
	_, _ = rand.Read(raw[:])

	nowMs := uint64(max(time.Now().UnixMilli(), 0))
	var tsBuf [tsBufLen]byte
	binary.BigEndian.PutUint64(tsBuf[:], nowMs)
	copy(raw[:timeBytes], tsBuf[2:])

	raw[6] = versionBits | (raw[6] & versionMask)
	raw[8] = variantBits | (raw[8] & variantMask)

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}
