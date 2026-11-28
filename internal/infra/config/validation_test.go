package config

import (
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
target_dir = "./private-anime"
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
	{"anime_processing.target_dir", `target_dir = "./private-anime"`, `target_dir = ""`},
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
	return got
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
				requireValidationLoadError(t, cfg, err, LoadError{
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
		{"anime_target_type", "anime_processing.target_dir", `target_dir = "./private-anime"`, `target_dir = {private_field = "private-invalid-input-7391"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, tc.line, tc.replacement))
			cfg, err := load(dir, absent, absent)
			requireValidationLoadError(t, cfg, err, LoadError{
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
	requireValidationLoadError(t, cfg, err, LoadError{Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: "web.port"}, marker)
}

func TestLoadRejectsUnknownAnimeProcessingStrategy(t *testing.T) {
	sourceEnvironment(t)
	for _, strategy := range []string{"private-unsupported-strategy-7391", "flat-rename"} {
		t.Run(strconv.Itoa(len(strategy)), func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationReplace(t, `strategy = "flat_rename"`, fmt.Sprintf("strategy = %q", strategy)))
			cfg, err := load(dir, absent, absent)
			requireValidationLoadError(t, cfg, err, LoadError{
				Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "anime_processing.strategy",
			}, strategy)
		})
	}
}

func TestLoadAnimeProcessingStrategiesDoNotRequireOrCreateDirectories(t *testing.T) {
	sourceEnvironment(t)
	for _, strategy := range []domain.AnimeStrategy{domain.StrategyFlatRename, domain.StrategyRemux} {
		for _, relative := range []bool{false, true} {
			t.Run(string(strategy)+"/relative="+strconv.FormatBool(relative), func(t *testing.T) {
				root, absent := t.TempDir(), t.TempDir()
				t.Chdir(root)
				dir := filepath.Join(root, "settings")
				history := filepath.Join(root, "history", "not-created")
				target := filepath.Join(root, "ready", "anime")
				if relative {
					target = "./ready/anime"
				}
				fixture := validationReplace(t, `strategy = "flat_rename"`, fmt.Sprintf("strategy = %q", strategy))
				fixture = strings.Replace(fixture, `target_dir = "./private-anime"`, fmt.Sprintf("target_dir = %q", target), 1)
				fixture = strings.Replace(fixture, `dir = "./private-history"`, fmt.Sprintf("dir = %q", history), 1)
				writeSource(t, dir, fixture)
				cfg, err := load(dir, absent, absent)
				if err != nil || cfg == nil {
					t.Fatal("both anime processing modes must load with a nonexistent target directory")
				}
				if cfg.AnimeProcessing.Strategy != strategy || cfg.AnimeProcessing.TargetDir != target {
					t.Fatal("anime processing settings were not preserved")
				}
				if cfg.Validate() != nil {
					t.Fatal("the retained startup validation must accept a successfully loaded configuration")
				}
				for _, path := range []string{history, target} {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("loading configuration must not create history or anime directories")
					}
				}
			})
		}
	}
}

func TestLoadEmbeddedAnimeProcessingDefaults(t *testing.T) {
	sourceEnvironment(t)
	absent := t.TempDir()
	cfg, err := load(absent, absent, absent)
	if err != nil || cfg == nil {
		t.Fatal("embedded configuration must be usable")
	}
	if cfg.AnimeProcessing.Strategy != domain.StrategyFlatRename || cfg.AnimeProcessing.TargetDir != "./media/anime" {
		t.Fatal("embedded anime processing values do not match the schema defaults")
	}
	if cfg.Validate() != nil {
		t.Fatal("embedded settings must pass the retained startup validation")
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
		{"port", "web.port", `port = 20260`, `port = "private-invalid-port-7391"`, "WEB_PORT", "23456", func(c *Config) string { return strconv.Itoa(c.Web.Port) }},
	} {
		for _, state := range []string{"missing", "invalid"} {
			if tc.env == "WEB_PORT" && state == "missing" {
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
				if tc.env == "WEB_PORT" {
					want.Stage = StageDecode
				}
				cfg, err := load(dir, absent, absent)
				requireValidationLoadError(t, cfg, err, want, "private-invalid-port-7391")
				t.Setenv(tc.env, tc.value)
				cfg, err = load(dir, absent, absent)
				if err != nil || cfg == nil {
					t.Fatal("supported environment override must repair the otherwise unusable file")
				}
				if tc.get(cfg) != tc.value || cfg.Validate() != nil {
					t.Fatal("repaired settings must reach the consumer and pass startup validation")
				}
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
	requireValidationLoadError(t, cfg, err, LoadError{Stage: StageParse, Source: filepath.Join(dir, "config.toml")},
		fragment, "private_input_marker", "private-fragment-7391", "private-env-password-7391", "[qbittorrent")
}

func TestLoadInvalidEnvironmentPortPreservesOriginalCauseAndRedactsValue(t *testing.T) {
	sourceEnvironment(t)
	for _, embedded := range []bool{false, true} {
		for _, value := range []string{"private-invalid-port-7391", "999999999999999999999999999999999999999"} {
			t.Run("embedded="+strconv.FormatBool(embedded)+"/length="+strconv.Itoa(len(value)), func(t *testing.T) {
				dir, absent := t.TempDir(), t.TempDir()
				if !embedded {
					writeSource(t, dir, validationConfig)
				}
				t.Setenv("WEB_PORT", value)
				cfg, err := load(dir, absent, absent)
				got := requireValidationLoadError(t, cfg, err, LoadError{
					Stage: StageDecode, Source: "WEB_PORT", Key: "web.port",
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
	for _, source := range []string{filepath.Join(t.TempDir(), "config.toml"), EmbeddedSource, "WEB_PORT"} {
		loadErr := &LoadError{Stage: StageDecode, Source: source, Key: "web.port", Err: cause}
		wrapped := fmt.Errorf("configuration caller: %w", loadErr)
		got := requireValidationLoadError(t, nil, wrapped, LoadError{
			Stage: StageDecode, Source: source, Key: "web.port",
		}, "private-original-cause-7391", cause.Error())
		if got != loadErr || errors.Unwrap(loadErr) != cause || !errors.Is(wrapped, cause) {
			t.Fatal("LoadError must preserve identity and the exact original cause through caller wrapping")
		}
	}
}

func TestValidateRemainsEffectiveUntilStartupCutover(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name   string
		mutate func(*Config)
	}{
		{"history", func(c *Config) { c.Data.Dir = "" }},
		{"address", func(c *Config) { c.QBittorrent.Address = "" }},
		{"username", func(c *Config) { c.QBittorrent.Username = "" }},
		{"password", func(c *Config) { c.QBittorrent.Password = "" }},
		{"video", func(c *Config) { c.Extensions.Extensions.Video = nil }},
		{"series", func(c *Config) { c.Serial.Strategies = nil }},
		{"movies", func(c *Config) { c.Kino.Strategies = nil }},
		{"anime", func(c *Config) { c.Anime.Strategies = nil }},
		{"anime_strategy_empty", func(c *Config) { c.AnimeProcessing.Strategy = "" }},
		{"anime_strategy_unknown", func(c *Config) { c.AnimeProcessing.Strategy = domain.AnimeStrategy("private-invalid-strategy-7391") }},
		{"anime_target", func(c *Config) { c.AnimeProcessing.TargetDir = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, validationConfig)
			cfg, err := load(dir, absent, absent)
			if err != nil || cfg == nil {
				t.Fatal("valid fixture must load before exercising retained startup validation")
			}
			tc.mutate(cfg)
			if cfg.Validate() == nil {
				t.Fatal("the retained startup validation must reject an unusable configuration")
			}
		})
	}
}
