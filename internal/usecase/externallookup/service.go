package externallookup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// Service координирует необязательный внешний подбор названия для экранов анализа и истории.
type Service struct {
	cfgState    domain.ExternalLookupConfigState
	provider    Provider
	torrents    TorrentLookupReader
	postActions PostActionLookupReader
	ext         mediaparse.MediaExtensions
	animeExtras *mediaparse.AnimeExtrasRules
	log         *slog.Logger
}

// NewService создаёт сервис внешнего подбора названий с защитным копированием правил и снимка настроек.
//
//nolint:gocritic // hugeParam: контракт конструктора принимает снимок конфигурации по значению
func NewService(
	cfgState domain.ExternalLookupConfigState,
	provider Provider,
	torrents TorrentLookupReader,
	postActions PostActionLookupReader,
	ext mediaparse.MediaExtensions,
	animeExtras *mediaparse.AnimeExtrasRules,
	log *slog.Logger,
) *Service {
	if cfgState.Status == "" {
		cfgState.Status = domain.ExternalLookupDisabled
	}
	if log == nil {
		log = slog.Default()
	}

	extCopy := mediaparse.MediaExtensions{
		Video:     cloneStringSlice(ext.Video),
		Audio:     cloneStringSlice(ext.Audio),
		Subtitles: cloneStringSlice(ext.Subtitles),
	}

	var extrasCopy *mediaparse.AnimeExtrasRules
	if animeExtras != nil {
		extrasCopy = &mediaparse.AnimeExtrasRules{
			Directories: cloneStringSlice(animeExtras.Directories),
			Markers:     cloneStringSlice(animeExtras.Markers),
		}
	}

	return &Service{
		cfgState:    cfgState,
		provider:    provider,
		torrents:    torrents,
		postActions: postActions,
		ext:         extCopy,
		animeExtras: extrasCopy,
		log:         log,
	}
}

// ConfigState возвращает безопасный снимок состояния настройки внешнего поиска без обращений к внешним системам.
func (s *Service) ConfigState() domain.ExternalLookupConfigState {
	return s.cfgState
}

// CheckHealth выполняет разовую проверку доступности настроенного внешнего источника.
func (s *Service) CheckHealth(ctx context.Context) domain.ExternalLookupHealthResult {
	if s.cfgState.Status == domain.ExternalLookupDisabled {
		return domain.ExternalLookupHealthResult{
			ConfigState: s.cfgState,
			Available:   false,
			Err:         domain.ErrExternalLookupDisabled,
		}
	}
	if s.cfgState.Status == domain.ExternalLookupMisconfigured || s.provider == nil {
		return domain.ExternalLookupHealthResult{
			ConfigState: s.cfgState,
			Available:   false,
			Err:         domain.ErrExternalLookupMisconfigured,
		}
	}

	res := s.provider.CheckHealth(ctx)
	res.ConfigState = s.cfgState
	return res
}

// LookupForAnalysis подбирает варианты названия для выбранной загрузки с экрана анализа.
func (s *Service) LookupForAnalysis(ctx context.Context, req *domain.ExternalLookupAnalysisRequest) (*domain.ExternalLookupResult, error) {
	if req == nil {
		return nil, fmt.Errorf("external lookup analysis request is required: %w", domain.ErrExternalLookupEmptyQuery)
	}
	hash := strings.TrimSpace(req.TorrentHash)
	if hash == "" {
		return nil, fmt.Errorf("torrent hash is required: %w", domain.ErrExternalLookupEmptyQuery)
	}
	source, err := resolveSource(req.Source, req.TitleField)
	if err != nil {
		return nil, err
	}

	if s.torrents == nil {
		return nil, domain.ErrAnalysisQBittorrentUnavailable
	}
	input, err := s.torrents.GetLookupInput(ctx, hash)
	if err != nil {
		return nil, err
	}

	if unavail, blocked := s.configUnavailableResult(source); blocked {
		return unavail, nil
	}

	primaryVideos := s.filterPrimaryVideos(input.FilePaths, req.ContentType)
	query := mediaparse.BuildExternalLookupQuery(source, req.TitleField, input.Name, primaryVideos)
	return s.executeSearch(ctx, source, req.ContentType, query), nil
}

// LookupForPostAction подбирает варианты названия для записи истории по неизменным исходным путям.
func (s *Service) LookupForPostAction(ctx context.Context, req *domain.ExternalLookupPostActionRequest) (*domain.ExternalLookupResult, error) {
	if req == nil || !req.Key.Valid() {
		return nil, fmt.Errorf("invalid post-action lookup key: %w", domain.ErrPostActionInvalidRequest)
	}
	source, err := resolveSource(req.Source, req.TitleField)
	if err != nil {
		return nil, err
	}

	if s.postActions == nil {
		return nil, domain.ErrPostActionInvalidRequest
	}
	input, err := s.postActions.GetLookupInput(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	if !input.Available {
		return nil, fmt.Errorf("post-action entry blocked: %w", domain.ErrPostActionInvalidRequest)
	}

	if unavail, blocked := s.configUnavailableResult(source); blocked {
		return unavail, nil
	}

	primaryVideos := s.filterPrimaryVideos(input.OriginalPaths, input.ContentType)
	query := mediaparse.BuildExternalLookupQuery(source, req.TitleField, input.RootFolder, primaryVideos)
	return s.executeSearch(ctx, source, input.ContentType, query), nil
}

func (s *Service) configUnavailableResult(source domain.ExternalLookupSource) (*domain.ExternalLookupResult, bool) {
	if s.cfgState.Status == domain.ExternalLookupDisabled {
		return &domain.ExternalLookupResult{
			Source:      source,
			ConfigState: s.cfgState,
			Err:         domain.ErrExternalLookupDisabled,
		}, true
	}
	if s.cfgState.Status == domain.ExternalLookupMisconfigured || s.provider == nil {
		return &domain.ExternalLookupResult{
			Source:      source,
			ConfigState: s.cfgState,
			Err:         domain.ErrExternalLookupMisconfigured,
		}, true
	}
	return nil, false
}

func (s *Service) filterPrimaryVideos(paths []string, contentType domain.DownloadCategory) []string {
	var extras *mediaparse.AnimeExtrasRules
	if contentType == domain.CategoryAnime {
		extras = s.animeExtras
	}
	return mediaparse.FilterPrimaryVideoPaths(paths, s.ext, extras)
}

func (s *Service) executeSearch(
	ctx context.Context,
	source domain.ExternalLookupSource,
	contentType domain.DownloadCategory,
	query string,
) *domain.ExternalLookupResult {
	trimmedQuery := strings.TrimSpace(query)
	if trimmedQuery == "" {
		return &domain.ExternalLookupResult{
			Source:      source,
			ConfigState: s.cfgState,
			Err:         domain.ErrExternalLookupEmptyQuery,
		}
	}

	provRes, err := s.provider.Search(ctx, &domain.ExternalLookupProviderRequest{
		Query:       trimmedQuery,
		ContentType: contentType,
		Language:    s.cfgState.Language,
	})

	appliedQuery := trimmedQuery
	if provRes != nil && strings.TrimSpace(provRes.AppliedQuery) != "" {
		appliedQuery = provRes.AppliedQuery
	}

	if err != nil {
		s.log.Warn("external lookup search failed",
			"provider", s.cfgState.Provider,
			"source", source,
			"content_type", contentType,
			"reason", lookupErrorReason(err),
		)
		return &domain.ExternalLookupResult{
			Source:      source,
			Query:       appliedQuery,
			ConfigState: s.cfgState,
			Err:         err,
		}
	}

	if provRes == nil {
		s.log.Warn("external lookup provider returned nil result",
			"provider", s.cfgState.Provider,
			"source", source,
			"content_type", contentType,
		)
		return &domain.ExternalLookupResult{
			Source:      source,
			Query:       appliedQuery,
			ConfigState: s.cfgState,
			Err:         domain.ErrExternalLookupBadResponse,
		}
	}

	return &domain.ExternalLookupResult{
		Source:      source,
		Query:       appliedQuery,
		Candidates:  provRes.Candidates,
		ConfigState: s.cfgState,
	}
}

func resolveSource(source domain.ExternalLookupSource, titleField string) (domain.ExternalLookupSource, error) {
	if source == "" {
		if strings.TrimSpace(titleField) != "" {
			return domain.ExternalLookupSourceTitleField, nil
		}
		return domain.ExternalLookupSourceFiles, nil
	}
	if !source.Valid() {
		return "", fmt.Errorf("invalid external lookup source %q: %w", source, domain.ErrExternalLookupEmptyQuery)
	}
	return source, nil
}

func lookupErrorReason(err error) string {
	switch {
	case errors.Is(err, domain.ErrExternalLookupBotChallenge):
		return "bot_challenge"
	case errors.Is(err, domain.ErrExternalLookupTimeout):
		return "timeout"
	case errors.Is(err, domain.ErrExternalLookupBadResponse):
		return "bad_response"
	case errors.Is(err, domain.ErrExternalLookupUnavailable):
		return "unavailable"
	case errors.Is(err, domain.ErrExternalLookupDisabled):
		return "disabled"
	case errors.Is(err, domain.ErrExternalLookupMisconfigured):
		return "misconfigured"
	case errors.Is(err, domain.ErrExternalLookupEmptyQuery):
		return "empty_query"
	default:
		return "other"
	}
}

func cloneStringSlice(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}
