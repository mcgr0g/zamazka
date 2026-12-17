package main

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/config"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/environment"
)

type stubStartupClient struct{}

func (stubStartupClient) Login(context.Context) error                       { return nil }
func (stubStartupClient) Delete(context.Context, string, bool) error        { return nil }
func (stubStartupClient) SetCategory(context.Context, string, string) error { return nil }
func (stubStartupClient) RenameFile(context.Context, string, string, string) error {
	return nil
}
func (stubStartupClient) GetProperties(context.Context, string) (*qbtypes.Properties, error) {
	return nil, nil
}
func (stubStartupClient) GetDownloads(context.Context, string) ([]qbtypes.Download, error) {
	return nil, nil
}
func (stubStartupClient) GetFiles(context.Context, string) ([]qbtypes.File, error) {
	return nil, nil
}
func (stubStartupClient) GetCategories(context.Context) (map[string]qbtypes.Category, error) {
	return nil, nil
}
func (stubStartupClient) CreateTags(context.Context, []string) error         { return nil }
func (stubStartupClient) AddTags(context.Context, string, []string) error    { return nil }
func (stubStartupClient) RemoveTags(context.Context, string, []string) error { return nil }

func TestBuildWelcomeInfoProjectsSettingsAndSanitizesAddress(t *testing.T) {
	cfg := &config.Config{

		//nolint:gosec // G101: тестовые учётные данные для проверки редактирования URL
		QBittorrent: config.QBittorrentConfig{
			Address:                "https://secret-user:secret-pass@qbit.internal:8443/sub/qb?token=secret-query#secret-frag",
			SSLIgnore:              true,
			Username:               "private-admin",
			Password:               "private-password",
			CategorySeriesPending:  "series-pending",
			CategorySeriesEnriched: "series-enriched",
			CategoryMoviePending:   "movies-pending",
			CategoryMovieEnriched:  "movies-enriched",
			CategoryAnimePending:   "anime-pending",
			CategoryAnimeEnriched:  "",
		},
		AnimeProcessing: config.AnimeProcessingConfig{
			Strategy: domain.StrategyRemux,
			RemuxTag: "zamazano",
		},
		Redownload: config.RedownloadConfig{
			Strategy: domain.RedownloadAuto,
		},
		//nolint:gosec // G101: тестовые учётные данные для проверки редактирования URL
		ExternalLookup: config.ExternalLookupConfig{
			Enabled:  true,
			Provider: "openserp",
			Endpoint: "https://lookup-user:lookup-pass@search.internal:7000/api?key=lookup-query#lookup-frag",
			APIKey:   "private-lookup-api-key",
		},
	}

	info := buildWelcomeInfo("v1.2.3", cfg, startupConnection{Client: stubStartupClient{}}, "")

	require.Equal(t, "v1.2.3", info.Version)
	require.Equal(t, "https://qbit.internal:8443/sub/qb", info.QBittorrentAddress)
	require.True(t, info.QBittorrentTLSIgnore)
	require.Equal(t, environment.CategoryPair{ForAnalysis: "series-pending", AfterEnrichment: "series-enriched"}, info.SeriesCategories)
	require.Equal(t, environment.CategoryPair{ForAnalysis: "movies-pending", AfterEnrichment: "movies-enriched"}, info.MovieCategories)
	require.Equal(t, environment.CategoryPair{ForAnalysis: "anime-pending", AfterEnrichment: ""}, info.AnimeCategories)
	require.Equal(t, domain.StrategyRemux, info.AnimeStrategy)
	require.Equal(t, "zamazano", info.AnimeRemuxTag)
	require.Equal(t, domain.RedownloadAuto, info.RedownloadStrategy)
	require.True(t, info.ExternalLookupEnabled)
	require.Equal(t, "openserp", info.ExternalLookupProvider)
	require.Equal(t, "https://search.internal:7000/api", info.ExternalLookupEndpoint)
	require.Equal(t, environment.ConnectionConnected, info.ConnectionStatus)
	require.Empty(t, info.ConnectionFailure)

	serialized := fmt.Sprintf("%+v", info)
	for _, secret := range []string{
		"secret-user", "secret-pass", "secret-query", "secret-frag", "private-admin", "private-password",
		"lookup-user", "lookup-pass", "lookup-query", "lookup-frag", "private-lookup-api-key",
	} {
		require.NotContains(t, serialized, secret)
	}
}

func TestBuildWelcomeInfoConnectionStatesAndWriteFailure(t *testing.T) {
	cfg := &config.Config{
		QBittorrent: config.QBittorrentConfig{
			Address:  "http://secret-user:secret-pass@[invalid-host",
			Username: "admin",
			Password: "topsecret",
		},
		AnimeProcessing: config.AnimeProcessingConfig{
			Strategy: domain.StrategyFlatRename,
			RemuxTag: "custom-tag",
		},
		Redownload: config.RedownloadConfig{
			Strategy: domain.RedownloadManual,
		},
		ExternalLookup: config.ExternalLookupConfig{
			Enabled:  false,
			Provider: "ignored-when-disabled",
			Endpoint: "http://ignored.internal:7000",
			APIKey:   "ignored-secret",
		},
	}

	t.Run("failed startup keeps settings and safe reason", func(t *testing.T) {
		reason := "qBittorrent authentication failed: server rejected login or did not provide a valid session cookie"
		info := buildWelcomeInfo("v0.1.0", cfg, startupConnection{Client: stubStartupClient{}, Failure: reason}, "config directory is read-only")

		require.Equal(t, environment.UnavailableAddressText, info.QBittorrentAddress)
		require.Equal(t, environment.ConnectionFailed, info.ConnectionStatus)
		require.Equal(t, reason, info.ConnectionFailure)
		require.Equal(t, "config directory is read-only", info.ConfigWriteFailure)
		require.Equal(t, domain.StrategyFlatRename, info.AnimeStrategy)
		require.Equal(t, "custom-tag", info.AnimeRemuxTag)
		require.Equal(t, domain.RedownloadManual, info.RedownloadStrategy)
		require.False(t, info.ExternalLookupEnabled)
		require.Empty(t, info.ExternalLookupProvider)
		require.Empty(t, info.ExternalLookupEndpoint)
	})

	t.Run("unknown startup status never derives connected from config or address", func(t *testing.T) {
		validCfg := *cfg
		validCfg.QBittorrent.Address = "http://127.0.0.1:8080"
		info := buildWelcomeInfo("v0.1.0", &validCfg, startupConnection{}, "")

		require.Equal(t, environment.ConnectionUnknown, info.ConnectionStatus)
		require.Empty(t, info.ConnectionFailure)
		require.Empty(t, info.ConfigWriteFailure)
	})
}

func TestEnvironmentInfoContainsNoPointersOrExternalDependencies(t *testing.T) {
	typ := reflect.TypeFor[environment.Info]()
	for i := range typ.NumField() {
		kind := typ.Field(i).Type.Kind()
		require.NotContains(t, []reflect.Kind{reflect.Ptr, reflect.Interface, reflect.Func, reflect.Chan, reflect.Map, reflect.Slice}, kind)
	}
}
