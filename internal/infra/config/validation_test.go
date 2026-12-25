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
				wantTag := "zamazano"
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

func TestLoadExternalLookupOptionalAndValidatedWhenEnabled(t *testing.T) {
	sourceEnvironment(t)
	t.Run("section_absent", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig)
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("config without [external_lookup] must load: %v", err)
		}
		if cfg.ExternalLookup.Enabled || cfg.ExternalLookup.Endpoint != "" || cfg.ExternalLookup.Timeout != 0 {
			t.Fatalf("unexpected external_lookup values: %#v", cfg.ExternalLookup)
		}
	})

	t.Run("disabled_without_endpoint_or_timeout", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\n[external_lookup]\nenabled = false\n")
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("disabled external_lookup must not require endpoint or timeout: %v", err)
		}
		if cfg.ExternalLookup.Enabled {
			t.Fatal("external_lookup must remain disabled")
		}
	})

	t.Run("disabled_with_invalid_timeout_is_ignored", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\n[external_lookup]\nenabled = false\ntimeout = \"private-bad-duration-7391\"\napi_key = \"private-api-key-7391\"\n")
		cfg, err := load(dir, absent, absent)
		if err != nil || cfg == nil {
			t.Fatalf("disabled external_lookup must not validate or fail on timeout: %v", err)
		}
		if cfg.ExternalLookup.Enabled {
			t.Fatal("external_lookup must remain disabled")
		}
	})

	t.Run("enabled_valid", func(t *testing.T) {
		assertExternalLookupEnabledValid(t)
	})

	for _, tc := range []struct {
		name    string
		section string
		stage   LoadStage
		key     string
	}{
		{
			name:    "enabled_missing_endpoint",
			section: "\n[external_lookup]\nenabled = true\ntimeout = \"5s\"\napi_key = \"private-api-key-7391\"\n",
			stage:   StageValidate,
			key:     "external_lookup.endpoint",
		},
		{
			name:    "enabled_missing_timeout",
			section: "\n[external_lookup]\nenabled = true\nendpoint = \"http://127.0.0.1:7000\"\napi_key = \"private-api-key-7391\"\n",
			stage:   StageValidate,
			key:     "external_lookup.timeout",
		},
		{
			name:    "enabled_zero_timeout",
			section: "\n[external_lookup]\nenabled = true\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"0s\"\napi_key = \"private-api-key-7391\"\n",
			stage:   StageValidate,
			key:     "external_lookup.timeout",
		},
		{
			name:    "enabled_negative_timeout",
			section: "\n[external_lookup]\nenabled = true\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"-1s\"\napi_key = \"private-api-key-7391\"\n",
			stage:   StageValidate,
			key:     "external_lookup.timeout",
		},
		{
			name:    "enabled_invalid_timeout_format",
			section: "\n[external_lookup]\nenabled = true\nendpoint = \"http://127.0.0.1:7000\"\ntimeout = \"private-bad-duration-7391\"\napi_key = \"private-api-key-7391\"\n",
			stage:   StageDecode,
			key:     "external_lookup.timeout",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig+tc.section)
			cfg, err := load(dir, absent, absent)
			_ = requireValidationLoadError(t, cfg, err, LoadError{
				Stage: tc.stage, Source: filepath.Join(dir, "config.toml"), Key: tc.key,
			}, "private-api-key-7391", "private-bad-duration-7391")
		})
	}
}

func assertExternalLookupEnabledValid(t *testing.T) {
	t.Helper()
	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, validationConfig+`
[external_lookup]
enabled = true
provider = "openserp"
endpoint = "http://127.0.0.1:7000"
timeout = "5s"
api_key = "private-api-key-7391"
`)
	cfg, err := load(dir, absent, absent)
	if err != nil || cfg == nil {
		t.Fatalf("valid enabled external_lookup must load: %v", err)
	}
	if !cfg.ExternalLookup.Enabled || cfg.ExternalLookup.Provider != "openserp" || cfg.ExternalLookup.Endpoint != "http://127.0.0.1:7000" || cfg.ExternalLookup.Timeout != 5*time.Second || cfg.ExternalLookup.APIKey != "private-api-key-7391" {
		t.Fatalf("unexpected external_lookup settings: %#v", cfg.ExternalLookup)
	}
}

func TestLoadEmbeddedDefaultsAndExampleRedaction(t *testing.T) {
	sourceEnvironment(t)
	absent := t.TempDir()
	cfg, err := load(absent, absent, absent)
	if err != nil || cfg == nil {
		t.Fatal("embedded configuration must be usable")
	}
	if cfg.AnimeProcessing.Strategy != domain.StrategyFlatRename || cfg.AnimeProcessing.RemuxTag != "zamazano" {
		t.Fatalf("embedded anime processing values do not match defaults: %#v", cfg.AnimeProcessing)
	}
	if cfg.Redownload.Strategy != domain.RedownloadManual {
		t.Fatalf("embedded redownload strategy = %q, want %q", cfg.Redownload.Strategy, domain.RedownloadManual)
	}
	if cfg.ExternalLookup.Enabled || cfg.ExternalLookup.Timeout != 5*time.Second || cfg.ExternalLookup.APIKey != "" {
		t.Fatalf("embedded external_lookup values do not match defaults: %#v", cfg.ExternalLookup)
	}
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
}

func TestLoadDurationsRemainParsedDurations(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name    string
		timeout string
		retry   string
		want    time.Duration
	}{
		{"compound", "1m30s", "1m30s", 90 * time.Second},
		{"zero", "0s", "0s", 0},
		{"negative", "-1s", "-1s", -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			fixture := validationReplace(t, `timeout = "30s"`, fmt.Sprintf("timeout = %q", tc.timeout))
			fixture = strings.Replace(fixture, `retry_delay = "1m30s"`, fmt.Sprintf("retry_delay = %q", tc.retry), 1)
			writeSource(t, dir, fixture)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatal("parseable explicitly supplied durations must be accepted")
			}
			if cfg.QBittorrent.Timeout != tc.want || cfg.QBittorrent.RetryDelay != tc.want {
				t.Fatal("duration fields must contain the explicitly parsed time.Duration values")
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

const testWebPortEnv = "WEB_PORT"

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
