package main

import (
	"context"

	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/environment"
)

type qbCategoryPathsAdapter struct {
	client qbtypes.Client
}

func newQBCategoryPathsAdapter(client qbtypes.Client) *qbCategoryPathsAdapter {
	if client == nil {
		return nil
	}
	return &qbCategoryPathsAdapter{client: client}
}

func (a *qbCategoryPathsAdapter) GetCategorySavePaths(ctx context.Context) (map[string]string, error) {
	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(categories))
	for name, cat := range categories {
		out[name] = cat.SavePath
	}
	return out, nil
}

func buildWelcomeInfo(version string, cfg *config.Config, conn startupConnection, configWriteFailure string) environment.Info {
	info := environment.Info{
		Version:            version,
		ConfigWriteFailure: configWriteFailure,
	}

	if cfg != nil {
		info.QBittorrentAddress = environment.FormatDisplayAddress(cfg.QBittorrent.Address)
		info.QBittorrentTLSIgnore = cfg.QBittorrent.SSLIgnore
		info.SeriesCategories = environment.CategoryPair{
			ForAnalysis:     cfg.QBittorrent.CategorySeriesPending,
			AfterEnrichment: cfg.QBittorrent.CategorySeriesEnriched,
		}
		info.MovieCategories = environment.CategoryPair{
			ForAnalysis:     cfg.QBittorrent.CategoryMoviePending,
			AfterEnrichment: cfg.QBittorrent.CategoryMovieEnriched,
		}
		info.AnimeCategories = environment.CategoryPair{
			ForAnalysis:     cfg.QBittorrent.CategoryAnimePending,
			AfterEnrichment: cfg.QBittorrent.CategoryAnimeEnriched,
		}
		info.AnimeStrategy = cfg.AnimeProcessing.Strategy
		info.AnimeRemuxTag = cfg.AnimeProcessing.RemuxTag
		info.RedownloadStrategy = cfg.Redownload.Strategy
		info.ExternalLookupEnabled = cfg.ExternalLookup.Enabled
		if cfg.ExternalLookup.Enabled {
			info.ExternalLookupProvider = cfg.ExternalLookup.Provider
			info.ExternalLookupEndpoint = environment.FormatDisplayAddress(cfg.ExternalLookup.Endpoint)
		}
	}

	switch {
	case conn.Failure != "":
		info.ConnectionStatus = environment.ConnectionFailed
		info.ConnectionFailure = conn.Failure
	case conn.Client != nil:
		info.ConnectionStatus = environment.ConnectionConnected
	default:
		info.ConnectionStatus = environment.ConnectionUnknown
	}

	return info
}
