package applyprocessing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const (
	defaultMoveWaitTimeout  = 30 * time.Second
	defaultMovePollInterval = 200 * time.Millisecond

	logMsgApplyBlueprint = "apply processing blueprint"
	logMsgApplyCompleted = "apply processing completed"
	logMsgApplyFailed    = "apply processing failed"
)

// Service координирует проверку снимка входа, применение подтверждённых планов и шлюз обработки аниме.
type Service struct {
	torrents TorrentClient
	history  HistoryStore
	anime    AnimeProcessor
	guard    MutationGuard
	opts     Options
	log      *slog.Logger
}

// NewService создаёт прикладной сервис применения подтверждённых планов обогащения.
//
//nolint:gocritic // hugeParam: контракт конструктора сервиса принимает Options по значению
func NewService(torrents TorrentClient, history HistoryStore, anime AnimeProcessor, opts Options, log *slog.Logger) *Service {
	opts.MoviePendingCategory = strings.TrimSpace(opts.MoviePendingCategory)
	opts.MovieEnrichedCategory = strings.TrimSpace(opts.MovieEnrichedCategory)
	opts.SeriesPendingCategory = strings.TrimSpace(opts.SeriesPendingCategory)
	opts.SeriesEnrichedCategory = strings.TrimSpace(opts.SeriesEnrichedCategory)
	if opts.MoveWaitTimeout <= 0 {
		opts.MoveWaitTimeout = defaultMoveWaitTimeout
	}
	if opts.MovePollInterval <= 0 {
		opts.MovePollInterval = defaultMovePollInterval
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	return &Service{
		torrents: torrents,
		history:  history,
		anime:    anime,
		opts:     opts,
		log:      log,
	}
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

// ApplyMovie проверяет снимок входа и применяет подтверждённый план переименования фильма.
func (s *Service) ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	if req == nil {
		return domain.ApplyResult{}, fmt.Errorf("%w: movie apply request is required", domain.ErrApplyInvalidPlan)
	}

	hash := strings.TrimSpace(req.Plan.TorrentHash)
	if err := validateMoviePlan(&req.Plan); err != nil {
		s.logApplyFailed(ctx, domain.CategoryKino, hash, req.DryRun, err)
		return domain.ApplyResult{}, err
	}

	renames := make([]syncRenameItem, 0, len(req.Plan.Changes))
	for i := range req.Plan.Changes {
		renames = append(renames, syncRenameItem{
			sourcePath: strings.TrimSpace(req.Plan.Changes[i].SourcePath),
			targetPath: strings.TrimSpace(req.Plan.Changes[i].TargetPath),
		})
	}

	return s.applySync(ctx, &syncApplySpec{
		contentType:     domain.CategoryKino,
		hash:            hash,
		title:           strings.TrimSpace(req.Plan.Title),
		subtitle:        strings.TrimSpace(req.Plan.Year),
		pendingCategory: s.opts.MoviePendingCategory,
		targetCategory:  s.opts.MovieEnrichedCategory,
		dryRun:          req.DryRun,
		snapshot:        &req.Plan.Snapshot,
		renames:         renames,
		saveHistory: func(
			saveCtx context.Context,
			_, actualSavePath, resolvedTitle string,
			_ []domain.ApplyExecutedStep,
			fact *domain.EnrichmentFact,
		) (domain.HistoryKey, error) {
			return s.saveKinoHistory(saveCtx, &req.Plan, actualSavePath, resolvedTitle, fact)
		},
	})
}

// ApplySeries проверяет снимок входа и применяет подтверждённый план переименования сериала.
func (s *Service) ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	if req == nil {
		return domain.ApplyResult{}, fmt.Errorf("%w: series apply request is required", domain.ErrApplyInvalidPlan)
	}

	hash := strings.TrimSpace(req.Plan.TorrentHash)
	if err := validateSeriesPlan(&req.Plan); err != nil {
		s.logApplyFailed(ctx, domain.CategorySerial, hash, req.DryRun, err)
		return domain.ApplyResult{}, err
	}

	renames := make([]syncRenameItem, 0, len(req.Plan.Changes))
	for i := range req.Plan.Changes {
		ch := &req.Plan.Changes[i]
		epCode := ""
		if ch.EpisodeNumber > 0 {
			epCode = fmt.Sprintf("E%02d", ch.EpisodeNumber)
		}
		renames = append(renames, syncRenameItem{
			episodeCode: epCode,
			sourcePath:  strings.TrimSpace(ch.SourcePath),
			targetPath:  strings.TrimSpace(ch.TargetPath),
		})
	}

	return s.applySync(ctx, &syncApplySpec{
		contentType:     domain.CategorySerial,
		hash:            hash,
		title:           strings.TrimSpace(req.Plan.Title),
		subtitle:        strings.TrimSpace(req.Plan.SeasonCode),
		pendingCategory: s.opts.SeriesPendingCategory,
		targetCategory:  s.opts.SeriesEnrichedCategory,
		dryRun:          req.DryRun,
		snapshot:        &req.Plan.Snapshot,
		renames:         renames,
		saveHistory: func(
			saveCtx context.Context,
			_, actualSavePath, resolvedTitle string,
			_ []domain.ApplyExecutedStep,
			fact *domain.EnrichmentFact,
		) (domain.HistoryKey, error) {
			return s.saveSerialHistory(saveCtx, &req.Plan, actualSavePath, resolvedTitle, fact)
		},
	})
}

// ApplyAnime проверяет снимок входа (вне DryRun) и делегирует выполнение плана в обработчик аниме.
func (s *Service) ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	if req == nil {
		return domain.AnimeProcessResult{}, fmt.Errorf("%w: anime apply request is required", domain.ErrApplyInvalidPlan)
	}

	hash := strings.TrimSpace(req.Plan.TorrentHash)
	if hash == "" {
		err := fmt.Errorf("%w: torrent hash is required", domain.ErrApplyInvalidPlan)
		s.logApplyFailed(ctx, domain.CategoryAnime, hash, req.DryRun, err)
		return domain.AnimeProcessResult{}, err
	}

	strategy := req.Strategy
	if strategy == "" {
		strategy = req.Plan.EffectiveStrategy()
	}
	if strategy != "" && strategy != domain.StrategyFlatRename && strategy != domain.StrategyRemux {
		err := fmt.Errorf("%w: %q", domain.ErrAnimeProcInvalidStrategy, strategy)
		s.logApplyFailed(ctx, domain.CategoryAnime, hash, req.DryRun, err)
		return domain.AnimeProcessResult{}, err
	}

	if !req.DryRun {
		if _, err := s.verifyTorrentSnapshot(ctx, hash, &req.Plan.Snapshot); err != nil {
			s.logApplyFailed(ctx, domain.CategoryAnime, hash, false, err)
			return domain.AnimeProcessResult{}, err
		}
	}

	if s.anime == nil {
		err := errors.New("anime processor is required")
		s.logApplyFailed(ctx, domain.CategoryAnime, hash, req.DryRun, err)
		return domain.AnimeProcessResult{}, err
	}

	res, err := s.anime.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:     req.Plan,
		Strategy: strategy,
		DryRun:   req.DryRun,
	})
	if err != nil {
		s.logApplyFailed(ctx, domain.CategoryAnime, hash, req.DryRun, err)
		return domain.AnimeProcessResult{}, err
	}

	if req.DryRun {
		s.logAnimeBlueprint(ctx, hash, &res)
	} else {
		s.logApplyCompleted(ctx, domain.CategoryAnime, hash, len(res.Operations))
	}

	return res, nil
}

// RetryAnimeRemux проверяет целостность сохранённого плана и актуальность файлов до запуска повтора переупаковки.
// При наличии подготовленной стадии финализации запрос направляется напрямую в финализатор без проверки InputSnapshot;
// при типизированном исходе сброса выполняется штатная проверка PlanDigest и InputSnapshot перед пересборкой.
func (s *Service) RetryAnimeRemux(ctx context.Context, hash string) (domain.AnimeProcessResult, error) {
	trimmedHash := strings.TrimSpace(hash)
	if trimmedHash == "" {
		err := fmt.Errorf("%w: torrent hash is required", domain.ErrApplyInvalidPlan)
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, err)
		return domain.AnimeProcessResult{}, err
	}
	if s.history == nil {
		err := errors.New("history store is required")
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, err)
		return domain.AnimeProcessResult{}, err
	}

	staged, stageErr := s.history.GetRemuxFinalization(ctx, trimmedHash)
	if stageErr != nil {
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, stageErr)
		return domain.AnimeProcessResult{}, fmt.Errorf("check remux finalization: %w", stageErr)
	}
	if staged != nil {
		if s.anime == nil {
			procErr := errors.New("anime processor is required")
			s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, procErr)
			return domain.AnimeProcessResult{}, procErr
		}
		res, err := s.anime.RetryAnimeRemux(ctx, trimmedHash)
		if err != nil {
			s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, err)
			return domain.AnimeProcessResult{}, err
		}
		if res.State != domain.AnimeProcessStateRemuxStageReset {
			s.logApplyCompleted(ctx, domain.CategoryAnime, trimmedHash, len(res.Operations))
			return res, nil
		}
	}

	plan, err := s.loadAndVerifyRetryPlan(ctx, trimmedHash)
	if err != nil {
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, err)
		return domain.AnimeProcessResult{}, err
	}

	if _, snapErr := s.verifyTorrentSnapshot(ctx, trimmedHash, &plan.Snapshot); snapErr != nil {
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, snapErr)
		return domain.AnimeProcessResult{}, snapErr
	}

	if s.anime == nil {
		procErr := errors.New("anime processor is required")
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, procErr)
		return domain.AnimeProcessResult{}, procErr
	}

	res, err := s.anime.RetryAnimeRemux(ctx, trimmedHash)
	if err != nil {
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, err)
		return domain.AnimeProcessResult{}, err
	}
	if res.State == domain.AnimeProcessStateRemuxStageReset {
		conflictErr := fmt.Errorf("%w: remux finalization stage appeared and was reset for %s", domain.ErrHistoryRemuxStageConflict, trimmedHash)
		s.logApplyFailed(ctx, domain.CategoryAnime, trimmedHash, false, conflictErr)
		return domain.AnimeProcessResult{}, conflictErr
	}

	s.logApplyCompleted(ctx, domain.CategoryAnime, trimmedHash, len(res.Operations))
	return res, nil
}

func validateMoviePlan(plan *domain.MovieRenamePlan) error {
	if plan == nil {
		return fmt.Errorf("%w: movie rename plan is required", domain.ErrApplyInvalidPlan)
	}
	if strings.TrimSpace(plan.TorrentHash) == "" {
		return fmt.Errorf("%w: torrent hash is required", domain.ErrApplyInvalidPlan)
	}
	if len(plan.Changes) == 0 {
		return fmt.Errorf("%w: movie rename plan has no changes", domain.ErrApplyInvalidPlan)
	}
	for i := range plan.Changes {
		if strings.TrimSpace(plan.Changes[i].SourcePath) == "" || strings.TrimSpace(plan.Changes[i].TargetPath) == "" {
			return fmt.Errorf("%w: movie rename change source and target paths are required", domain.ErrApplyInvalidPlan)
		}
	}
	return nil
}

func validateSeriesPlan(plan *domain.SeriesRenamePlan) error {
	if plan == nil {
		return fmt.Errorf("%w: series rename plan is required", domain.ErrApplyInvalidPlan)
	}
	if strings.TrimSpace(plan.TorrentHash) == "" {
		return fmt.Errorf("%w: torrent hash is required", domain.ErrApplyInvalidPlan)
	}
	if len(plan.Changes) == 0 {
		return fmt.Errorf("%w: series rename plan has no changes", domain.ErrApplyInvalidPlan)
	}
	for i := range plan.Changes {
		if strings.TrimSpace(plan.Changes[i].SourcePath) == "" || strings.TrimSpace(plan.Changes[i].TargetPath) == "" {
			return fmt.Errorf("%w: series rename change source and target paths are required", domain.ErrApplyInvalidPlan)
		}
	}
	return nil
}

func (s *Service) loadAndVerifyRetryPlan(ctx context.Context, hash string) (domain.AnimeEnrichmentPlan, error) {
	if s.history == nil {
		return domain.AnimeEnrichmentPlan{}, errors.New("history store is required")
	}

	anime, err := s.history.GetAnimeByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, domain.ErrAnimeProcNoRetryPlan) {
			return domain.AnimeEnrichmentPlan{}, domain.ErrAnimeProcNoRetryPlan
		}
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("load anime retry plan: %w", err)
	}
	if anime == nil || strings.TrimSpace(anime.PlanJSON) == "" {
		return domain.AnimeEnrichmentPlan{}, domain.ErrAnimeProcNoRetryPlan
	}
	if anime.Strategy != "" && anime.Strategy != string(domain.StrategyRemux) {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: saved strategy %q is not remux", domain.ErrAnimeProcNoRetryPlan, anime.Strategy)
	}

	storedDigest := strings.TrimSpace(anime.PlanDigest)
	actualDigest := domain.ComputePlanDigest([]byte(anime.PlanJSON))
	if storedDigest == "" || actualDigest == "" || storedDigest != actualDigest {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: saved plan checksum mismatch", domain.ErrApplyPlanCorrupted)
	}

	var plan domain.AnimeEnrichmentPlan
	if unmarshalErr := json.Unmarshal([]byte(anime.PlanJSON), &plan); unmarshalErr != nil {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: decode saved plan: %w", domain.ErrApplyPlanCorrupted, unmarshalErr)
	}
	if planHash := strings.TrimSpace(plan.TorrentHash); planHash != "" && planHash != hash {
		return domain.AnimeEnrichmentPlan{}, fmt.Errorf("%w: saved plan torrent hash %q does not match %q", domain.ErrApplyPlanCorrupted, planHash, hash)
	}

	return plan, nil
}

func (s *Service) verifyTorrentSnapshot(ctx context.Context, hash string, snap *domain.InputSnapshot) (TorrentDownload, error) {
	if err := domain.ValidateInputSnapshot(snap, hash); err != nil {
		return TorrentDownload{}, err
	}
	if s.torrents == nil {
		return TorrentDownload{}, domain.ErrApplyQBittorrentUnavailable
	}

	dl, err := s.torrents.GetDownload(ctx, hash)
	if err != nil {
		return TorrentDownload{}, mapTorrentError(err)
	}

	files, err := s.torrents.GetFiles(ctx, hash)
	if err != nil {
		return TorrentDownload{}, mapTorrentError(err)
	}

	snapFiles := make([]domain.InputSnapshotFile, 0, len(files))
	for i := range files {
		snapFiles = append(snapFiles, domain.InputSnapshotFile{
			Path: files[i].Name,
			Size: files[i].Size,
		})
	}

	currentFP := domain.ComputeFilesFingerprint(snap.Version, hash, snapFiles)
	if currentFP != snap.FilesFingerprint {
		return TorrentDownload{}, fmt.Errorf("%w: torrent %s files changed since analysis", domain.ErrApplySnapshotMismatch, hash)
	}

	return dl, nil
}

func mapTorrentError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrApplyDownloadNotFound) || errors.Is(err, domain.ErrApplyQBittorrentUnavailable) {
		return err
	}
	if errors.Is(err, domain.ErrAnimeProcDownloadNotFound) {
		return fmt.Errorf("%w: %w", domain.ErrApplyDownloadNotFound, err)
	}
	return fmt.Errorf("%w: %w", domain.ErrApplyQBittorrentUnavailable, err)
}

func (s *Service) logAnimeBlueprint(ctx context.Context, hash string, res *domain.AnimeProcessResult) {
	blueprintJSON, err := json.Marshal(res)
	if err != nil {
		s.log.WarnContext(ctx, "failed to marshal anime dry run blueprint",
			"content_type", domain.CategoryAnime,
			"hash", hash,
			"error", err,
		)
		return
	}
	s.log.InfoContext(ctx, logMsgApplyBlueprint,
		"content_type", domain.CategoryAnime,
		"hash", hash,
		"dry_run", true,
		"operations_count", len(res.Operations),
		"blueprint_json", string(blueprintJSON),
	)
}

func (s *Service) logApplyCompleted(ctx context.Context, contentType domain.DownloadCategory, hash string, opsCount int) {
	s.log.InfoContext(ctx, logMsgApplyCompleted,
		"content_type", contentType,
		"hash", hash,
		"dry_run", false,
		"operations_count", opsCount,
	)
}

func (s *Service) logApplyFailed(ctx context.Context, contentType domain.DownloadCategory, hash string, dryRun bool, err error) {
	s.log.WarnContext(ctx, logMsgApplyFailed,
		"content_type", contentType,
		"hash", hash,
		"dry_run", dryRun,
		"error", err,
	)
}
