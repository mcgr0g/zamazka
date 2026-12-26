package revision

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"zamazka/internal/domain"
)

// Service координирует фоновую и ручную проверку потеряшек, хранение статуса
// последней проверки и последующие операции инвентаризации и очистки.
type Service struct {
	repo        Repository
	torrents    TorrentLister
	cleanup     DiskInspectorCleaner
	guard       MutationGuard
	logger      *slog.Logger
	intervalMin int
	now         func() time.Time

	scanMu sync.Mutex

	statusMu    sync.RWMutex
	lastScan    domain.OrphanScanSummary
	hasLastScan bool
	lastError   string

	bgMu      sync.Mutex
	bgStarted bool
	bgWG      sync.WaitGroup
}

// NewService создаёт прикладной сервис ревизии потеряшек.
// Отрицательный intervalMin приводится к 0 (фоновая проверка отключена).
func NewService(
	repo Repository,
	torrents TorrentLister,
	cleanup DiskInspectorCleaner,
	guard MutationGuard,
	intervalMin int,
	logger *slog.Logger,
) *Service {
	if intervalMin < 0 {
		intervalMin = 0
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		repo:        repo,
		torrents:    torrents,
		cleanup:     cleanup,
		guard:       guard,
		logger:      logger,
		intervalMin: intervalMin,
		now:         time.Now,
	}
}

// Scan выполняет сериализованную сверку завершённых записей истории с полным
// множеством активных загрузок qBittorrent. Любая ошибка чтения из qBittorrent
// прерывает проход до обращения к хранилищу на запись.
func (s *Service) Scan(ctx context.Context) (domain.OrphanScanSummary, error) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	activeHashes, err := s.torrents.ListAllTorrentHashes(ctx)
	if err != nil {
		s.recordError(err)
		s.logger.Warn("orphan scan aborted: failed to list active torrents", "error", err)
		return domain.OrphanScanSummary{}, err
	}

	targets, err := s.repo.ListCompletedForRevision(ctx)
	if err != nil {
		s.recordError(err)
		s.logger.Warn("orphan scan aborted: failed to list completed entries", "error", err)
		return domain.OrphanScanSummary{}, err
	}

	var markOrphan []domain.HistoryKey
	var restoreActive []domain.HistoryKey
	for i := range targets {
		target := &targets[i]
		hash := strings.ToLower(strings.TrimSpace(target.TorrentHash))
		_, present := activeHashes[hash]
		switch {
		case !target.Orphaned && !present:
			markOrphan = append(markOrphan, target.Key)
		case target.Orphaned && present:
			restoreActive = append(restoreActive, target.Key)
		}
	}

	if len(markOrphan) > 0 || len(restoreActive) > 0 {
		if err := s.repo.ApplyOrphanStatusDiff(ctx, markOrphan, restoreActive); err != nil {
			s.recordError(err)
			s.logger.Warn("orphan scan failed to apply status diff", "error", err)
			return domain.OrphanScanSummary{}, err
		}
	}

	summary := domain.OrphanScanSummary{
		ScannedAt:         s.now(),
		CheckedCount:      len(targets),
		MarkedOrphanCount: len(markOrphan),
		RestoredCount:     len(restoreActive),
	}

	s.statusMu.Lock()
	s.hasLastScan = true
	s.lastScan = summary
	s.lastError = ""
	s.statusMu.Unlock()

	s.logger.Info(
		"orphan scan completed",
		"checked", summary.CheckedCount,
		"marked_orphan", summary.MarkedOrphanCount,
		"restored", summary.RestoredCount,
	)
	return summary, nil
}

// StartBackground запускает фоновый цикл проверки потеряшек с немедленным
// асинхронным первым проходом до перехода к периодическим тикам.
// При intervalMin <= 0 горутина не запускается; повторный вызов безопасен.
func (s *Service) StartBackground(ctx context.Context) {
	if s.intervalMin <= 0 {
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

		s.logger.Info("orphan scanner started", "interval_minutes", s.intervalMin)
		defer s.logger.Info("orphan scanner stopped")

		_, _ = s.Scan(ctx)

		ticker := time.NewTicker(time.Duration(s.intervalMin) * time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ctx.Err() != nil {
					return
				}
				_, _ = s.Scan(ctx)
			}
		}
	}()
}

// Wait ожидает завершения фоновой горутины проверки потеряшек.
func (s *Service) Wait() {
	s.bgWG.Wait()
}

// ScanStatus возвращает потокобезопасный снимок настроек расписания и результата последней проверки.
func (s *Service) ScanStatus() domain.OrphanScanStatus {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()

	return domain.OrphanScanStatus{
		BackgroundEnabled: s.intervalMin > 0,
		IntervalMinutes:   s.intervalMin,
		HasLastScan:       s.hasLastScan,
		LastScan:          s.lastScan,
		LastError:         s.lastError,
	}
}

func (s *Service) recordError(err error) {
	s.statusMu.Lock()
	s.lastError = err.Error()
	s.statusMu.Unlock()
}
