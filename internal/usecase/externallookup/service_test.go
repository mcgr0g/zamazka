package externallookup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

const (
	testHash        = "abc123def456"
	testHistoryID   = "11111111-2222-3333-4444-555555555555"
	testProvider    = "searxng"
	testEndpoint    = "http://searxng:8080"
	testLanguage    = "ru-RU"
	testSecretQuery = "SecretUniqueQueryToken"
)

type fakeProvider struct {
	searchCalls int
	healthCalls int
	lastReq     *domain.ExternalLookupProviderRequest
	searchRes   *domain.ExternalLookupProviderResult
	searchErr   error
	healthRes   domain.ExternalLookupHealthResult
}

func (f *fakeProvider) Search(_ context.Context, req *domain.ExternalLookupProviderRequest) (*domain.ExternalLookupProviderResult, error) {
	f.searchCalls++
	if req != nil {
		copied := *req
		f.lastReq = &copied
	}
	return f.searchRes, f.searchErr
}

func (f *fakeProvider) CheckHealth(_ context.Context) domain.ExternalLookupHealthResult {
	f.healthCalls++
	return f.healthRes
}

type fakeTorrentReader struct {
	calls    int
	lastHash string
	input    domain.ExternalLookupTorrentInput
	err      error
}

func (f *fakeTorrentReader) GetLookupInput(_ context.Context, hash string) (domain.ExternalLookupTorrentInput, error) {
	f.calls++
	f.lastHash = hash
	return f.input, f.err
}

type fakePostActionReader struct {
	calls   int
	lastKey domain.HistoryKey
	input   domain.ExternalLookupPostActionInput
	err     error
}

func (f *fakePostActionReader) GetLookupInput(_ context.Context, key domain.HistoryKey) (domain.ExternalLookupPostActionInput, error) {
	f.calls++
	f.lastKey = key
	return f.input, f.err
}

func readyConfigState() domain.ExternalLookupConfigState {
	return domain.ExternalLookupConfigState{
		Status:          domain.ExternalLookupReady,
		Provider:        testProvider,
		DisplayEndpoint: testEndpoint,
		Language:        testLanguage,
	}
}

func defaultExtensions() mediaparse.MediaExtensions {
	return mediaparse.MediaExtensions{
		Video:     []string{".mkv", ".mp4"},
		Audio:     []string{".mka", ".flac"},
		Subtitles: []string{".ass", ".srt"},
	}
}

func TestConfigStateSnapshotAndDefensiveCopies(t *testing.T) {
	cfg := readyConfigState()
	ext := defaultExtensions()
	extras := &mediaparse.AnimeExtrasRules{
		Directories: []string{"extras"},
		Markers:     []string{"ncop"},
	}
	provider := &fakeProvider{
		searchRes: &domain.ExternalLookupProviderResult{
			Candidates: []domain.ExternalLookupCandidate{{Title: "Frieren"}},
		},
	}
	torrents := &fakeTorrentReader{
		input: domain.ExternalLookupTorrentInput{
			Name: "Frieren.S01",
			FilePaths: []string{
				"Frieren/Frieren S01E01.mkv",
				"Frieren/Extras/Frieren NCOP.mkv",
			},
		},
	}

	svc := NewService(cfg, provider, torrents, nil, ext, extras, nil)

	// Мутируем входные значения и полученный снимок после создания сервиса.
	cfg.Status = domain.ExternalLookupDisabled
	cfg.Language = "en"
	ext.Video[0] = ".txt"
	extras.Directories[0] = "main"
	extras.Markers[0] = "s01e01"

	snap := svc.ConfigState()
	if snap.Status != domain.ExternalLookupReady || snap.Language != testLanguage || snap.Provider != testProvider {
		t.Fatalf("unexpected config snapshot: %+v", snap)
	}
	snap.Status = domain.ExternalLookupMisconfigured
	if svc.ConfigState().Status != domain.ExternalLookupReady {
		t.Fatalf("config snapshot mutation leaked into service: %+v", svc.ConfigState())
	}

	res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
		TorrentHash: testHash,
		ContentType: domain.CategoryAnime,
		Source:      domain.ExternalLookupSourceFiles,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Err != nil {
		t.Fatalf("unexpected result error: %v", res.Err)
	}
	if provider.lastReq == nil || provider.lastReq.Query != "Frieren S01E01" {
		t.Fatalf("expected defensive copies to preserve filtering, got req=%+v", provider.lastReq)
	}

	disabledSvc := NewService(domain.ExternalLookupConfigState{}, nil, nil, nil, mediaparse.MediaExtensions{}, nil, nil)
	if disabledSvc.ConfigState().Status != domain.ExternalLookupDisabled {
		t.Fatalf("expected empty status to default to disabled, got %q", disabledSvc.ConfigState().Status)
	}
}

func TestCheckHealthDisabledAndMisconfigured(t *testing.T) {
	t.Run("disabled skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		cfg := domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled}
		svc := NewService(cfg, provider, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if provider.healthCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.healthCalls)
		}
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupDisabled) || res.ConfigState.Status != domain.ExternalLookupDisabled {
			t.Fatalf("unexpected health result: %+v", res)
		}
	})

	t.Run("misconfigured skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		cfg := domain.ExternalLookupConfigState{
			Status:          domain.ExternalLookupMisconfigured,
			MisconfigReason: domain.ExternalLookupMisconfigInvalidEndpoint,
		}
		svc := NewService(cfg, provider, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if provider.healthCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.healthCalls)
		}
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupMisconfigured) || res.ConfigState.MisconfigReason != domain.ExternalLookupMisconfigInvalidEndpoint {
			t.Fatalf("unexpected health result: %+v", res)
		}
	})

	t.Run("ready with nil provider returns misconfigured", func(t *testing.T) {
		svc := NewService(readyConfigState(), nil, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupMisconfigured) {
			t.Fatalf("unexpected health result: %+v", res)
		}
	})
}

func TestCheckHealthProviderOutcomes(t *testing.T) {
	t.Run("healthy overrides config state with service snapshot", func(t *testing.T) {
		provider := &fakeProvider{
			healthRes: domain.ExternalLookupHealthResult{
				ConfigState:  domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled},
				Available:    true,
				ReadyEngines: []string{"imdb", "wikidata"},
				StatusCode:   "200",
			},
		}
		svc := NewService(readyConfigState(), provider, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if provider.healthCalls != 1 {
			t.Fatalf("expected 1 provider call, got %d", provider.healthCalls)
		}
		if !res.Available || res.Degraded || res.Err != nil || res.ConfigState != readyConfigState() {
			t.Fatalf("unexpected health result: %+v", res)
		}
		if len(res.ReadyEngines) != 2 || res.StatusCode != "200" {
			t.Fatalf("unexpected engines/status: %+v", res)
		}
	})

	t.Run("degraded", func(t *testing.T) {
		provider := &fakeProvider{
			healthRes: domain.ExternalLookupHealthResult{
				Available:          true,
				Degraded:           true,
				ReadyEngines:       []string{"wikidata"},
				UnavailableEngines: []string{"imdb"},
			},
		}
		svc := NewService(readyConfigState(), provider, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if !res.Available || !res.Degraded || res.Err != nil {
			t.Fatalf("unexpected degraded health result: %+v", res)
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		provider := &fakeProvider{
			healthRes: domain.ExternalLookupHealthResult{
				Available:  false,
				StatusCode: "503",
				Err:        domain.ErrExternalLookupUnavailable,
			},
		}
		svc := NewService(readyConfigState(), provider, nil, nil, defaultExtensions(), nil, nil)

		res := svc.CheckHealth(context.Background())
		if res.Available || !errors.Is(res.Err, domain.ErrExternalLookupUnavailable) || res.StatusCode != "503" {
			t.Fatalf("unexpected unavailable health result: %+v", res)
		}
	})
}

func TestLookupForAnalysisValidationAndTorrentChecks(t *testing.T) {
	t.Run("validation errors skip torrent and provider", func(t *testing.T) {
		provider := &fakeProvider{}
		torrents := &fakeTorrentReader{}
		svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, nil)

		if _, err := svc.LookupForAnalysis(context.Background(), nil); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
			t.Fatalf("expected ErrExternalLookupEmptyQuery for nil req, got %v", err)
		}
		if _, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{TorrentHash: "   "}); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
			t.Fatalf("expected ErrExternalLookupEmptyQuery for empty hash, got %v", err)
		}
		if _, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			Source:      domain.ExternalLookupSource("invalid"),
		}); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
			t.Fatalf("expected ErrExternalLookupEmptyQuery for invalid source, got %v", err)
		}
		if torrents.calls != 0 || provider.searchCalls != 0 {
			t.Fatalf("expected zero reader/provider calls, got reader=%d provider=%d", torrents.calls, provider.searchCalls)
		}
	})

	t.Run("torrent reader errors preserve sentinel and skip provider", func(t *testing.T) {
		sentinelCases := []struct {
			name string
			err  error
		}{
			{name: "not found", err: fmt.Errorf("wrap: %w", domain.ErrAnalysisDownloadNotFound)},
			{name: "unavailable", err: domain.ErrAnalysisQBittorrentUnavailable},
			{name: "rejected", err: fmt.Errorf("http 500: %w", domain.ErrAnalysisQBittorrentRejected)},
		}
		for _, tc := range sentinelCases {
			t.Run(tc.name, func(t *testing.T) {
				provider := &fakeProvider{}
				torrents := &fakeTorrentReader{err: tc.err}
				svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, nil)

				_, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
					TorrentHash: testHash,
					ContentType: domain.CategoryKino,
				})
				if !errors.Is(err, tc.err) {
					t.Fatalf("expected error %v, got %v", tc.err, err)
				}
				if provider.searchCalls != 0 {
					t.Fatalf("expected zero provider calls, got %d", provider.searchCalls)
				}
			})
		}
	})

	t.Run("nil reader returns qbittorrent unavailable and skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		svc := NewService(readyConfigState(), provider, nil, nil, defaultExtensions(), nil, nil)

		_, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			ContentType: domain.CategoryKino,
		})
		if !errors.Is(err, domain.ErrAnalysisQBittorrentUnavailable) {
			t.Fatalf("expected ErrAnalysisQBittorrentUnavailable, got %v", err)
		}
		if provider.searchCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.searchCalls)
		}
	})

	t.Run("torrent checked before disabled status", func(t *testing.T) {
		provider := &fakeProvider{}
		torrents := &fakeTorrentReader{err: domain.ErrAnalysisDownloadNotFound}
		cfg := domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled}
		svc := NewService(cfg, provider, torrents, nil, defaultExtensions(), nil, nil)

		_, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			ContentType: domain.CategoryKino,
		})
		if !errors.Is(err, domain.ErrAnalysisDownloadNotFound) {
			t.Fatalf("expected torrent error before disabled check, got %v", err)
		}
		if torrents.calls != 1 || provider.searchCalls != 0 {
			t.Fatalf("unexpected calls: torrents=%d provider=%d", torrents.calls, provider.searchCalls)
		}
	})
}

func TestLookupForAnalysisConfigStates(t *testing.T) {
	cases := []struct {
		name     string
		cfg      domain.ExternalLookupConfigState
		provider *fakeProvider
		wantErr  error
	}{
		{
			name:     "disabled",
			cfg:      domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled},
			provider: &fakeProvider{},
			wantErr:  domain.ErrExternalLookupDisabled,
		},
		{
			name:     "misconfigured",
			cfg:      domain.ExternalLookupConfigState{Status: domain.ExternalLookupMisconfigured, MisconfigReason: domain.ExternalLookupMisconfigMissingEndpoint},
			provider: &fakeProvider{},
			wantErr:  domain.ErrExternalLookupMisconfigured,
		},
		{
			name:     "ready with nil provider",
			cfg:      readyConfigState(),
			provider: nil,
			wantErr:  domain.ErrExternalLookupMisconfigured,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			torrents := &fakeTorrentReader{
				input: domain.ExternalLookupTorrentInput{
					Name:      "Some.Movie.2024",
					FilePaths: []string{"Some.Movie.2024.mkv"},
				},
			}
			var prov Provider
			if tc.provider != nil {
				prov = tc.provider
			}
			svc := NewService(tc.cfg, prov, torrents, nil, defaultExtensions(), nil, nil)

			res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
				TorrentHash: "  " + testHash + "  ",
				ContentType: domain.CategoryKino,
				TitleField:  "Some Movie",
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if torrents.lastHash != testHash {
				t.Fatalf("expected trimmed hash %q, got %q", testHash, torrents.lastHash)
			}
			if res.Source != domain.ExternalLookupSourceTitleField || !errors.Is(res.Err, tc.wantErr) || res.ConfigState != tc.cfg {
				t.Fatalf("unexpected result: %+v", res)
			}
			if tc.provider != nil && tc.provider.searchCalls != 0 {
				t.Fatalf("expected zero provider calls, got %d", tc.provider.searchCalls)
			}
		})
	}
}

func TestLookupForAnalysisSourcesAndFiltering(t *testing.T) {
	defaultExtras := mediaparse.DefaultAnimeExtrasRules()
	cases := []struct {
		name        string
		contentType domain.DownloadCategory
		source      domain.ExternalLookupSource
		titleField  string
		input       domain.ExternalLookupTorrentInput
		wantSource  domain.ExternalLookupSource
		wantQuery   string
	}{
		{
			name:        "movie title default source",
			contentType: domain.CategoryKino,
			titleField:  "  Extra   Special  ",
			input: domain.ExternalLookupTorrentInput{
				Name:      "Extra.Special.2020.1080p",
				FilePaths: []string{"Extra.Special.2020.mkv"},
			},
			wantSource: domain.ExternalLookupSourceTitleField,
			wantQuery:  "Extra Special",
		},
		{
			name:        "movie files does not apply anime extras filter",
			contentType: domain.CategoryKino,
			source:      domain.ExternalLookupSourceFiles,
			input: domain.ExternalLookupTorrentInput{
				Name:      "Ignored.Folder",
				FilePaths: []string{"Movie/My.Special.Film.2022.mkv", "Movie/poster.jpg", "Movie/audio.mka"},
			},
			wantSource: domain.ExternalLookupSourceFiles,
			wantQuery:  "My Special Film 2022",
		},
		{
			name:        "series default source falls back to files and ignores non-video",
			contentType: domain.CategorySerial,
			input: domain.ExternalLookupTorrentInput{
				Name: "Dark.S01.1080p",
				FilePaths: []string{
					"Dark.S01/Dark.S01E01.1080p.mkv",
					"Dark.S01/Dark.S01E02.1080p.mkv",
					"Dark.S01/Dark.S01E01.rus.ass",
					"Dark.S01/poster.png",
				},
			},
			wantSource: domain.ExternalLookupSourceFiles,
			wantQuery:  "Dark 1080p",
		},
		{
			name:        "incomplete torrent uses folder source",
			contentType: domain.CategorySerial,
			source:      domain.ExternalLookupSourceFolder,
			input: domain.ExternalLookupTorrentInput{
				Name:      "Severance_S02-Incomplete",
				FilePaths: nil,
			},
			wantSource: domain.ExternalLookupSourceFolder,
			wantQuery:  "Severance S02 Incomplete",
		},
		{
			name:        "anime files filters bonus videos and tracks",
			contentType: domain.CategoryAnime,
			source:      domain.ExternalLookupSourceFiles,
			input: domain.ExternalLookupTorrentInput{
				Name: "Anime.Pack",
				FilePaths: []string{
					"Anime.Pack/Dungeon.Meshi.01.1080p.mkv",
					"Anime.Pack/Dungeon.Meshi.02.1080p.mkv",
					"Anime.Pack/Extras/Special.Bonus.mkv",
					"Anime.Pack/Dungeon.Meshi.NCOP.mkv",
					"Anime.Pack/Rus Sound/Dungeon.Meshi.01.mka",
					"Anime.Pack/Rus Subs/Dungeon.Meshi.01.ass",
					"Anime.Pack/Fonts/font.ttf",
					"Anime.Pack/poster.jpg",
				},
			},
			wantSource: domain.ExternalLookupSourceFiles,
			wantQuery:  "Dungeon Meshi 1080p",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := &fakeProvider{
				searchRes: &domain.ExternalLookupProviderResult{
					AppliedQuery: "applied: " + tc.wantQuery,
					Candidates: []domain.ExternalLookupCandidate{
						{Title: "Candidate One", Context: "2024 · Anime"},
					},
				},
			}
			torrents := &fakeTorrentReader{input: tc.input}
			svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), &defaultExtras, nil)

			res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
				TorrentHash: testHash,
				ContentType: tc.contentType,
				Source:      tc.source,
				TitleField:  tc.titleField,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Err != nil {
				t.Fatalf("unexpected result error: %v", res.Err)
			}
			if provider.searchCalls != 1 || provider.lastReq == nil {
				t.Fatalf("expected 1 provider call, got %d", provider.searchCalls)
			}
			if provider.lastReq.Query != tc.wantQuery || provider.lastReq.ContentType != tc.contentType || provider.lastReq.Language != testLanguage {
				t.Fatalf("unexpected provider request: %+v", provider.lastReq)
			}
			if res.Source != tc.wantSource || res.Query != "applied: "+tc.wantQuery || len(res.Candidates) != 1 {
				t.Fatalf("unexpected result: %+v", res)
			}
			if res.ConfigState != readyConfigState() {
				t.Fatalf("unexpected config state: %+v", res.ConfigState)
			}
		})
	}
}

func TestLookupForAnalysisEmptyQueryAndCandidates(t *testing.T) {
	t.Run("empty query skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		torrents := &fakeTorrentReader{
			input: domain.ExternalLookupTorrentInput{
				Name:      "",
				FilePaths: []string{"poster.jpg", "track.mka"},
			},
		}
		svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, nil)

		res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			ContentType: domain.CategoryKino,
			Source:      domain.ExternalLookupSourceFiles,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !errors.Is(res.Err, domain.ErrExternalLookupEmptyQuery) || provider.searchCalls != 0 {
			t.Fatalf("expected empty query error with zero provider calls, got res=%+v calls=%d", res, provider.searchCalls)
		}
	})

	t.Run("empty candidates and applied query fallback", func(t *testing.T) {
		provider := &fakeProvider{
			searchRes: &domain.ExternalLookupProviderResult{
				AppliedQuery: "",
				Candidates:   nil,
			},
		}
		torrents := &fakeTorrentReader{
			input: domain.ExternalLookupTorrentInput{Name: "Test Show", FilePaths: []string{"Test.Show.mkv"}},
		}
		svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, nil)

		res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			ContentType: domain.CategorySerial,
			Source:      domain.ExternalLookupSourceTitleField,
			TitleField:  "Test Show",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Err != nil || res.Query != "Test Show" || len(res.Candidates) != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestLookupForAnalysisProviderErrorsAndSafeLogging(t *testing.T) {
	t.Run("nil provider result returns bad response", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		provider := &fakeProvider{searchRes: nil, searchErr: nil}
		torrents := &fakeTorrentReader{
			input: domain.ExternalLookupTorrentInput{Name: "Test"},
		}
		svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, logger)

		res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
			TorrentHash: testHash,
			ContentType: domain.CategoryKino,
			Source:      domain.ExternalLookupSourceTitleField,
			TitleField:  testSecretQuery,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !errors.Is(res.Err, domain.ErrExternalLookupBadResponse) || res.Query != testSecretQuery {
			t.Fatalf("unexpected result: %+v", res)
		}
		if strings.Contains(logBuf.String(), testSecretQuery) {
			t.Fatalf("raw query leaked into logs: %s", logBuf.String())
		}
	})

	cases := []struct {
		name       string
		searchErr  error
		wantReason string
	}{
		{
			name:       "bot challenge",
			searchErr:  fmt.Errorf("captcha for %s: %w", testSecretQuery, domain.ErrExternalLookupBotChallenge),
			wantReason: "bot_challenge",
		},
		{
			name:       "timeout",
			searchErr:  domain.ErrExternalLookupTimeout,
			wantReason: "timeout",
		},
		{
			name:       "bad response",
			searchErr:  domain.ErrExternalLookupBadResponse,
			wantReason: "bad_response",
		},
		{
			name:       "unavailable",
			searchErr:  domain.ErrExternalLookupUnavailable,
			wantReason: "unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logBuf, nil))
			provider := &fakeProvider{
				searchRes: &domain.ExternalLookupProviderResult{AppliedQuery: "rewritten query"},
				searchErr: tc.searchErr,
			}
			torrents := &fakeTorrentReader{
				input: domain.ExternalLookupTorrentInput{Name: "Ignored"},
			}
			svc := NewService(readyConfigState(), provider, torrents, nil, defaultExtensions(), nil, logger)

			res, err := svc.LookupForAnalysis(context.Background(), &domain.ExternalLookupAnalysisRequest{
				TorrentHash: testHash,
				ContentType: domain.CategoryKino,
				Source:      domain.ExternalLookupSourceTitleField,
				TitleField:  testSecretQuery,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !errors.Is(res.Err, tc.searchErr) || res.Query != "rewritten query" || res.ConfigState != readyConfigState() {
				t.Fatalf("unexpected result: %+v", res)
			}
			logLine := logBuf.String()
			if !strings.Contains(logLine, "reason="+tc.wantReason) {
				t.Fatalf("expected reason=%s in logs, got %s", tc.wantReason, logLine)
			}
			if strings.Contains(logLine, testSecretQuery) {
				t.Fatalf("raw query leaked into logs: %s", logLine)
			}
		})
	}
}

func TestLookupForPostActionGuards(t *testing.T) {
	validKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: testHistoryID}

	t.Run("validation errors skip reader and provider", func(t *testing.T) {
		provider := &fakeProvider{}
		reader := &fakePostActionReader{}
		svc := NewService(readyConfigState(), provider, nil, reader, defaultExtensions(), nil, nil)

		if _, err := svc.LookupForPostAction(context.Background(), nil); !errors.Is(err, domain.ErrPostActionInvalidRequest) {
			t.Fatalf("expected ErrPostActionInvalidRequest for nil req, got %v", err)
		}
		if _, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
			Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: ""},
		}); !errors.Is(err, domain.ErrPostActionInvalidRequest) {
			t.Fatalf("expected ErrPostActionInvalidRequest for invalid key, got %v", err)
		}
		if _, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
			Key:    validKey,
			Source: domain.ExternalLookupSource("bogus"),
		}); !errors.Is(err, domain.ErrExternalLookupEmptyQuery) {
			t.Fatalf("expected ErrExternalLookupEmptyQuery for invalid source, got %v", err)
		}
		if reader.calls != 0 || provider.searchCalls != 0 {
			t.Fatalf("expected zero calls, got reader=%d provider=%d", reader.calls, provider.searchCalls)
		}
	})

	t.Run("blocked card skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		reader := &fakePostActionReader{
			input: domain.ExternalLookupPostActionInput{
				ContentType:   domain.CategoryAnime,
				Available:     false,
				BlockedReason: "torrent absent",
			},
		}
		svc := NewService(readyConfigState(), provider, nil, reader, defaultExtensions(), nil, nil)

		_, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
			Key: validKey,
		})
		if !errors.Is(err, domain.ErrPostActionInvalidRequest) {
			t.Fatalf("expected ErrPostActionInvalidRequest, got %v", err)
		}
		if provider.searchCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.searchCalls)
		}
	})

	t.Run("loader error skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		reader := &fakePostActionReader{err: domain.ErrHistoryNotFound}
		svc := NewService(readyConfigState(), provider, nil, reader, defaultExtensions(), nil, nil)

		_, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
			Key: validKey,
		})
		if !errors.Is(err, domain.ErrHistoryNotFound) {
			t.Fatalf("expected ErrHistoryNotFound, got %v", err)
		}
		if provider.searchCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.searchCalls)
		}
	})

	t.Run("nil reader skips provider", func(t *testing.T) {
		provider := &fakeProvider{}
		svc := NewService(readyConfigState(), provider, nil, nil, defaultExtensions(), nil, nil)

		_, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
			Key: validKey,
		})
		if !errors.Is(err, domain.ErrPostActionInvalidRequest) {
			t.Fatalf("expected ErrPostActionInvalidRequest, got %v", err)
		}
		if provider.searchCalls != 0 {
			t.Fatalf("expected zero provider calls, got %d", provider.searchCalls)
		}
	})
}

func TestLookupForPostActionConfigStates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     domain.ExternalLookupConfigState
		wantErr error
	}{
		{
			name:    "disabled",
			cfg:     domain.ExternalLookupConfigState{Status: domain.ExternalLookupDisabled},
			wantErr: domain.ErrExternalLookupDisabled,
		},
		{
			name:    "misconfigured",
			cfg:     domain.ExternalLookupConfigState{Status: domain.ExternalLookupMisconfigured, MisconfigReason: domain.ExternalLookupMisconfigMissingTimeout},
			wantErr: domain.ErrExternalLookupMisconfigured,
		},
	} {
		t.Run(tc.name+" after availability check", func(t *testing.T) {
			provider := &fakeProvider{}
			reader := &fakePostActionReader{
				input: domain.ExternalLookupPostActionInput{
					ContentType:   domain.CategorySerial,
					Available:     true,
					RootFolder:    "My.Show.S01",
					OriginalPaths: []string{"My.Show.S01/My.Show.S01E01.mkv"},
				},
			}
			svc := NewService(tc.cfg, provider, nil, reader, defaultExtensions(), nil, nil)

			res, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
				Key:    domain.HistoryKey{ContentType: domain.CategorySerial, ID: testHistoryID},
				Source: domain.ExternalLookupSourceFolder,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if reader.calls != 1 || provider.searchCalls != 0 {
				t.Fatalf("unexpected calls: reader=%d provider=%d", reader.calls, provider.searchCalls)
			}
			if !errors.Is(res.Err, tc.wantErr) || res.Source != domain.ExternalLookupSourceFolder || res.ConfigState != tc.cfg {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}

func TestLookupForPostActionRemuxAndFlatRename(t *testing.T) {
	validKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: testHistoryID}
	defaultExtras := mediaparse.DefaultAnimeExtrasRules()
	cases := []struct {
		name        string
		source      domain.ExternalLookupSource
		titleField  string
		rootFolder  string
		paths       []string
		contentType domain.DownloadCategory
		wantSource  domain.ExternalLookupSource
		wantQuery   string
	}{
		{
			name:        "remux filters tracks extras and posters",
			source:      domain.ExternalLookupSourceFiles,
			contentType: domain.CategoryAnime,
			rootFolder:  "Frieren.Beyond.Journeys.End",
			paths: []string{
				"Frieren/Frieren.S01E01.mkv",
				"Frieren/Frieren.S01E02.mkv",
				"Frieren/Rus Sound/Frieren.S01E01.mka",
				"Frieren/Rus Subs/Frieren.S01E01.ass",
				"Frieren/Extras/Frieren.Preview.mkv",
				"Frieren/Frieren.NCED.mkv",
				"Frieren/poster.jpg",
			},
			wantSource: domain.ExternalLookupSourceFiles,
			wantQuery:  "Frieren",
		},
		{
			name:        "flat_rename files filters tracks extras and posters",
			source:      domain.ExternalLookupSourceFiles,
			contentType: domain.CategoryAnime,
			rootFolder:  "Spice_and_Wolf-2024",
			paths: []string{
				"Spice_and_Wolf-2024/Spice.and.Wolf.S01E01.mkv",
				"Spice_and_Wolf-2024/Spice.and.Wolf.S01E02.mkv",
				"Spice_and_Wolf-2024/Spice.and.Wolf.S01E01.ass",
				"Spice_and_Wolf-2024/Extras/Spice.and.Wolf.Special.mkv",
				"Spice_and_Wolf-2024/poster.png",
			},
			wantSource: domain.ExternalLookupSourceFiles,
			wantQuery:  "Spice and Wolf",
		},
		{
			name:        "flat_rename folder source uses RootFolder",
			source:      domain.ExternalLookupSourceFolder,
			contentType: domain.CategoryAnime,
			rootFolder:  "Spice_and_Wolf-2024",
			paths: []string{
				"Spice_and_Wolf-2024/ep01.mkv",
				"Spice_and_Wolf-2024/ep01.ass",
				"Spice_and_Wolf-2024/poster.png",
			},
			wantSource: domain.ExternalLookupSourceFolder,
			wantQuery:  "Spice and Wolf 2024",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := &fakeProvider{
				searchRes: &domain.ExternalLookupProviderResult{
					AppliedQuery: tc.wantQuery,
					Candidates:   []domain.ExternalLookupCandidate{{Title: "Matched Title"}},
				},
			}
			reader := &fakePostActionReader{
				input: domain.ExternalLookupPostActionInput{
					ContentType:   tc.contentType,
					Available:     true,
					RootFolder:    tc.rootFolder,
					OriginalPaths: tc.paths,
				},
			}
			svc := NewService(readyConfigState(), provider, nil, reader, defaultExtensions(), &defaultExtras, nil)

			res, err := svc.LookupForPostAction(context.Background(), &domain.ExternalLookupPostActionRequest{
				Key:        validKey,
				Source:     tc.source,
				TitleField: tc.titleField,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Err != nil || res.Source != tc.wantSource || res.Query != tc.wantQuery {
				t.Fatalf("unexpected result: %+v", res)
			}
			if provider.searchCalls != 1 || provider.lastReq.Query != tc.wantQuery || provider.lastReq.ContentType != tc.contentType {
				t.Fatalf("unexpected provider request: calls=%d req=%+v", provider.searchCalls, provider.lastReq)
			}
		})
	}
}
