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
func (stubStartupClient) GetDownloadsByHashes(context.Context, []string) ([]qbtypes.Download, error) {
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
			ScanMin:  7,
		},
		//nolint:gosec // G101: тестовые учётные данные для проверки редактирования URL
		ExternalLookup: config.ExternalLookupConfig{
			Enabled:  true,
			Status:   domain.ExternalLookupReady,
			Provider: "openserp",
			Endpoint: "https://lookup-user:lookup-pass@search.internal:7000/api?key=lookup-query#lookup-frag",
			Language: "ru",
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
	require.Equal(t, 7, info.RedownloadScanMin)
	require.True(t, info.ExternalLookupEnabled)
	require.Equal(t, domain.ExternalLookupReady, info.ExternalLookupStatus)
	require.Equal(t, domain.ExternalLookupMisconfigNone, info.ExternalLookupMisconfigReason)
	require.Equal(t, "openserp", info.ExternalLookupProvider)
	require.Equal(t, "https://search.internal:7000/api", info.ExternalLookupEndpoint)
	require.Equal(t, "ru", info.ExternalLookupLanguage)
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
			Enabled:         false,
			Status:          domain.ExternalLookupDisabled,
			MisconfigReason: domain.ExternalLookupMisconfigInvalidEndpoint,
			Provider:        "ignored-when-disabled",
			Endpoint:        "http://ignored.internal:7000",
			Language:        "ignored-lang",
			APIKey:          "ignored-secret",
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
		require.Equal(t, domain.ExternalLookupDisabled, info.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigNone, info.ExternalLookupMisconfigReason)
		require.Empty(t, info.ExternalLookupProvider)
		require.Empty(t, info.ExternalLookupEndpoint)
		require.Empty(t, info.ExternalLookupLanguage)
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

func TestBuildWelcomeInfoExternalLookupStates(t *testing.T) {
	t.Run("ready state copies language and sanitizes endpoint", func(t *testing.T) {
		cfg := &config.Config{
			//nolint:gosec // G101: тестовые учётные данные для проверки редактирования URL
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:  true,
				Status:   domain.ExternalLookupReady,
				Provider: "openserp:google",
				Endpoint: "https://u:p@lookup.internal:9000/search?token=secret#frag",
				Language: "en",
				APIKey:   "ready-secret-key",
			},
		}

		info := buildWelcomeInfo("v1.0.0", cfg, startupConnection{}, "")

		require.True(t, info.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupReady, info.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigNone, info.ExternalLookupMisconfigReason)
		require.Equal(t, "openserp:google", info.ExternalLookupProvider)
		require.Equal(t, "https://lookup.internal:9000/search", info.ExternalLookupEndpoint)
		require.Equal(t, "en", info.ExternalLookupLanguage)

		serialized := fmt.Sprintf("%+v", info)
		for _, secret := range []string{"u:p", "token=secret", "#frag", "ready-secret-key"} {
			require.NotContains(t, serialized, secret)
		}
	})

	t.Run("misconfigured state with empty endpoint keeps reason and leaves endpoint empty", func(t *testing.T) {
		cfg := &config.Config{
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:         true,
				Status:          domain.ExternalLookupMisconfigured,
				MisconfigReason: domain.ExternalLookupMisconfigMissingEndpoint,
				Provider:        "openserp",
				Endpoint:        "   ",
				Language:        "ru",
				APIKey:          "misconfig-secret-key",
			},
		}

		info := buildWelcomeInfo("v1.0.0", cfg, startupConnection{}, "")

		require.True(t, info.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupMisconfigured, info.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigMissingEndpoint, info.ExternalLookupMisconfigReason)
		require.Equal(t, "openserp", info.ExternalLookupProvider)
		require.Empty(t, info.ExternalLookupEndpoint)
		require.Equal(t, "ru", info.ExternalLookupLanguage)
		require.NotContains(t, fmt.Sprintf("%+v", info), "misconfig-secret-key")
	})

	t.Run("misconfigured state with non-empty endpoint sanitizes address without leaking secrets", func(t *testing.T) {
		cfg := &config.Config{
			//nolint:gosec // G101: тестовые учётные данные для проверки редактирования URL
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:         true,
				Status:          domain.ExternalLookupMisconfigured,
				MisconfigReason: domain.ExternalLookupMisconfigInvalidEndpoint,
				Provider:        "openserp",
				Endpoint:        "https://bad-user:bad-pass@lookup.internal:7000/api?key=bad-query#bad-frag",
				Language:        "ru",
				APIKey:          "bad-api-key",
			},
		}

		info := buildWelcomeInfo("v1.0.0", cfg, startupConnection{}, "")

		require.True(t, info.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupMisconfigured, info.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigInvalidEndpoint, info.ExternalLookupMisconfigReason)
		require.Equal(t, "openserp", info.ExternalLookupProvider)
		require.Equal(t, "https://lookup.internal:7000/api", info.ExternalLookupEndpoint)
		require.Equal(t, "ru", info.ExternalLookupLanguage)

		serialized := fmt.Sprintf("%+v", info)
		for _, secret := range []string{"bad-user", "bad-pass", "bad-query", "bad-frag", "bad-api-key"} {
			require.NotContains(t, serialized, secret)
		}
	})

	t.Run("disabled state clears provider, endpoint, language, and reason", func(t *testing.T) {
		cfg := &config.Config{
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:         true,
				Status:          domain.ExternalLookupDisabled,
				MisconfigReason: domain.ExternalLookupMisconfigMissingProvider,
				Provider:        "openserp",
				Endpoint:        "https://lookup.internal:7000",
				Language:        "ru",
				APIKey:          "disabled-secret-key",
			},
		}

		info := buildWelcomeInfo("v1.0.0", cfg, startupConnection{}, "")

		require.False(t, info.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupDisabled, info.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigNone, info.ExternalLookupMisconfigReason)
		require.Empty(t, info.ExternalLookupProvider)
		require.Empty(t, info.ExternalLookupEndpoint)
		require.Empty(t, info.ExternalLookupLanguage)
		require.NotContains(t, fmt.Sprintf("%+v", info), "disabled-secret-key")
	})

	t.Run("legacy empty status falls back to Enabled flag", func(t *testing.T) {
		enabledCfg := &config.Config{
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:  true,
				Provider: "openserp",
				Endpoint: "http://lookup.internal:7000/api?token=legacy-secret",
				Language: "ru",
			},
		}

		enabledInfo := buildWelcomeInfo("v1.0.0", enabledCfg, startupConnection{}, "")
		require.True(t, enabledInfo.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupReady, enabledInfo.ExternalLookupStatus)
		require.Equal(t, domain.ExternalLookupMisconfigNone, enabledInfo.ExternalLookupMisconfigReason)
		require.Equal(t, "openserp", enabledInfo.ExternalLookupProvider)
		require.Equal(t, "http://lookup.internal:7000/api", enabledInfo.ExternalLookupEndpoint)
		require.Equal(t, "ru", enabledInfo.ExternalLookupLanguage)
		require.NotContains(t, fmt.Sprintf("%+v", enabledInfo), "legacy-secret")

		disabledCfg := &config.Config{
			ExternalLookup: config.ExternalLookupConfig{
				Enabled:  false,
				Provider: "openserp",
				Endpoint: "http://lookup.internal:7000/api",
				Language: "ru",
			},
		}

		disabledInfo := buildWelcomeInfo("v1.0.0", disabledCfg, startupConnection{}, "")
		require.False(t, disabledInfo.ExternalLookupEnabled)
		require.Equal(t, domain.ExternalLookupDisabled, disabledInfo.ExternalLookupStatus)
		require.Empty(t, disabledInfo.ExternalLookupProvider)
		require.Empty(t, disabledInfo.ExternalLookupEndpoint)
		require.Empty(t, disabledInfo.ExternalLookupLanguage)
	})
}

func TestEnvironmentInfoContainsNoPointersOrExternalDependencies(t *testing.T) {
	typ := reflect.TypeFor[environment.Info]()
	for i := range typ.NumField() {
		kind := typ.Field(i).Type.Kind()
		require.NotContains(t, []reflect.Kind{reflect.Ptr, reflect.Interface, reflect.Func, reflect.Chan, reflect.Map, reflect.Slice}, kind)
	}
}
