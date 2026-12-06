package main

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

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

func TestBuildWelcomeInfoProjectsSettingsAndSanitizesAddress(t *testing.T) {
	cfg := &config.Config{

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
			Strategy:  domain.StrategyRemux,
			TargetDir: "/srv/media/custom-anime",
		},
	}

	info := buildWelcomeInfo("v1.2.3", cfg, startupConnection{Client: stubStartupClient{}}, "")

	if info.Version != "v1.2.3" {
		t.Fatalf("Version = %q, want v1.2.3", info.Version)
	}
	if info.QBittorrentAddress != "https://qbit.internal:8443/sub/qb" {
		t.Fatalf("QBittorrentAddress = %q", info.QBittorrentAddress)
	}
	if !info.QBittorrentTLSIgnore {
		t.Fatal("expected QBittorrentTLSIgnore to be true")
	}
	if info.SeriesCategories != (environment.CategoryPair{ForAnalysis: "series-pending", AfterEnrichment: "series-enriched"}) {
		t.Fatalf("SeriesCategories = %+v", info.SeriesCategories)
	}
	if info.MovieCategories != (environment.CategoryPair{ForAnalysis: "movies-pending", AfterEnrichment: "movies-enriched"}) {
		t.Fatalf("MovieCategories = %+v", info.MovieCategories)
	}
	if info.AnimeCategories != (environment.CategoryPair{ForAnalysis: "anime-pending", AfterEnrichment: ""}) {
		t.Fatalf("AnimeCategories = %+v", info.AnimeCategories)
	}
	if info.AnimeStrategy != domain.StrategyRemux || info.AnimeTargetDir != "/srv/media/custom-anime" {
		t.Fatalf("Anime settings = (%q, %q)", info.AnimeStrategy, info.AnimeTargetDir)
	}
	if info.ConnectionStatus != environment.ConnectionConnected || info.ConnectionFailure != "" {
		t.Fatalf("unexpected connection state: status=%v failure=%q", info.ConnectionStatus, info.ConnectionFailure)
	}

	serialized := fmt.Sprintf("%+v", info)
	for _, secret := range []string{"secret-user", "secret-pass", "secret-query", "secret-frag", "private-admin", "private-password"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("snapshot leaked secret %q: %s", secret, serialized)
		}
	}
}

func TestBuildWelcomeInfoConnectionStatesAndWriteFailure(t *testing.T) {
	cfg := &config.Config{
		QBittorrent: config.QBittorrentConfig{
			Address:   "http://secret-user:secret-pass@[invalid-host",
			SSLIgnore: false,
			Username:  "admin",
			Password:  "topsecret",
		},
		AnimeProcessing: config.AnimeProcessingConfig{
			Strategy:  domain.StrategyFlatRename,
			TargetDir: "./media/anime",
		},
	}

	t.Run("failed startup keeps settings and safe reason", func(t *testing.T) {
		info := buildWelcomeInfo("v0.1.0", cfg, startupConnection{
			Client:  stubStartupClient{},
			Failure: "qBittorrent authentication failed: server rejected login or did not provide a valid session cookie",
		}, "config directory is read-only")

		if info.QBittorrentAddress != environment.UnavailableAddressText {
			t.Fatalf("unsafe address must not fall back to raw string: %q", info.QBittorrentAddress)
		}
		if info.ConnectionStatus != environment.ConnectionFailed {
			t.Fatalf("ConnectionStatus = %v, want ConnectionFailed", info.ConnectionStatus)
		}
		if info.ConnectionFailure == "" {
			t.Fatal("expected ConnectionFailure reason")
		}
		if info.ConfigWriteFailure != "config directory is read-only" {
			t.Fatalf("ConfigWriteFailure = %q", info.ConfigWriteFailure)
		}
		if info.AnimeStrategy != domain.StrategyFlatRename || info.AnimeTargetDir != "./media/anime" {
			t.Fatalf("settings must remain available on failure: (%q, %q)", info.AnimeStrategy, info.AnimeTargetDir)
		}
	})

	t.Run("unknown startup status never derives connected from config or address", func(t *testing.T) {
		validCfg := *cfg
		validCfg.QBittorrent.Address = "http://127.0.0.1:8080"
		info := buildWelcomeInfo("v0.1.0", &validCfg, startupConnection{}, "")

		if info.ConnectionStatus != environment.ConnectionUnknown {
			t.Fatalf("ConnectionStatus = %v, want ConnectionUnknown", info.ConnectionStatus)
		}
		if info.ConnectionFailure != "" {
			t.Fatalf("unexpected ConnectionFailure = %q", info.ConnectionFailure)
		}
		if info.ConfigWriteFailure != "" {
			t.Fatalf("unexpected ConfigWriteFailure = %q", info.ConfigWriteFailure)
		}
	})
}

func TestEnvironmentInfoContainsNoPointersOrExternalDependencies(t *testing.T) {
	typ := reflect.TypeFor[environment.Info]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		switch field.Type.Kind() {
		case reflect.Ptr, reflect.Interface, reflect.Func, reflect.Chan, reflect.Map, reflect.Slice:
			t.Fatalf("environment.Info.%s has non-value kind %s", field.Name, field.Type.Kind())
		}
	}
}
