package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"zamazka/internal/domain"
)

const validationConfig = `[data]
dir = "./private-history"

[qbittorrent]
address = "http://private-qbit.example:8080"
username = "private-user-7391"
password = "private-password-7391"
category_series_pending = "sonarr"
category_series_enriched = "series"
category_movie_pending = "radarr"
category_movie_enriched = "movie"
category_anime_pending = "ani-raw"
category_anime_enriched = "ani-ready"
timeout = "30s"
retry_delay = "1m30s"

[web]
port = 20260

[name_parser.extensions]
video = ["mkv"]

[serial_parser]
strategies = [{name = "series", file_pattern = "%t"}]

[kino_parser]
strategies = [{name = "movie", file_pattern = "%t"}]

[anime_parser]
strategies = [{name = "anime", file_pattern = "%t"}]

[anime_processing]
strategy = "flat_rename"
remux_tag = "zamazano"

[redownload]
strategy = "manual"
`

var validationRequiredSettings = []struct {
	key   string
	line  string
	empty string
}{
	{"data.dir", `dir = "./private-history"`, `dir = ""`},
	{"qbittorrent.address", `address = "http://private-qbit.example:8080"`, `address = ""`},
	{"qbittorrent.username", `username = "private-user-7391"`, `username = ""`},
	{"qbittorrent.password", `password = "private-password-7391"`, `password = ""`},
	{"name_parser.extensions.video", `video = ["mkv"]`, `video = []`},
	{"serial_parser.strategies", `strategies = [{name = "series", file_pattern = "%t"}]`, `strategies = []`},
	{"kino_parser.strategies", `strategies = [{name = "movie", file_pattern = "%t"}]`, `strategies = []`},
	{"anime_parser.strategies", `strategies = [{name = "anime", file_pattern = "%t"}]`, `strategies = []`},
	{"qbittorrent.timeout", `timeout = "30s"`, `timeout = ""`},
	{"qbittorrent.retry_delay", `retry_delay = "1m30s"`, `retry_delay = ""`},
	{"anime_processing.strategy", `strategy = "flat_rename"`, `strategy = ""`},
	{"anime_processing.remux_tag", `remux_tag = "zamazano"`, `remux_tag = ""`},
	{"redownload.strategy", `strategy = "manual"`, `strategy = ""`},
}

func validationReplace(t *testing.T, line, replacement string) string {
	t.Helper()
	if strings.Count(validationConfig, line+"\n") != 1 {
		t.Fatal("test fixture must contain exactly one setting to replace")
	}
	if replacement != "" {
		replacement += "\n"
	}
	return strings.Replace(validationConfig, line+"\n", replacement, 1)
}

func requireValidationLoadError(t *testing.T, cfg *Config, err error, want LoadError, forbidden ...string) *LoadError {
	t.Helper()
	if cfg != nil || err == nil {
		t.Fatal("failed load must return an error and no configuration")
	}
	var got *LoadError
	if !errors.As(err, &got) {
		t.Fatal("load error must expose *LoadError through errors.As")
	}
	if got.Stage != want.Stage {
		t.Fatal("load error identifies the wrong stage")
	}
	if got.Source != want.Source {
		t.Fatal("load error identifies the wrong source")
	}
	if got.Key != want.Key {
		t.Fatal("load error identifies the wrong key")
	}
	if got.Err == nil || errors.Unwrap(got) == nil || !errors.Is(errors.Unwrap(got), got.Err) || !errors.Is(err, got.Err) {
		t.Fatal("load error must preserve its original cause through Unwrap and errors.Is")
	}
	assertValidationDiagnostics(t, err, want, forbidden...)
	return got
}

func assertValidationDiagnostics(t *testing.T, err error, want LoadError, forbidden ...string) {
	t.Helper()
	message := err.Error()
	if !strings.Contains(message, want.Source) {
		t.Fatal("safe diagnostic must identify its source")
	}
	if want.Key != "" && !strings.Contains(message, want.Key) {
		t.Fatal("safe diagnostic must identify its known key")
	}
	forbidden = append(forbidden, "private-qbit.example", "private-user-7391", "private-password-7391", "./private-history", "./private-anime")
	for _, value := range forbidden {
		if strings.Contains(message, value) {
			t.Fatal("diagnostic exposes an input value or file fragment")
		}
	}
}

func TestLoadRejectsEachMissingOrEmptyRequiredSetting(t *testing.T) {
	sourceEnvironment(t)
	for _, setting := range validationRequiredSettings {
		for _, state := range []string{"missing", "empty"} {
			t.Run(setting.key+"/"+state, func(t *testing.T) {
				dir, absent := t.TempDir(), t.TempDir()
				replacement := ""
				if state == "empty" {
					replacement = setting.empty
				}
				writeSource(t, dir, validationReplace(t, setting.line, replacement))
				cfg, err := load(dir, absent, absent)
				_ = requireValidationLoadError(t, cfg, err, LoadError{
					Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: setting.key,
				})
			})
		}
	}
}

func TestLoadDecodeErrorsIdentifyKnownKeyWithoutInput(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name        string
		key         string
		line        string
		replacement string
	}{
		{"timeout_format", "qbittorrent.timeout", `timeout = "30s"`, `timeout = "private-invalid-input-7391"`},
		{"retry_delay_format", "qbittorrent.retry_delay", `retry_delay = "1m30s"`, `retry_delay = "private-invalid-input-7391"`},
		{"timeout_type", "qbittorrent.timeout", `timeout = "30s"`, `timeout = ["private-invalid-input-7391"]`},
		{"retry_delay_type", "qbittorrent.retry_delay", `retry_delay = "1m30s"`, `retry_delay = ["private-invalid-input-7391"]`},
		{"web_port_type", "web.port", `port = 20260`, `port = ["private-invalid-input-7391"]`},
		{"anime_strategy_type", "anime_processing.strategy", `strategy = "flat_rename"`, `strategy = {private_field = "private-invalid-input-7391"}`},
		{"anime_remux_tag_type", "anime_processing.remux_tag", `remux_tag = "zamazano"`, `remux_tag = {private_field = "private-invalid-input-7391"}`},
		{"redownload_strategy_type", "redownload.strategy", `strategy = "manual"`, `strategy = {private_field = "private-invalid-input-7391"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, tc.replacement))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			}, "private-invalid-input-7391", "private_field", tc.replacement)
		})
	}
}

func TestLoadIgnoresUnknownKeysForManuallyDecodedSettings(t *testing.T) {
	sourceEnvironment(t)
	dir, absent := t.TempDir(), t.TempDir()
	fixture := validationReplace(t, `timeout = "30s"`, `timeout = "30s"`+"\n"+`"-" = "not-a-duration"`)
	const marker = "private-map-key-7391"
	fixture += "\n[\"-\".modulelevels]\n" + marker + " = [1, 2]\n"
	writeSource(t, dir, fixture)
	cfg, err := load(dir, absent, absent)
	if cfg == nil || err != nil || cfg.QBittorrent.Timeout != 30*time.Second || cfg.QBittorrent.RetryDelay != 90*time.Second || len(cfg.Logging.ModuleLevels) != 0 {
		t.Fatal("unknown TOML keys must not affect logging or durations")
	}
	fixture = strings.Replace(fixture, `port = 20260`, `port = ["not-an-integer"]`, 1)
	writeSource(t, dir, fixture)
	cfg, err = load(dir, absent, absent)
	_ = requireValidationLoadError(t, cfg, err, LoadError{Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: "web.port"}, marker)
}

func TestLoadRejectsUnknownAnimeProcessingStrategy(t *testing.T) {
	sourceEnvironment(t)
	for _, strategy := range []string{"private-unsupported-strategy-7391", "flat-rename"} {
		t.Run(strconv.Itoa(len(strategy)), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `strategy = "flat_rename"`, fmt.Sprintf("strategy = %q", strategy)))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "anime_processing.strategy",
			}, strategy)
		})
	}
}

func TestLoadAnimeProcessingStrategiesAndLegacyTargetDir(t *testing.T) {
	sourceEnvironment(t)
	for _, strategy := range []domain.AnimeStrategy{domain.StrategyFlatRename, domain.StrategyRemux} {
		for _, withLegacyTargetDir := range []bool{false, true} {
			t.Run(string(strategy)+"/legacy_target_dir="+strconv.FormatBool(withLegacyTargetDir), func(t *testing.T) {
				root, absent := t.TempDir(), t.TempDir()
				t.Chdir(root)
				dir := filepath.Join(root, "settings")
				history := filepath.Join(root, "history", "not-created")
				fixture := validationReplace(t, `strategy = "flat_rename"`, fmt.Sprintf("strategy = %q", strategy))
				fixture = strings.Replace(fixture, `dir = "./private-history"`, fmt.Sprintf("dir = %q", history), 1)
				if withLegacyTargetDir {
					fixture = strings.Replace(fixture, `remux_tag = "zamazano"`, "remux_tag = \"custom-tag\"\ntarget_dir = \"./legacy/anime\"", 1)
				}
				writeSource(t, dir, fixture)
				cfg, err := load(dir, absent, absent)
				if err != nil || cfg == nil {
					t.Fatalf("anime processing mode must load without target_dir or with legacy target_dir: %v", err)
				}
				wantTag := testDefaultRemuxTag
				if withLegacyTargetDir {
					wantTag = "custom-tag"
				}
				if cfg.AnimeProcessing.Strategy != strategy || cfg.AnimeProcessing.RemuxTag != wantTag {
					t.Fatal("anime processing settings were not preserved")
				}
				if _, err := os.Stat(history); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("loading configuration must not create history directory")
				}
			})
		}
	}
}

func TestLoadRejectsInvalidAnimeRemuxTag(t *testing.T) {
	sourceEnvironment(t)
	for _, tag := range []string{" private-tag", "private-tag ", "tag1,tag2", "   "} {
		t.Run(strconv.Itoa(len(tag)), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `remux_tag = "zamazano"`, fmt.Sprintf("remux_tag = %q", tag)))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "anime_processing.remux_tag",
			}, tag, "private-tag", "tag1", "tag2")
		})
	}
}

func TestLoadRedownloadStrategies(t *testing.T) {
	sourceEnvironment(t)
	for _, strategy := range []domain.RedownloadStrategy{domain.RedownloadManual, domain.RedownloadAuto} {
		t.Run("valid/"+string(strategy), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `strategy = "manual"`, fmt.Sprintf("strategy = %q", strategy)))
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("valid redownload strategy %q must load: %v", strategy, err)
			}
			if cfg.Redownload.Strategy != strategy {
				t.Fatalf("redownload strategy = %q, want %q", cfg.Redownload.Strategy, strategy)
			}
		})
	}
	for _, bad := range []string{"automatic", "private-redownload-7391"} {
		t.Run("invalid/"+strconv.Itoa(len(bad)), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `strategy = "manual"`, fmt.Sprintf("strategy = %q", bad)))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "redownload.strategy",
			}, bad)
		})
	}
}

func TestLoadRedownloadScanMin(t *testing.T) {
	sourceEnvironment(t)
	t.Run("omitted defaults to 5", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("config without scan_min must load: %v", err)
		}
		if cfg.Redownload.ScanMin != defaultRedownloadScanMin {
			t.Fatalf("redownload.scan_min = %d, want %d", cfg.Redownload.ScanMin, defaultRedownloadScanMin)
		}
	})
	t.Run("explicit positive value", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\nscan_min = 10\n")
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("config with scan_min=10 must load: %v", err)
		}
		if cfg.Redownload.ScanMin != 10 {
			t.Fatalf("redownload.scan_min = %d, want 10", cfg.Redownload.ScanMin)
		}
	})
	for _, tc := range []struct {
		name  string
		value string
		stage LoadStage
	}{
		{"zero", "0", StageValidate},
		{"negative", "-1", StageValidate},
		{"string", `"5"`, StageDecode},
		{"bool", "true", StageDecode},
	} {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig+"\nscan_min = "+tc.value+"\n")
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: tc.stage, Source: filepath.Join(dir, "config.toml"), Key: "redownload.scan_min",
			})
		})
	}
}

func clearExtLookupEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"EXT_LOOKUP_ENABLED",
		"EXT_LOOKUP_PROVIDER",
		"EXT_LOOKUP_ENDPOINT",
		"EXT_LOOKUP_TIMEOUT",
		"EXT_LOOKUP_LANGUAGE",
		"EXT_LOOKUP_API_KEY",
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadExternalLookupOptionalAndSoftDegradation(t *testing.T) {
	sourceEnvironment(t)
	clearExtLookupEnv(t)

	t.Run("section_absent", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("config without [external_lookup] must load: %v", err)
		}
		assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
			Status: domain.ExternalLookupDisabled,
		})
	})

	t.Run("disabled_ignores_invalid_semantics", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+`
[external_lookup]
enabled = false
provider = "unknown"
endpoint = "ftp://bad"
timeout = "private-bad-duration-7391"
api_key = "private-api-key-7391"
`)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("disabled external_lookup must ignore semantic validity: %v", err)
		}
		assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
			Provider: "unknown",
			Endpoint: "ftp://bad",
			APIKey:   "private-api-key-7391",
			Status:   domain.ExternalLookupDisabled,
		})
	})

	t.Run("enabled_valid_normalizes_and_allows_loopback_and_lan", assertExternalLookupEnabledValid)
	t.Run("enabled_valid_providers_and_endpoints", assertExternalLookupProvidersAndEndpoints)
	assertExternalLookupMisconfiguredCases(t)
}

func assertExternalLookupState(t *testing.T, got, want *ExternalLookupConfig) {
	t.Helper()
	if *got != *want {
		t.Fatalf("external_lookup = %#v, want %#v", *got, *want)
	}
}

func assertExternalLookupProvidersAndEndpoints(t *testing.T) {
	t.Helper()
	for _, provider := range []string{
		"openserp", "openserp:mega", "openserp:google", "openserp:yandex",
		"openserp:baidu", "openserp:bing", "openserp:duck", "openserp:ecosia",
	} {
		for _, endpoint := range []string{
			"http://127.0.0.1:7000",
			"http://localhost:7000",
			"http://[::1]:7000",
			"http://192.168.1.20:7000",
			"https://10.0.0.5:8443/search",
		} {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, fmt.Sprintf("%s\n[external_lookup]\nenabled = true\nprovider = %q\nendpoint = %q\ntimeout = \"5s\"\n", validationConfig, provider, endpoint))
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("provider=%q endpoint=%q must load cleanly: %v", provider, endpoint, err)
			}
			assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
				Enabled:  true,
				Provider: provider,
				Endpoint: endpoint,
				Timeout:  5 * time.Second,
				Status:   domain.ExternalLookupReady,
			})
		}
	}
}

func assertExternalLookupMisconfiguredCases(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name       string
		section    string
		wantReason domain.ExternalLookupMisconfigReason
	}{
		{"missing_provider_absent", "\n[external_lookup]\nenabled = true\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigMissingProvider},
		{"missing_provider_whitespace", "\n[external_lookup]\nenabled = true\nprovider = \"   \"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigMissingProvider},
		{"unknown_provider_bare", "\n[external_lookup]\nenabled = true\nprovider = \"tmdb\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigUnknownProvider},
		{"unknown_provider_empty_engine", "\n[external_lookup]\nenabled = true\nprovider = \"openserp:\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigUnknownProvider},
		{"unknown_provider_unsupported_engine", "\n[external_lookup]\nenabled = true\nprovider = \"openserp:yahoo\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigUnknownProvider},
		{"missing_endpoint_absent", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigMissingEndpoint},
		{"missing_endpoint_whitespace", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"   \"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigMissingEndpoint},
		{"invalid_endpoint_ftp", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"ftp://127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"invalid_endpoint_empty_host", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"invalid_endpoint_userinfo", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://user:secret@127.0.0.1:7000\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"invalid_endpoint_fragment", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000#frag\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"invalid_endpoint_control_char", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000/a\\u0000b\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"invalid_endpoint_newline", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000/a\\nb\"\ntimeout = \"5s\"\n", domain.ExternalLookupMisconfigInvalidEndpoint},
		{"missing_timeout_absent", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000\"\napi_key = \"private-api-key-7391\"\n", domain.ExternalLookupMisconfigMissingTimeout},
		{"missing_timeout_empty", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"\"\n", domain.ExternalLookupMisconfigMissingTimeout},
		{"invalid_timeout_zero", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"0s\"\n", domain.ExternalLookupMisconfigInvalidTimeout},
		{"invalid_timeout_negative", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"-1s\"\n", domain.ExternalLookupMisconfigInvalidTimeout},
		{"invalid_timeout_format", "\n[external_lookup]\nenabled = true\nprovider = \"openserp\"\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"private-bad-duration-7391\"\n", domain.ExternalLookupMisconfigInvalidTimeout},
		{"check_order_provider_before_endpoint_and_timeout", "\n[external_lookup]\nenabled = true\n", domain.ExternalLookupMisconfigMissingProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig+tc.section)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("misconfigured external_lookup must degrade softly, got err=%v", err)
			}
			if cfg.ExternalLookup.Status != domain.ExternalLookupMisconfigured || cfg.ExternalLookup.MisconfigReason != tc.wantReason || cfg.ExternalLookup.Timeout != 0 {
				t.Fatalf("got status=%q reason=%q timeout=%v, want misconfigured/%q/0", cfg.ExternalLookup.Status, cfg.ExternalLookup.MisconfigReason, cfg.ExternalLookup.Timeout, tc.wantReason)
			}
		})
	}
}

func assertExternalLookupEnabledValid(t *testing.T) {
	t.Helper()
	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, validationConfig+`
[external_lookup]
enabled = true
provider = "  OpenSERP:Yandex  "
endpoint = "  http://192.168.1.20:7000  "
timeout = "5s"
language = "  ru  "
api_key = "private-api-key-7391"
`)
	cfg, err := load(dir, absent, absent)
	if err != nil || cfg == nil {
		t.Fatalf("valid enabled external_lookup must load: %v", err)
	}
	assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
		Enabled:  true,
		Provider: "openserp:yandex",
		Endpoint: "http://192.168.1.20:7000",
		Timeout:  5 * time.Second,
		Language: "ru",
		APIKey:   "private-api-key-7391",
		Status:   domain.ExternalLookupReady,
	})
}

func TestLoadExternalLookupEnvOverrides(t *testing.T) {
	sourceEnvironment(t)
	clearExtLookupEnv(t)

	t.Run("all_five_override_toml_and_api_key_ignored", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+`
[external_lookup]
enabled = false
provider = "openserp"
endpoint = "http://127.0.0.1:1111"
timeout = "2s"
language = "en"
api_key = "toml-api-key-7391"
`)
		t.Setenv("EXT_LOOKUP_ENABLED", "true")
		t.Setenv("EXT_LOOKUP_PROVIDER", "OpenSERP:Mega")
		t.Setenv("EXT_LOOKUP_ENDPOINT", "http://192.168.1.50:7000")
		t.Setenv("EXT_LOOKUP_TIMEOUT", "12s")
		t.Setenv("EXT_LOOKUP_LANGUAGE", "ru")
		t.Setenv("EXT_LOOKUP_API_KEY", "env-api-key-should-be-ignored")

		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("env overrides must load cleanly: %v", err)
		}
		//nolint:gosec // G101: тестовое значение фикстуры для проверки игнорирования EXT_LOOKUP_API_KEY
		assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
			Enabled:  true,
			Provider: "openserp:mega",
			Endpoint: "http://192.168.1.50:7000",
			Timeout:  12 * time.Second,
			Language: "ru",
			APIKey:   "toml-api-key-7391",
			Status:   domain.ExternalLookupReady,
		})
	})

	t.Run("empty_env_values_preserve_toml", func(t *testing.T) {
		clearExtLookupEnv(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+`
[external_lookup]
enabled = true
provider = "openserp:google"
endpoint = "http://127.0.0.1:7000"
timeout = "7s"
language = "ja"
`)
		t.Setenv("EXT_LOOKUP_ENABLED", "")
		t.Setenv("EXT_LOOKUP_PROVIDER", "")
		t.Setenv("EXT_LOOKUP_ENDPOINT", "")
		t.Setenv("EXT_LOOKUP_TIMEOUT", "")
		t.Setenv("EXT_LOOKUP_LANGUAGE", "")
		t.Setenv("EXT_LOOKUP_API_KEY", "env-api-key-should-be-ignored")

		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("empty env overrides must preserve TOML values: %v", err)
		}
		assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
			Enabled:  true,
			Provider: "openserp:google",
			Endpoint: "http://127.0.0.1:7000",
			Timeout:  7 * time.Second,
			Language: "ja",
			Status:   domain.ExternalLookupReady,
		})
	})

	t.Run("env_can_disable_enabled_toml", func(t *testing.T) {
		clearExtLookupEnv(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\n[external_lookup]\nenabled = true\nprovider = \"bad\"\n")
		t.Setenv("EXT_LOOKUP_ENABLED", "false")
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("EXT_LOOKUP_ENABLED=false must load cleanly: %v", err)
		}
		assertExternalLookupState(t, &cfg.ExternalLookup, &ExternalLookupConfig{
			Provider: "bad",
			Status:   domain.ExternalLookupDisabled,
		})
	})
}

func TestLoadExternalLookupFatalErrors(t *testing.T) {
	sourceEnvironment(t)
	clearExtLookupEnv(t)

	t.Run("invalid_toml_syntax", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\n[external_lookup\napi_key = \"private-api-key-7391\"\n")
		cfg, err := load(dir, absent, absent)
		_ = requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageParse, Source: filepath.Join(dir, "config.toml"),
		}, "private-api-key-7391")
	})

	for _, value := range []string{"private-bad-bool-7391", "2"} {
		t.Run("invalid_env_enabled/"+value, func(t *testing.T) {
			clearExtLookupEnv(t)
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig+"\n[external_lookup]\napi_key = \"private-api-key-7391\"\n")
			t.Setenv("EXT_LOOKUP_ENABLED", value)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageDecode, Source: "EXT_LOOKUP_ENABLED", Key: "external_lookup.enabled",
			}, value, "private-api-key-7391")
			if !errors.Is(got, strconv.ErrSyntax) {
				t.Fatalf("expected strconv.ErrSyntax, got %v", got.Err)
			}
			if !strings.Contains(got.Error(), "expected a boolean") {
				t.Fatalf("expected boolean diagnostic, got %q", got.Error())
			}
		})
	}

	for _, tc := range []struct {
		name    string
		section string
		key     string
	}{
		{
			name:    "non_bool_enabled_string",
			section: "\n[external_lookup]\nenabled = \"true\"\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.enabled",
		},
		{
			name:    "non_string_provider",
			section: "\n[external_lookup]\nenabled = true\nprovider = 123\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.provider",
		},
		{
			name:    "non_string_endpoint",
			section: "\n[external_lookup]\nenabled = true\nendpoint = [\"http://127.0.0.1:7000\"]\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.endpoint",
		},
		{
			name:    "non_string_language",
			section: "\n[external_lookup]\nenabled = true\nlanguage = true\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.language",
		},
		{
			name:    "non_string_timeout_enabled",
			section: "\n[external_lookup]\nenabled = true\ntimeout = 5\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.timeout",
		},
		{
			name:    "non_string_timeout_disabled",
			section: "\n[external_lookup]\nenabled = false\ntimeout = [\"5s\"]\napi_key = \"private-api-key-7391\"\n",
			key:     "external_lookup.timeout",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearExtLookupEnv(t)
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig+tc.section)
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			}, "private-api-key-7391")
		})
	}
}

func TestLoadEmbeddedDefaultsAndExampleRedaction(t *testing.T) {
	sourceEnvironment(t)
	absent := t.TempDir()
	cfg, err := load(absent, absent, absent)
	if err != nil || cfg == nil {
		t.Fatal("embedded configuration must be usable")
	}
	assertEmbeddedDefaults(t, cfg)
	var example bytes.Buffer
	if err := WriteExample(&example); err != nil {
		t.Fatalf("WriteExample failed: %v", err)
	}
	text := example.String()
	if !strings.Contains(text, `remux_tag = 'zamazano'`) && !strings.Contains(text, `remux_tag = "zamazano"`) {
		t.Fatalf("example config must include remux_tag default:\n%s", text)
	}
	if !strings.Contains(text, `api_key = ''`) && !strings.Contains(text, `api_key = ""`) {
		t.Fatalf("example config must keep api_key empty:\n%s", text)
	}
	if !strings.Contains(text, `language = ''`) && !strings.Contains(text, `language = ""`) {
		t.Fatalf("example config must include empty language default:\n%s", text)
	}
}

func assertEmbeddedDefaults(t *testing.T, cfg *Config) {
	t.Helper()
	if cfg.QBittorrent.SSLIgnore {
		t.Fatal("embedded qbittorrent.ssl_ignore default must be false")
	}
	if cfg.QBittorrent.ApiVersion != testDefaultAPIVersion {
		t.Fatalf("embedded qbittorrent.api_version = %q, want %q", cfg.QBittorrent.ApiVersion, testDefaultAPIVersion)
	}
	if cfg.AnimeProcessing.Strategy != domain.StrategyFlatRename || cfg.AnimeProcessing.RemuxTag != testDefaultRemuxTag {
		t.Fatalf("embedded anime processing values do not match defaults: %#v", cfg.AnimeProcessing)
	}
	if cfg.Redownload.Strategy != domain.RedownloadManual || cfg.Redownload.ScanMin != defaultRedownloadScanMin {
		t.Fatalf("embedded redownload values do not match defaults: %#v", cfg.Redownload)
	}
	if cfg.ExternalLookup.Enabled ||
		cfg.ExternalLookup.Timeout != 25*time.Second ||
		cfg.ExternalLookup.Language != "" ||
		cfg.ExternalLookup.APIKey != "" ||
		cfg.ExternalLookup.Status != domain.ExternalLookupDisabled ||
		cfg.ExternalLookup.MisconfigReason != domain.ExternalLookupMisconfigNone {
		t.Fatalf("embedded external_lookup values do not match defaults: %#v", cfg.ExternalLookup)
	}
}

func TestLoadDurationsRemainParsedDurations(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name      string
		timeout   string
		retry     string
		wantTime  time.Duration
		wantRetry time.Duration
	}{
		{"compound", "1m30s", "1m30s", 90 * time.Second, 90 * time.Second},
		{"zero_retry_delay", "500ms", "0s", 500 * time.Millisecond, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `timeout = "30s"`, fmt.Sprintf("timeout = %q", tc.timeout))
			fixture = strings.Replace(fixture, `retry_delay = "1m30s"`, fmt.Sprintf("retry_delay = %q", tc.retry), 1)
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("valid durations must be accepted: %v", err)
			}
			if cfg.QBittorrent.Timeout != tc.wantTime || cfg.QBittorrent.RetryDelay != tc.wantRetry {
				t.Fatal("duration fields must contain the explicitly parsed time.Duration values")
			}
		})
	}

	for _, tc := range []struct {
		name    string
		line    string
		replace string
		key     string
		wantErr error
	}{
		{"zero_timeout", `timeout = "30s"`, `timeout = "0s"`, "qbittorrent.timeout", errPositiveDuration},
		{"negative_timeout", `timeout = "30s"`, `timeout = "-1s"`, "qbittorrent.timeout", errPositiveDuration},
		{"negative_retry_delay", `retry_delay = "1m30s"`, `retry_delay = "-1s"`, "qbittorrent.retry_delay", errNonNegativeDuration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, tc.replace))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			})
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, got.Err)
			}
		})
	}
}

func TestLoadEnvironmentRepairsOtherwiseUnusableFile(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name        string
		key         string
		line        string
		replacement string
		env         string
		value       string
		get         func(*Config) string
	}{
		{"history", "data.dir", `dir = "./private-history"`, `dir = ""`, "DATA_DIR", "./env-history", func(c *Config) string { return c.Data.Dir }},
		{"address", "qbittorrent.address", `address = "http://private-qbit.example:8080"`, `address = ""`, "QBIT_ADDRESS", "http://env-qbit.invalid:8080", func(c *Config) string { return c.QBittorrent.Address }},
		{"username", "qbittorrent.username", `username = "private-user-7391"`, `username = ""`, "QBIT_USERNAME", "env-user", func(c *Config) string { return c.QBittorrent.Username }},
		{"password", "qbittorrent.password", `password = "private-password-7391"`, `password = ""`, "QBIT_PASSWORD", "env-password", func(c *Config) string { return c.QBittorrent.Password }},
		{"port", "web.port", `port = 20260`, `port = "private-invalid-port-7391"`, testWebPortEnv, "23456", func(c *Config) string { return strconv.Itoa(c.Web.Port) }},
	} {
		for _, state := range []string{"missing", "invalid"} {
			if tc.env == testWebPortEnv && state == "missing" {
				continue
			}
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				dir, absent := t.TempDir(), t.TempDir()
				replacement := tc.replacement
				if state == "missing" {
					replacement = ""
				}
				fixture := validationReplace(t, tc.line, replacement)
				writeSource(t, dir, fixture)
				want := LoadError{Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: tc.key}
				if tc.env == testWebPortEnv {
					want.Stage = StageDecode
				}
				cfg, err := load(dir, absent, absent)
				_ = requireValidationLoadError(t, cfg, err, want, "private-invalid-port-7391")
				t.Setenv(tc.env, tc.value)
				cfg, err = load(dir, absent, absent)
				if err != nil || cfg == nil {
					t.Fatal("supported environment override must repair the otherwise unusable file")
				}
				if tc.get(cfg) != tc.value {
					t.Fatal("repaired settings must reach the consumer")
				}
				//nolint:gosec // G304: тестовый config.toml в t.TempDir()
				contents, readErr := os.ReadFile(filepath.Join(dir, "config.toml"))
				if readErr != nil || string(contents) != fixture {
					t.Fatal("loading or repairing settings must not rewrite the selected file")
				}
			})
		}
	}
}

func TestLoadReadErrorIdentifiesAbsoluteSelectedSourceAndPreservesCause(t *testing.T) {
	sourceEnvironment(t)
	root := t.TempDir()
	t.Chdir(root)
	dir := filepath.Join(root, "selected")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal("could not prepare selected source directory")
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.Symlink(filepath.Join(root, "missing.toml"), path); err != nil {
		t.Fatal("could not prepare broken configuration symlink")
	}
	lower := filepath.Join(root, "lower")
	writeSource(t, lower, validationConfig)
	cfg, err := load("selected", lower, lower)
	got := requireValidationLoadError(t, cfg, err, LoadError{Stage: StageRead, Source: path})
	var cause *os.PathError
	if !errors.As(got, &cause) || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("broken symlink must preserve the original filesystem error without falling back")
	}
}

func TestLoadParseErrorDoesNotExposeFileFragmentsOrInventKey(t *testing.T) {
	sourceEnvironment(t)
	root := t.TempDir()
	t.Chdir(root)
	dir := filepath.Join(root, "selected")
	const fragment = `private_input_marker = "private-fragment-7391"`
	writeSource(t, dir, fragment+"\n[qbittorrent\npassword = \"private-password-7391\"\n")
	t.Setenv("QBIT_PASSWORD", "private-env-password-7391")
	cfg, err := load("selected", t.TempDir(), t.TempDir())
	_ = requireValidationLoadError(t, cfg, err, LoadError{Stage: StageParse, Source: filepath.Join(dir, "config.toml")},
		fragment, "private_input_marker", "private-fragment-7391", "private-env-password-7391", "[qbittorrent")
}

const (
	testWebPortEnv        = "WEB_PORT"
	testDefaultAPIVersion = "v3"
)

func TestLoadInvalidEnvironmentPortPreservesOriginalCauseAndRedactsValue(t *testing.T) {
	sourceEnvironment(t)
	for _, embedded := range []bool{false, true} {
		for _, value := range []string{"private-invalid-port-7391", "999999999999999999999999999999999999999"} {
			t.Run("embedded="+strconv.FormatBool(embedded)+"/length="+strconv.Itoa(len(value)), func(t *testing.T) {
				dir, absent := t.TempDir(), t.TempDir()
				if !embedded {
					writeSource(t, dir, validationConfig)
				}
				t.Setenv(testWebPortEnv, value)
				cfg, err := load(dir, absent, absent)
				got := requireValidationLoadError(t, cfg, err, LoadError{
					Stage: StageDecode, Source: testWebPortEnv, Key: "web.port",
				}, value)
				var cause *strconv.NumError
				if !errors.As(got, &cause) || cause.Num != value {
					t.Fatal("invalid environment port must preserve the original numeric conversion error")
				}
				wantCause := strconv.ErrSyntax
				if value[0] == '9' {
					wantCause = strconv.ErrRange
				}
				if !errors.Is(err, wantCause) {
					t.Fatal("invalid environment port must preserve its syntax or range cause")
				}
			})
		}
	}
}

func TestLoadErrorSafeMessageAndWrappingContract(t *testing.T) {
	cause := errors.New("private-original-cause-7391: password = private-password-7391")
	for _, source := range []string{filepath.Join(t.TempDir(), "config.toml"), EmbeddedSource, testWebPortEnv} {
		loadErr := &LoadError{Stage: StageDecode, Source: source, Key: "web.port", Err: cause}
		wrapped := fmt.Errorf("configuration caller: %w", loadErr)
		got := requireValidationLoadError(t, nil, wrapped, LoadError{
			Stage: StageDecode, Source: source, Key: "web.port",
		}, "private-original-cause-7391", cause.Error())
		//nolint:errorlint // проверяется точное сохранение ссылки на cause
		if got != loadErr || errors.Unwrap(loadErr) != cause || !errors.Is(wrapped, cause) {
			t.Fatal("LoadError must preserve identity and the exact original cause through caller wrapping")
		}
	}
}

func TestLoadValidatesWebPortRange(t *testing.T) {
	sourceEnvironment(t)

	for _, validPort := range []int{1, 65535} {
		t.Run("valid_file_port="+strconv.Itoa(validPort), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `port = 20260`, "port = "+strconv.Itoa(validPort)))
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil || cfg.Web.Port != validPort {
				t.Fatalf("valid port %d must load: cfg=%v err=%v", validPort, cfg, err)
			}
		})
	}

	for _, invalidPort := range []string{"0", "-1", "65536", "99999"} {
		t.Run("invalid_file_port="+invalidPort, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `port = 20260`, "port = "+invalidPort))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "web.port",
			})
			if !errors.Is(got, errWebPortRange) {
				t.Fatalf("expected errWebPortRange, got %v", got.Err)
			}
		})

		t.Run("invalid_env_port="+invalidPort, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig)
			t.Setenv(testWebPortEnv, invalidPort)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: testWebPortEnv, Key: "web.port",
			}, invalidPort)
			if !errors.Is(got, errWebPortRange) {
				t.Fatalf("expected errWebPortRange, got %v", got.Err)
			}
		})
	}

	t.Run("missing_file_port", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationReplace(t, `port = 20260`, ""))
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "web.port",
		})
		if !errors.Is(got, errWebPortRange) {
			t.Fatalf("expected errWebPortRange, got %v", got.Err)
		}
	})
}

func TestLoadValidatesWebHost(t *testing.T) {
	sourceEnvironment(t)

	t.Run("absent_defaults_to_loopback", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil || cfg.Web.Host != domain.DefaultWebHost {
			t.Fatalf("absent web.host must default to %q: cfg=%v err=%v", domain.DefaultWebHost, cfg, err)
		}
	})

	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"empty_defaults_to_loopback", "", domain.DefaultWebHost},
		{"loopback", "127.0.0.1", "127.0.0.1"},
		{"all_ipv4", "0.0.0.0", "0.0.0.0"},
		{"all_ipv6", "::", "::"},
		{"wildcard", "*", "*"},
		{"hostname", "localhost", "localhost"},
	} {
		t.Run("valid_file/"+tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `port = 20260`, "host = "+strconv.Quote(tc.raw)+"\nport = 20260")
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil || cfg.Web.Host != tc.want {
				t.Fatalf("valid host %q must load as %q: cfg=%v err=%v", tc.raw, tc.want, cfg, err)
			}
		})
	}

	t.Run("valid_env_overrides_file", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationReplace(t, `port = 20260`, "host = \"127.0.0.1\"\nport = 20260"))
		t.Setenv("WEB_HOST", "0.0.0.0")
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil || cfg.Web.Host != "0.0.0.0" {
			t.Fatalf("WEB_HOST must override web.host: cfg=%v err=%v", cfg, err)
		}
	})

	for _, invalid := range []string{"   ", " 0.0.0.0 ", "[::1]", "127.0.0.1:20260", "http://0.0.0.0", "bad host"} {
		t.Run("invalid_file/"+invalid, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `port = 20260`, "host = "+strconv.Quote(invalid)+"\nport = 20260")
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "web.host",
			}, invalid)
			if !errors.Is(got, errWebHost) {
				t.Fatalf("expected errWebHost, got %v", got.Err)
			}
		})

		t.Run("invalid_env/"+invalid, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig)
			t.Setenv("WEB_HOST", invalid)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: "WEB_HOST", Key: "web.host",
			}, invalid)
			if !errors.Is(got, errWebHost) {
				t.Fatalf("expected errWebHost, got %v", got.Err)
			}
		})
	}

	t.Run("non_string_toml_type", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationReplace(t, `port = 20260`, "host = 123\nport = 20260"))
		cfg, err := load(dir, absent, absent)
		_ = requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: "web.host",
		}, "123")
	})
}

func TestLoadValidatesNewEnvOverrides(t *testing.T) {
	t.Run("invalid_web_base_path_env", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		const bad = "/bad*path-7391"
		t.Setenv("WEB_BASE_PATH", bad)
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "WEB_BASE_PATH", Key: "web.base_path",
		}, bad)
		if !errors.Is(got, errWebBasePath) {
			t.Fatalf("expected errWebBasePath, got %v", got.Err)
		}
	})

	t.Run("invalid_anime_strategy_env", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		const bad = "private-bad-strategy-7391"
		t.Setenv("ANIME_STRATEGY", bad)
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "ANIME_STRATEGY", Key: "anime_processing.strategy",
		}, bad)
		if !errors.Is(got, errAnimeStrategy) {
			t.Fatalf("expected errAnimeStrategy, got %v", got.Err)
		}
	})

	t.Run("invalid_anime_remux_tag_env", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		const bad = "bad,tag-7391"
		t.Setenv("ANIME_REMUX_TAG", bad)
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "ANIME_REMUX_TAG", Key: "anime_processing.remux_tag",
		}, bad)
		if !errors.Is(got, errRemuxTag) {
			t.Fatalf("expected errRemuxTag, got %v", got.Err)
		}
	})

	t.Run("category_env_whitespace", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		const bad = " ani-raw-7391 "
		t.Setenv("QBIT_CATEGORY_ANIME_PENDING", bad)
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "QBIT_CATEGORY_ANIME_PENDING", Key: "qbittorrent.category_anime_pending",
		}, bad)
		if !errors.Is(got, errCategoryName) {
			t.Fatalf("expected errCategoryName, got %v", got.Err)
		}
	})

	t.Run("category_env_pair_conflict", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		const shared = "ani-conflict-7391"
		t.Setenv("QBIT_CATEGORY_ANIME_PENDING", shared)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("distinct pending override must succeed: %v", err)
		}
		t.Setenv("QBIT_CATEGORY_ANIME_ENRICHED", shared)
		cfg, err = load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "QBIT_CATEGORY_ANIME_ENRICHED", Key: "qbittorrent.category_anime_enriched",
		}, shared)
		if !errors.Is(got, errCategoryPairConflict) {
			t.Fatalf("expected errCategoryPairConflict, got %v", got.Err)
		}
	})

	t.Run("category_env_pair_conflict_from_pending_only", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		t.Setenv("QBIT_CATEGORY_ANIME_PENDING", "ani-ready")
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "QBIT_CATEGORY_ANIME_PENDING", Key: "qbittorrent.category_anime_enriched",
		}, "ani-ready")
		if !errors.Is(got, errCategoryPairConflict) {
			t.Fatalf("expected errCategoryPairConflict, got %v", got.Err)
		}
	})

	t.Run("category_env_duplicate_pending", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		t.Setenv("QBIT_CATEGORY_SERIES_PENDING", "radarr")
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "QBIT_CATEGORY_SERIES_PENDING", Key: "qbittorrent.category_movie_pending",
		}, "radarr")
		if !errors.Is(got, errDuplicatePendingCategory) {
			t.Fatalf("expected errDuplicatePendingCategory, got %v", got.Err)
		}
	})

	t.Run("category_env_duplicate_pending_second_override", func(t *testing.T) {
		sourceEnvironment(t)
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		t.Setenv("QBIT_CATEGORY_MOVIE_PENDING", "sonarr")
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: "QBIT_CATEGORY_MOVIE_PENDING", Key: "qbittorrent.category_movie_pending",
		}, "sonarr")
		if !errors.Is(got, errDuplicatePendingCategory) {
			t.Fatalf("expected errDuplicatePendingCategory, got %v", got.Err)
		}
	})
}

func TestLoadValidatesWebBasePath(t *testing.T) {
	sourceEnvironment(t)

	for i, validBase := range []string{"", "/", "/zamazka", "/zamazka/", "/apps/zamazka", "/v1.2/app_name-1"} {
		t.Run("valid/"+strconv.Itoa(i), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `port = 20260`, "port = 20260\nbase_path = "+strconv.Quote(validBase))
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("valid base_path %q must load: %v", validBase, err)
			}
		})
	}

	for i, invalidBase := range []string{
		"configured",
		"/app{",
		"/app/{$}",
		"/{id}",
		"/{app}",
		"/app}",
		"/app*",
		`/app"`,
		"/app<",
		"/app>",
		"/приложение",
		"/a%2fb",
		"/a//b",
		"/a/..",
		"/ a",
	} {
		t.Run("invalid/"+strconv.Itoa(i), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `port = 20260`, "port = 20260\nbase_path = "+strconv.Quote(invalidBase))
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "web.base_path",
			}, invalidBase)
			if !errors.Is(got, errWebBasePath) {
				t.Fatalf("expected errWebBasePath, got %v", got.Err)
			}
		})
	}
}

func TestLoadRejectsWhitespaceRequiredFieldsAndTracksEnvSources(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name string
		line string
		key  string
		env  string
	}{
		{"data_dir", `dir = "./private-history"`, "data.dir", "DATA_DIR"},
		{"qbit_address", `address = "http://private-qbit.example:8080"`, "qbittorrent.address", "QBIT_ADDRESS"},
		{"qbit_username", `username = "private-user-7391"`, "qbittorrent.username", "QBIT_USERNAME"},
	} {
		t.Run(tc.name+"/file", func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, strings.Split(tc.line, "=")[0]+`= "   "`))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			})
		})
		t.Run(tc.name+"/env", func(t *testing.T) {
			sourceEnvironment(t)
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig)
			t.Setenv(tc.env, "   ")
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: tc.env, Key: tc.key,
			})
		})
	}
}

func TestLoadValidatesQBittorrentAddress(t *testing.T) {
	sourceEnvironment(t)
	for i, valid := range []string{
		"http://localhost:8080",
		"https://qbit.example.com",
		"https://qbit.example.com/qb/",
	} {
		t.Run("valid/"+strconv.Itoa(i), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `address = "http://private-qbit.example:8080"`, "address = "+strconv.Quote(valid)))
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("valid address %q must load: %v", valid, err)
			}
		})
	}

	for i, invalid := range []string{
		"localhost:8080",
		"ftp://qbit.example.com",
		"http://:8080",
		"http://user:secret-pass@qbit.example.com:8080",
		"http://qbit.example.com:8080?token=secret",
		"http://qbit.example.com:8080#fragment-secret",
		"://bad-url",
	} {
		t.Run("invalid_file/"+strconv.Itoa(i), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `address = "http://private-qbit.example:8080"`, "address = "+strconv.Quote(invalid)))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "qbittorrent.address",
			}, invalid, "secret-pass", "token=secret", "fragment-secret")
			if !errors.Is(got, errQBittorrentAddress) {
				t.Fatalf("expected errQBittorrentAddress, got %v", got.Err)
			}
		})
		t.Run("invalid_env/"+strconv.Itoa(i), func(t *testing.T) {
			sourceEnvironment(t)
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig)
			t.Setenv("QBIT_ADDRESS", invalid)
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: "QBIT_ADDRESS", Key: "qbittorrent.address",
			}, invalid, "secret-pass", "token=secret", "fragment-secret")
			if !errors.Is(got, errQBittorrentAddress) {
				t.Fatalf("expected errQBittorrentAddress, got %v", got.Err)
			}
		})
	}
}

func TestLoadStrictTypingRejectsWeakConversions(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name        string
		line        string
		replacement string
		key         string
	}{
		{"bool_as_port", `port = 20260`, `port = true`, "web.port"},
		{"int_as_password", `password = "private-password-7391"`, `password = 12345`, "qbittorrent.password"},
		{"string_as_ssl_ignore", `timeout = "30s"`, "ssl_ignore = \"true\"\ntimeout = \"30s\"", "qbittorrent.ssl_ignore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, tc.replacement))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			}, "12345")
		})
	}
}

func TestLoadValidatesAPIVersion(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name  string
		extra string
		want  string
	}{
		{"omitted_defaults_to_v3", "", testDefaultAPIVersion},
		{"empty_defaults_to_v3", `api_version = ""`, testDefaultAPIVersion},
		{"v2_valid", `api_version = "v2"`, "v2"},
		{"v3_valid", `api_version = "v3"`, testDefaultAPIVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			replacement := `retry_delay = "1m30s"`
			if tc.extra != "" {
				replacement += "\n" + tc.extra
			}
			writeSource(t, dir, validationReplace(t, `retry_delay = "1m30s"`, replacement))
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatalf("expected valid api_version: %v", err)
			}
			if cfg.QBittorrent.ApiVersion != tc.want {
				t.Fatalf("ApiVersion = %q, want %q", cfg.QBittorrent.ApiVersion, tc.want)
			}
		})
	}
	for _, bad := range []string{"v1", "v4", " v3 ", "   "} {
		t.Run("invalid/"+strconv.Itoa(len(bad)), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `retry_delay = "1m30s"`, "retry_delay = \"1m30s\"\napi_version = "+strconv.Quote(bad)))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "qbittorrent.api_version",
			}, bad)
			if !errors.Is(got, errAPIVersion) {
				t.Fatalf("expected errAPIVersion, got %v", got.Err)
			}
		})
	}
}

func TestLoadValidatesCategories(t *testing.T) {
	sourceEnvironment(t)
	categories := []struct {
		key  string
		line string
	}{
		{"qbittorrent.category_series_pending", `category_series_pending = "sonarr"`},
		{"qbittorrent.category_series_enriched", `category_series_enriched = "series"`},
		{"qbittorrent.category_movie_pending", `category_movie_pending = "radarr"`},
		{"qbittorrent.category_movie_enriched", `category_movie_enriched = "movie"`},
		{"qbittorrent.category_anime_pending", `category_anime_pending = "ani-raw"`},
		{"qbittorrent.category_anime_enriched", `category_anime_enriched = "ani-ready"`},
	}
	for _, cat := range categories {
		t.Run(cat.key+"/missing", func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, cat.line, ""))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: cat.key,
			})
		})
		t.Run(cat.key+"/surrounding_spaces", func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			name := strings.Split(cat.line, "=")[0]
			writeSource(t, dir, validationReplace(t, cat.line, name+`= " padded-cat "`))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: cat.key,
			}, "padded-cat")
			if !errors.Is(got, errCategoryName) {
				t.Fatalf("expected errCategoryName, got %v", got.Err)
			}
		})
	}
	for _, pair := range []struct {
		name string
		line string
		rep  string
		key  string
	}{
		{"series_same", `category_series_enriched = "series"`, `category_series_enriched = "sonarr"`, "qbittorrent.category_series_enriched"},
		{"movie_same", `category_movie_enriched = "movie"`, `category_movie_enriched = "radarr"`, "qbittorrent.category_movie_enriched"},
		{"anime_same", `category_anime_enriched = "ani-ready"`, `category_anime_enriched = "ani-raw"`, "qbittorrent.category_anime_enriched"},
	} {
		t.Run(pair.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, pair.line, pair.rep))
			cfg, err := load(dir, absent, absent)
			got := requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: pair.key,
			})
			if !errors.Is(got, errCategoryPairConflict) {
				t.Fatalf("expected errCategoryPairConflict, got %v", got.Err)
			}
		})
	}
	t.Run("duplicate_pending", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationReplace(t, `category_movie_pending = "radarr"`, `category_movie_pending = "sonarr"`))
		cfg, err := load(dir, absent, absent)
		got := requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "qbittorrent.category_movie_pending",
		})
		if !errors.Is(got, errDuplicatePendingCategory) {
			t.Fatalf("expected errDuplicatePendingCategory, got %v", got.Err)
		}
	})
}

func TestLoadValidatesVideoExtensionsAndParserStrategies(t *testing.T) {
	sourceEnvironment(t)
	t.Run("video_extensions_only_empty_or_dots", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationReplace(t, `video = ["mkv"]`, `video = ["", "   ", "."]`))
		cfg, err := load(dir, absent, absent)
		_ = requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "name_parser.extensions.video",
		})
	})

	for _, tc := range []struct {
		name string
		line string
		rep  string
		key  string
	}{
		{"serial_blank_file_pattern", `strategies = [{name = "series", file_pattern = "%t"}]`, `strategies = [{name = "series", file_pattern = "   "}]`, "serial_parser.strategies[0].file_pattern"},
		{"kino_missing_file_pattern", `strategies = [{name = "movie", file_pattern = "%t"}]`, `strategies = [{name = "movie"}]`, "kino_parser.strategies[0].file_pattern"},
		{"anime_blank_file_pattern", `strategies = [{name = "anime", file_pattern = "%t"}]`, `strategies = [{name = "anime", file_pattern = ""}]`, "anime_parser.strategies[0].file_pattern"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, tc.rep))
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			})
		})
	}
}
