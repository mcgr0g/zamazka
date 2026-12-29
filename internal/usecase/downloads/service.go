package downloads

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"zamazka/internal/domain"
)

const pendingHistoryCleanupTimeout = 5 * time.Second

// Categories задаёт имена категорий qBittorrent для необработанных и обогащённых загрузок каждого типа контента.
type Categories struct {
	SeriesPending  string
	SeriesEnriched string
	MoviePending   string
	MovieEnriched  string
	AnimePending   string
	AnimeEnriched  string
}

// Options задаёт конфигурационные параметры прикладного сервиса списков загрузок.
type Options struct {
	Categories Categories
	RemuxTag   string
}

// Torrent представляет загрузку, полученную от торрент-клиента.
type Torrent struct {
	Hash     string
	Name     string
	Category string
	SavePath string
	Size     int64
	NumFiles int
	AddedOn  int64
	State    string
	Progress float64
	Tags     []string
}

// Item представляет элемент списка необработанных загрузок для отображения и действий.
type Item struct {
	Hash                   string
	Name                   string
	Category               string
	ContentType            domain.DownloadCategory
	Size                   int64
	NumFiles               int
	AddedOn                int64
	State                  string
	Progress               float64
	AnimeStatus            domain.AnimeProcessingStatus
	ProcessingError        string
	RemuxCompletedEpisodes int
	RemuxTotalEpisodes     int
	CanAnalyze             bool
	CanRetry               bool
	CanDelete              bool
	// ExternalArtifactNames содержит имена внешних артефактов незавершённой переупаковки,
	// которые будут удалены вместе со сбойной аниме-загрузкой (пути других загрузок исключены).
	ExternalArtifactNames []string
	// SkippedSharedArtifactsCount — число артефактов, пути которых заняты другими загрузками и не будут удалены.
	SkippedSharedArtifactsCount int
}

// TorrentClient — потребительский интерфейс торрент-клиента для сервиса списков загрузок.
type TorrentClient interface {
	ListByCategory(ctx context.Context, category string) ([]Torrent, error)
	Delete(ctx context.Context, hash string, deleteFiles bool) error
}

// HistoryStore — потребительский интерфейс хранилища истории для статусов аниме и очистки попыток.
type HistoryStore interface {
	ListAnimeStatesByHashes(ctx context.Context, hashes []string) (map[string]domain.AnimeHistoryState, error)
	ListExternalArtifacts(ctx context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error)
	ListAnimeTargetPathOwners(ctx context.Context, excludeHash string) (map[string]string, error)
	DeletePendingByHash(ctx context.Context, contentType domain.DownloadCategory, hash string) error
	IsCompletedHash(ctx context.Context, hash string) (bool, error)
}

// TargetRedownloadChecker подтверждает, что незарегистрированный торрент в целевой категории
// соответствует завершённой записи истории указанного типа контента.
type TargetRedownloadChecker func(ctx context.Context, contentType domain.DownloadCategory, hash string) (bool, error)

// ScopeCleaner проверяет и удаляет зарегистрированные внешние артефакты сбойного аниме
// без строгой сверки FileIdentity, сохраняя защиту от отказов доступа, символических ссылок и выхода за корень.
type ScopeCleaner interface {
	InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error
	CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)
}

// MutationGuard сериализует мутации одной загрузки по хешу между прикладными сервисами.
type MutationGuard interface {
	Lock(ctx context.Context, hash string) (func(), error)
}

// Service реализует сценарии получения списков необработанных загрузок и их безопасного удаления.
type Service struct {
	client           TorrentClient
	history          HistoryStore
	cleaner          ScopeCleaner
	guard            MutationGuard
	targetRedownload TargetRedownloadChecker
	opts             Options
}

// SetScopeCleaner подключает безопасное удаление внешних артефактов сбойного аниме на диске.
func (s *Service) SetScopeCleaner(cleaner ScopeCleaner) {
	s.cleaner = cleaner
}

// SetMutationGuard подключает общую блокировку мутаций по хешу для защиты удаления от гонок.
func (s *Service) SetMutationGuard(guard MutationGuard) {
	s.guard = guard
}

// SetTargetRedownloadChecker подключает проверку обнаруженных перезагрузок из целевых категорий
// (второй слой защиты удаления незарегистрированных раздач вне категории ожидания).
func (s *Service) SetTargetRedownloadChecker(checker TargetRedownloadChecker) {
	s.targetRedownload = checker
}

func (s *Service) lockMutation(ctx context.Context, hash string) (func(), error) {
	if s.guard == nil {
		return func() {}, nil
	}
	return s.guard.Lock(ctx, hash)
}

// NewService создаёт прикладной сервис списков загрузок.
//
//nolint:gocritic // hugeParam: контракт публичного конструктора сервиса принимает Options по значению
func NewService(client TorrentClient, history HistoryStore, opts Options) *Service {
	opts.Categories.SeriesPending = strings.TrimSpace(opts.Categories.SeriesPending)
	opts.Categories.SeriesEnriched = strings.TrimSpace(opts.Categories.SeriesEnriched)
	opts.Categories.MoviePending = strings.TrimSpace(opts.Categories.MoviePending)
	opts.Categories.MovieEnriched = strings.TrimSpace(opts.Categories.MovieEnriched)
	opts.Categories.AnimePending = strings.TrimSpace(opts.Categories.AnimePending)
	opts.Categories.AnimeEnriched = strings.TrimSpace(opts.Categories.AnimeEnriched)
	opts.RemuxTag = strings.TrimSpace(opts.RemuxTag)

	return &Service{
		client:  client,
		history: history,
		opts:    opts,
	}
}

// List возвращает список необработанных загрузок для указанного типа контента.
func (s *Service) List(ctx context.Context, contentType domain.DownloadCategory) ([]Item, error) {
	category, err := s.categoryFor(contentType)
	if err != nil {
		return nil, err
	}
	if s.client == nil {
		return nil, ErrQBittorrentUnavailable
	}
	if category == "" {
		return nil, fmt.Errorf("%w: %s", ErrCategoryNotConfigured, contentType)
	}

	torrents, err := s.client.ListByCategory(ctx, category)
	if err != nil {
		return nil, fmt.Errorf("list downloads for %s: %w", contentType, err)
	}
	if len(torrents) == 0 {
		return []Item{}, nil
	}

	if contentType != domain.CategoryAnime {
		items := make([]Item, 0, len(torrents))
		for i := range torrents {
			t := &torrents[i]
			items = append(items, Item{
				Hash:        t.Hash,
				Name:        t.Name,
				Category:    firstNonEmptyCategory(t.Category, category),
				ContentType: contentType,
				Size:        t.Size,
				NumFiles:    t.NumFiles,
				AddedOn:     t.AddedOn,
				State:       t.State,
				Progress:    t.Progress,
				CanAnalyze:  true,
				CanDelete:   true,
			})
		}
		sortItems(items)
		return items, nil
	}

	items, err := s.buildAnimeItems(ctx, torrents, category)
	if err != nil {
		return nil, err
	}
	sortItems(items)
	return items, nil
}

// GetDeleteCandidate проверяет, что загрузка принадлежит выбранному типу и доступна для удаления.
// Если аниме находится в состоянии активной переупаковки, возвращает элемент вместе с ErrAnimeProcessingActive.
func (s *Service) GetDeleteCandidate(ctx context.Context, contentType domain.DownloadCategory, hash string) (Item, error) {
	item, _, err := s.getDeleteCandidate(ctx, contentType, hash)
	return item, err
}

func (s *Service) getDeleteCandidate(ctx context.Context, contentType domain.DownloadCategory, hash string) (Item, artifactSummary, error) {
	pendingCat, err := s.categoryFor(contentType)
	if err != nil {
		return Item{}, artifactSummary{}, err
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return Item{}, artifactSummary{}, ErrDownloadNotFound
	}

	if s.history != nil {
		completed, chkErr := s.history.IsCompletedHash(ctx, hash)
		if chkErr != nil {
			return Item{}, artifactSummary{}, fmt.Errorf("check completed history hash: %w", chkErr)
		}
		if completed {
			return Item{}, artifactSummary{}, ErrDeleteCompletedForbidden
		}
	}

	items, err := s.List(ctx, contentType)
	if err != nil {
		return Item{}, artifactSummary{}, err
	}

	for i := range items {
		item := &items[i]
		if item.Hash != hash {
			continue
		}
		if item.ContentType == domain.CategoryAnime && (item.AnimeStatus == domain.StatusProcessing || !item.CanDelete) {
			return *item, artifactSummary{}, ErrAnimeProcessingActive
		}
		var summary artifactSummary
		if item.ContentType == domain.CategoryAnime && s.cleaner != nil {
			var artErr error
			summary, artErr = s.collectAnimeRemuxArtifacts(ctx, item.Hash)
			if artErr != nil {
				return *item, artifactSummary{}, artErr
			}
			item.ExternalArtifactNames = summary.names
			item.SkippedSharedArtifactsCount = summary.skippedCount
		}
		return *item, summary, nil
	}

	return s.findTargetRedownloadCandidate(ctx, contentType, pendingCat, hash)
}

func (s *Service) findTargetRedownloadCandidate(
	ctx context.Context,
	contentType domain.DownloadCategory,
	pendingCat, hash string,
) (Item, artifactSummary, error) {
	enrichedCat := s.enrichedCategoryFor(contentType)
	if enrichedCat == "" || enrichedCat == pendingCat || s.targetRedownload == nil {
		return Item{}, artifactSummary{}, ErrDownloadNotFound
	}
	ok, err := s.targetRedownload(ctx, contentType, hash)
	if err != nil {
		return Item{}, artifactSummary{}, err
	}
	if !ok {
		return Item{}, artifactSummary{}, ErrDownloadNotFound
	}
	torrents, err := s.client.ListByCategory(ctx, enrichedCat)
	if err != nil {
		return Item{}, artifactSummary{}, fmt.Errorf("list target downloads for %s: %w", contentType, err)
	}
	for i := range torrents {
		t := &torrents[i]
		if strings.TrimSpace(t.Hash) != hash {
			continue
		}
		return Item{
			Hash:        t.Hash,
			Name:        t.Name,
			Category:    firstNonEmptyCategory(t.Category, enrichedCat),
			ContentType: contentType,
			Size:        t.Size,
			NumFiles:    t.NumFiles,
			AddedOn:     t.AddedOn,
			State:       t.State,
			Progress:    t.Progress,
			CanAnalyze:  true,
			CanDelete:   true,
		}, artifactSummary{}, nil
	}
	return Item{}, artifactSummary{}, ErrDownloadNotFound
}

// Delete подтверждённо удаляет необработанную загрузку вместе с файлами, учтёнными внешними
// артефактами сбойного аниме и незавершённой записью попытки.
func (s *Service) Delete(ctx context.Context, contentType domain.DownloadCategory, hash string) error {
	if _, err := s.categoryFor(contentType); err != nil {
		return err
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return ErrDownloadNotFound
	}

	release, err := s.lockMutation(ctx, hash)
	if err != nil {
		return err
	}
	defer release()

	item, summary, err := s.getDeleteCandidate(ctx, contentType, hash)
	if err != nil {
		return err
	}

	if err := s.inspectExternalScopes(ctx, summary.scopes); err != nil {
		return err
	}

	if err := s.cleanupExternalScopes(ctx, summary.scopes); err != nil {
		return err
	}

	if err := s.client.Delete(ctx, item.Hash, true); err != nil {
		return fmt.Errorf("delete download %s: %w", item.Hash, err)
	}

	if s.history != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pendingHistoryCleanupTimeout)
		defer cancel()
		if err := s.history.DeletePendingByHash(cleanupCtx, contentType, item.Hash); err != nil {
			return fmt.Errorf("%w: %w", ErrHistoryCleanupFailed, err)
		}
	}

	return nil
}

func (s *Service) inspectExternalScopes(ctx context.Context, scopes []domain.HistoryScope) error {
	if len(scopes) == 0 || s.cleaner == nil {
		return nil
	}
	if err := s.cleaner.InspectPathsAllowMismatch(ctx, scopes); err != nil {
		return fmt.Errorf("%w: %w", ErrExternalCleanupBlocked, err)
	}
	return nil
}

func (s *Service) cleanupExternalScopes(ctx context.Context, scopes []domain.HistoryScope) error {
	if len(scopes) == 0 || s.cleaner == nil {
		return nil
	}
	for i := range scopes {
		if _, err := s.cleaner.CleanupAllowMismatch(ctx, &scopes[i]); err != nil {
			return fmt.Errorf("%w: %w", ErrExternalCleanupFailed, err)
		}
	}
	return nil
}

func (s *Service) categoryFor(contentType domain.DownloadCategory) (string, error) {
	switch contentType {
	case domain.CategorySerial:
		return s.opts.Categories.SeriesPending, nil
	case domain.CategoryKino:
		return s.opts.Categories.MoviePending, nil
	case domain.CategoryAnime:
		return s.opts.Categories.AnimePending, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidContentType, contentType)
	}
}

func (s *Service) enrichedCategoryFor(contentType domain.DownloadCategory) string {
	switch contentType {
	case domain.CategorySerial:
		return s.opts.Categories.SeriesEnriched
	case domain.CategoryKino:
		return s.opts.Categories.MovieEnriched
	case domain.CategoryAnime:
		return s.opts.Categories.AnimeEnriched
	default:
		return ""
	}
}

func (s *Service) buildAnimeItems(ctx context.Context, torrents []Torrent, fallbackCategory string) ([]Item, error) {
	hashes := make([]string, 0, len(torrents))
	for i := range torrents {
		hashes = append(hashes, torrents[i].Hash)
	}

	var states map[string]domain.AnimeHistoryState
	if s.history != nil && len(hashes) > 0 {
		var err error
		states, err = s.history.ListAnimeStatesByHashes(ctx, hashes)
		if err != nil {
			return nil, fmt.Errorf("list anime states: %w", err)
		}
	}

	items := make([]Item, 0, len(torrents))
	for i := range torrents {
		t := &torrents[i]
		st, hasState := states[t.Hash]
		item, keep := s.buildAnimeItem(t, fallbackCategory, &st, hasState)
		if keep {
			items = append(items, item)
		}
	}

	return items, nil
}

func (s *Service) buildAnimeItem(t *Torrent, fallbackCategory string, st *domain.AnimeHistoryState, hasState bool) (Item, bool) {
	item := Item{
		Hash:        t.Hash,
		Name:        t.Name,
		Category:    firstNonEmptyCategory(t.Category, fallbackCategory),
		ContentType: domain.CategoryAnime,
		Size:        t.Size,
		NumFiles:    t.NumFiles,
		AddedOn:     t.AddedOn,
		State:       t.State,
		Progress:    t.Progress,
		CanAnalyze:  true,
		CanDelete:   true,
	}

	if hasState && st.HasPreparedFinalization {
		// Подготовленная финализация видна даже при уже установленном теге;
		// анализ и удаление необработанной загрузки запрещены до публикации или сброса.
		item.ProcessingError = strings.TrimSpace(st.ProcessingError)
		item.CanAnalyze = false
		item.CanDelete = false
		switch {
		case item.ProcessingError != "":
			item.AnimeStatus = domain.StatusFailed
			item.CanRetry = true
		case st.ProcessingStatus == domain.StatusProcessing || st.ProcessingStatus == "":
			// Фоновая финализация активна или только что подготовлена без ошибки — не показываем кнопку Retry поверх работы.
			item.AnimeStatus = domain.StatusProcessing
			item.RemuxCompletedEpisodes = st.RemuxCompletedEpisodes
			item.RemuxTotalEpisodes = st.RemuxTotalEpisodes
			item.CanRetry = false
		default:
			item.AnimeStatus = domain.StatusFailed
			item.ProcessingError = "Финализация переупаковки требует повторного запуска."
			item.CanRetry = true
		}
		return item, true
	}

	if hasState && (st.Applied || st.ProcessingStatus == domain.StatusCompleted) {
		return Item{}, false
	}

	if hasState {
		switch st.ProcessingStatus {
		case domain.StatusProcessing:
			item.AnimeStatus = domain.StatusProcessing
			item.RemuxCompletedEpisodes = st.RemuxCompletedEpisodes
			item.RemuxTotalEpisodes = st.RemuxTotalEpisodes
			item.CanAnalyze = false
			item.CanRetry = false
			item.CanDelete = false
			return item, true
		case domain.StatusFailed:
			item.AnimeStatus = domain.StatusFailed
			item.ProcessingError = st.ProcessingError
			item.CanAnalyze = true
			item.CanRetry = true
			item.CanDelete = true
			return item, true
		}
	}

	if s.hasRemuxTag(t.Tags) {
		return Item{}, false
	}

	return item, true
}

func (s *Service) hasRemuxTag(tags []string) bool {
	return domain.HasRemuxTag(tags, s.opts.RemuxTag)
}

func firstNonEmptyCategory(raw, fallback string) string {
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(fallback)
}

func sortItems(items []Item) {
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
