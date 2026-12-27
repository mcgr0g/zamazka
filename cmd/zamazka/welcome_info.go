package main

import (
	"context"
	"strings"

	"zamazka/internal/domain"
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
		info.RedownloadScanMin = cfg.Redownload.ScanMin
		status := cfg.ExternalLookup.Status
		if status == "" {
			if cfg.ExternalLookup.Enabled {
				status = domain.ExternalLookupReady
			} else {
				status = domain.ExternalLookupDisabled
			}
		}
		info.ExternalLookupStatus = status
		switch status {
		case domain.ExternalLookupReady:
			info.ExternalLookupEnabled = true
			info.ExternalLookupProvider = cfg.ExternalLookup.Provider
			info.ExternalLookupEndpoint = environment.FormatDisplayAddress(cfg.ExternalLookup.Endpoint)
			info.ExternalLookupLanguage = cfg.ExternalLookup.Language
		case domain.ExternalLookupMisconfigured:
			info.ExternalLookupEnabled = true
			info.ExternalLookupMisconfigReason = cfg.ExternalLookup.MisconfigReason
			info.ExternalLookupProvider = cfg.ExternalLookup.Provider
			info.ExternalLookupLanguage = cfg.ExternalLookup.Language
			if strings.TrimSpace(cfg.ExternalLookup.Endpoint) != "" {
				info.ExternalLookupEndpoint = environment.FormatDisplayAddress(cfg.ExternalLookup.Endpoint)
			}
		default:
			info.ExternalLookupEnabled = false
			info.ExternalLookupStatus = domain.ExternalLookupDisabled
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
