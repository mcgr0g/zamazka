package processinghistory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"zamazka/internal/domain"
)

// Service реализует чтение истории завершённых обогащений, подготовку
// страницы подтверждения и выполнение подтверждённых действий.
type Service struct {
	repo     Repository
	torrents TorrentOperations
	cleanup  CleanupOperations
	guard    MutationGuard
	log      *slog.Logger
}

// NewService создаёт прикладной сервис истории обогащений.
func NewService(
	repo Repository,
	torrents TorrentOperations,
	cleanup CleanupOperations,
	guard MutationGuard,
	log *slog.Logger,
) (*Service, error) {
	if repo == nil {
		return nil, fmt.Errorf("processing history service requires repository")
	}
	if torrents == nil {
		return nil, fmt.Errorf("processing history service requires torrent operations")
	}
	if cleanup == nil {
		return nil, fmt.Errorf("processing history service requires cleanup operations")
	}
	if guard == nil {
		return nil, fmt.Errorf("processing history service requires mutation guard")
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{repo: repo, torrents: torrents, cleanup: cleanup, guard: guard, log: log}, nil
}

// List возвращает завершённые обогащения указанного типа контента.
// Для аниме возвращаются записи обеих стратегий; разделение выполняет Web UI.
func (s *Service) List(ctx context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
	switch kind {
	case domain.CategorySerial, domain.CategoryKino, domain.CategoryAnime:
	default:
		return nil, fmt.Errorf("%w: unknown content type %q", domain.ErrHistoryInvalidRequest, kind)
	}
	return s.repo.ListCompleted(ctx, kind)
}

// Detail возвращает компактную сводку выбранной записи истории.
func (s *Service) Detail(ctx context.Context, key domain.HistoryKey) (domain.HistorySummary, error) {
	agg, err := s.loadCompleted(ctx, key)
	if err != nil {
		return domain.HistorySummary{}, err
	}
	return agg.Summary, nil
}

// Report формирует отдельный JSON-отчёт версии 1 по выбранной записи.
// Отчёт собирается только из опубликованного факта: без учётных данных,
// секретов подключения и содержимого сохранённого плана.
func (s *Service) Report(ctx context.Context, key domain.HistoryKey) (*domain.HistoryReport, error) {
	agg, err := s.loadCompleted(ctx, key)
	if err != nil {
		return nil, err
	}
	report := buildReport(agg)
	if err := report.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return report, nil
}

// Confirmation готовит страницу подтверждения действия: проверяет применимость
// и возвращает актуальную ревизию публикации для повторной проверки в POST.
func (s *Service) Confirmation(
	ctx context.Context,
	key domain.HistoryKey,
	action domain.HistoryAction,
) (domain.HistoryConfirmation, error) {
	if !key.Valid() {
		return domain.HistoryConfirmation{}, fmt.Errorf("%w: %s", domain.ErrHistoryInvalidRequest, key)
	}
	if !action.Valid() {
		return domain.HistoryConfirmation{}, fmt.Errorf("%w: %q", domain.ErrHistoryActionNotAllowed, action)
	}
	agg, err := s.loadCompleted(ctx, key)
	if err != nil {
		return domain.HistoryConfirmation{}, err
	}
	if err := checkActionApplicability(action, &agg.Summary); err != nil {
		return domain.HistoryConfirmation{}, err
	}
	return domain.HistoryConfirmation{
		Key:      key,
		Action:   action,
		Revision: agg.Summary.Revision,
		Summary:  agg.Summary,
	}, nil
}

// loadCompleted читает агрегат завершённого обогащения с проверкой ключа.
func (s *Service) loadCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	if !key.Valid() {
		return nil, fmt.Errorf("%w: %s", domain.ErrHistoryInvalidRequest, key)
	}
	agg, err := s.repo.GetCompleted(ctx, key)
	if err != nil {
		return nil, err
	}
	if agg == nil {
		return nil, fmt.Errorf("%w: empty entry for %s", domain.ErrHistoryNotFound, key)
	}
	if agg.Fact.Revision.Empty() {
		return nil, fmt.Errorf("%w: fact without revision for %s", domain.ErrHistoryReportCorrupted, key)
	}
	return agg, nil
}

// checkActionApplicability разрешает удаление только результатов переупаковки
// исключительно для записей аниме со стратегией переупаковки.
func checkActionApplicability(action domain.HistoryAction, summary *domain.HistorySummary) error {
	if !action.RemuxOnly() {
		return nil
	}
	if summary.Key.ContentType == domain.CategoryAnime && summary.Strategy == domain.StrategyRemux {
		return nil
	}
	return fmt.Errorf("%w: %q applies only to remux entries", domain.ErrHistoryActionNotAllowed, action)
}

// buildReport строит выгружаемый отчёт из реестра external_files (agg.Artifacts),
// дополняя и дедуплицируя сведения из опубликованного факта (agg.Fact.Files).
func buildReport(agg *domain.CompletedEnrichment) *domain.HistoryReport {
	fact := agg.Fact
	capacity := len(agg.Artifacts) + len(fact.Files)
	files := make([]domain.HistoryReportFile, 0, capacity)
	sources := make([]domain.HistoryReportSource, 0, capacity)
	seenFiles := make(map[string]struct{}, capacity)
	seenSources := make(map[string]struct{}, capacity)

	addEntry := func(kind domain.ExternalArtifactKind, path, sourcePath string, size int64) {
		if path != "" {
			if _, ok := seenFiles[path]; !ok {
				seenFiles[path] = struct{}{}
				files = append(files, domain.HistoryReportFile{
					Kind:       kind,
					Path:       path,
					SourcePath: sourcePath,
					Size:       size,
				})
			}
		}
		if sourcePath == "" {
			return
		}
		if _, ok := seenSources[sourcePath]; ok {
			return
		}
		seenSources[sourcePath] = struct{}{}
		sources = append(sources, domain.HistoryReportSource{
			Path: sourcePath,
			Role: string(kind),
		})
	}

	for i := range agg.Artifacts {
		art := &agg.Artifacts[i]
		addEntry(art.Kind, art.FilePath, art.SourcePath, art.Identity.Size)
	}
	for i := range fact.Files {
		file := &fact.Files[i]
		addEntry(file.Kind, file.Path, file.SourcePath, file.Identity.Size)
	}

	return &domain.HistoryReport{
		Version:     fact.ReportVersion,
		Key:         agg.Summary.Key,
		TorrentHash: agg.Summary.TorrentHash,
		Title:       fact.Summary.Title,
		Subtitle:    fact.Summary.Subtitle,
		Strategy:    fact.Summary.Strategy,
		CompletedAt: agg.Summary.CompletedAt,
		Category:    fact.Category,
		Tag:         fact.Tag,
		TagOutcome:  fact.TagOutcome,
		Steps:       fact.Steps,
		Renames:     fact.Renames,
		Files:       files,
		Sources:     sources,
		SourcePath:  fact.SourcePath,
		TargetPath:  fact.TargetPath,
	}
}

// logFailure пишет структурную запись об отказе без сырых ответов qBittorrent.
func (s *Service) logFailure(
	ctx context.Context,
	key domain.HistoryKey,
	action domain.HistoryAction,
	stage string,
	err error,
) {
	s.log.WarnContext(ctx, "processing history operation failed",
		"content_type", string(key.ContentType),
		"id", key.ID,
		"action", string(action),
		"stage", stage,
		"error_class", classifyHistoryError(err),
	)
}

var historyErrorClasses = []struct {
	err   error
	class string
}{
	{domain.ErrHistoryInvalidRequest, "invalid_request"},
	{domain.ErrHistoryActionNotAllowed, "action_not_allowed"},
	{domain.ErrHistoryNotFound, "not_found"},
	{domain.ErrHistoryRevisionConflict, "revision_conflict"},
	{domain.ErrHistoryReportVersionUnsupported, "report_version_unsupported"},
	{domain.ErrHistoryReportCorrupted, "report_corrupted"},
	{domain.ErrHistoryScopeConflict, "scope_conflict"},
	{domain.ErrHistoryScopeOutsideRoot, "scope_outside_root"},
	{domain.ErrHistoryTorrentOutcomeUnknown, "qbittorrent_outcome_unknown"},
	{domain.ErrHistoryTorrentUnavailable, "qbittorrent_unavailable"},
	{domain.ErrHistoryTorrentRejected, "qbittorrent_rejected"},
	{domain.ErrHistoryTorrentAbsent, "qbittorrent_absent"},
	{domain.ErrHistoryTagRemoveFailed, "tag_remove_failed"},
	{domain.ErrHistoryCleanupFailed, "cleanup_failed"},
	{domain.ErrHistoryPublishFailed, "publish_failed"},
	{context.DeadlineExceeded, "timeout"},
	{context.Canceled, "canceled"},
}

func classifyHistoryError(err error) string {
	for _, item := range historyErrorClasses {
		if errors.Is(err, item.err) {
			return item.class
		}
	}
	return "internal_error"
}
