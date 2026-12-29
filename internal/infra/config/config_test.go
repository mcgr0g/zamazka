package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"zamazka/internal/logger"
)

func TestLoadLoggingFromSelectedTOML(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    string
		level   string
		modules map[string]string
	}{
		{"explicit", "LoG_LeVeL_GlObAl = 'WARN'\nLOG_FILE = 'selected.log'\nLOG_LEVEL_ = 'DEBUG'\nLOG_LEVEL_WORKER = 'DEBUG'\nLOG_LEVEL_QBIT = 'ERROR'\nLOG_LEVEL_EMPTY = ''\n", "WARN", map[string]string{"worker": "DEBUG", "qbit": "ERROR", "empty": ""}},
		{"missing", "", "", map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			history := filepath.Join(t.TempDir(), "history")
			logFile := filepath.Join(history, "selected.log")
			t.Setenv("CONFIG_DIR", dir)
			t.Setenv("DATA_DIR", history)
			t.Setenv("ZAMAZKA_LOG_LEVEL_GLOBAL", "ERROR")
			t.Setenv("ZAMAZKA_LOG_FILE", "ignored.log")
			t.Setenv("ZAMAZKA_LOG_LEVEL_WORKER", "ERROR")
			keys := strings.ReplaceAll(tc.keys, "'selected.log'", fmt.Sprintf("%q", logFile))
			fixture := keys + string(defaultConfigFile)
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(fixture), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			wantFile := ""
			if tc.keys != "" {
				wantFile = logFile
			}
			if cfg.Logging.Level != tc.level || cfg.Logging.File != wantFile || !reflect.DeepEqual(cfg.Logging.ModuleLevels, tc.modules) {
				t.Fatalf("logging settings differ from selected TOML: %#v", cfg.Logging)
			}
			if _, ok := cfg.Logging.ModuleLevels["qbittorrent"]; ok {
				t.Fatal("LOG_LEVEL_QBIT must not alias qbittorrent")
			}
			if tc.keys != "" {
				assertSelectedLogRecords(t, cfg, logFile)
			}
		})
	}
}

func assertSelectedLogRecords(t *testing.T, cfg *Config, logFile string) {
	t.Helper()
	logMgr, err := logger.NewManager(cfg.Logging.Level, cfg.Logging.File, cfg.Logging.ModuleLevels)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logMgr.Close() })
	logMgr.Logger("worker").Debug("selected module")
	logMgr.Logger("ordinary").Info("filtered global")
	logMgr.Logger("ordinary").Warn("selected global")
	logMgr.Logger("qbittorrent").Warn("no alias")
	logMgr.Logger("qbit").Warn("filtered module")
	//nolint:gosec // G304: logFile создан в t.TempDir()
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 3 || !strings.Contains(string(data), "selected module") || !strings.Contains(string(data), "selected global") || !strings.Contains(string(data), "no alias") {
		t.Fatalf("unexpected selected-source log records: %s", data)
	}
}

func TestLoadLeavesHistoryDirectoryAbsent(t *testing.T) {
	dir := t.TempDir()
	history := filepath.Join(t.TempDir(), "history")
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), defaultConfigFile, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Data.Dir != history {
		t.Fatalf("history directory = %q, want %q", cfg.Data.Dir, history)
	}
	if _, err := os.Stat(history); !os.IsNotExist(err) {
		t.Fatalf("history directory must remain absent after Load: stat error = %v", err)
	}
}

func TestLoadAnimeParserExtras(t *testing.T) {
	sourceEnvironment(t)

	wantDefaultDirs := []string{
		"extra", "extras", "bonus", "bonuses", "special", "specials", "sp",
		"ncop", "nced", "creditless",
	}
	wantDefaultMarkers := []string{
		"ncop", "nced", "nc avant", "nc b-part", "creditless", "textless",
		"clean op", "clean ed", "clean opening", "clean ending",
	}

	for _, tc := range []struct {
		name        string
		toml        string
		embedded    bool
		wantHas     bool
		wantDirs    []string
		wantMarkers []string
	}{
		{
			name:        "embedded_defaults",
			embedded:    true,
			wantHas:     true,
			wantDirs:    wantDefaultDirs,
			wantMarkers: wantDefaultMarkers,
		},
		{
			name:    "absent_section_backward_compatible",
			toml:    validationConfig,
			wantHas: false,
		},
		{
			name:    "explicit_empty_lists_preserved",
			toml:    validationConfig + "\n[anime_parser.extras]\ndirectories = []\nmarkers = []\n",
			wantHas: true,
		},
		{
			name:    "explicit_empty_table_preserved",
			toml:    validationConfig + "\n[anime_parser.extras]\n",
			wantHas: true,
		},
		{
			name:        "explicit_custom_values_without_merging_defaults",
			toml:        validationConfig + "\n[anime_parser.extras]\ndirectories = [\"omake\"]\nmarkers = [\"tokuten\", \"pv\"]\n",
			wantHas:     true,
			wantDirs:    []string{"omake"},
			wantMarkers: []string{"tokuten", "pv"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertAnimeExtrasLoad(t, tc.toml, tc.embedded, tc.wantHas, tc.wantDirs, tc.wantMarkers)
		})
	}

	t.Run("invalid_extras_type_reports_decode_key", func(t *testing.T) {
		dir, absent := t.TempDir(), t.TempDir()
		writeSource(t, dir, validationConfig+"\n[anime_parser.extras]\ndirectories = {bad = \"private-bad-extras-7391\"}\n")
		cfg, err := load(dir, absent, absent)
		_ = requireValidationLoadError(t, cfg, err, LoadError{
			Stage: StageDecode, Source: filepath.Join(dir, "config.toml"), Key: "anime_parser.extras.directories",
		}, "private-bad-extras-7391")
	})
}

func assertAnimeExtrasLoad(t *testing.T, toml string, embedded, wantHas bool, wantDirs, wantMarkers []string) {
	t.Helper()
	dir, absent := t.TempDir(), t.TempDir()
	if !embedded {
		writeSource(t, dir, toml)
	}
	cfg, err := load(dir, absent, absent)
	if err != nil || cfg == nil {
		t.Fatalf("config must load: %v", err)
	}
	if cfg.Anime.HasExtras != wantHas {
		t.Fatalf("HasExtras = %t, want %t", cfg.Anime.HasExtras, wantHas)
	}
	if len(wantDirs) == 0 {
		if len(cfg.Anime.Extras.Directories) != 0 {
			t.Fatalf("directories = %#v, want empty", cfg.Anime.Extras.Directories)
		}
	} else if !reflect.DeepEqual(cfg.Anime.Extras.Directories, wantDirs) {
		t.Fatalf("directories = %#v, want %#v", cfg.Anime.Extras.Directories, wantDirs)
	}
	if len(wantMarkers) == 0 {
		if len(cfg.Anime.Extras.Markers) != 0 {
			t.Fatalf("markers = %#v, want empty", cfg.Anime.Extras.Markers)
		}
	} else if !reflect.DeepEqual(cfg.Anime.Extras.Markers, wantMarkers) {
		t.Fatalf("markers = %#v, want %#v", cfg.Anime.Extras.Markers, wantMarkers)
	}
}

func TestWriteExamplePreservesCommentsAndRedactsCredentials(t *testing.T) {
	sourceEnvironment(t)

	defaultParsed, err := decodeTOML(defaultConfigFile, EmbeddedSource)
	if err != nil {
		t.Fatalf("embedded config must parse: %v", err)
	}
	embeddedPassword := defaultParsed.GetString("qbittorrent.password")
	if embeddedPassword == "" || embeddedPassword == examplePlaceholder {
		t.Fatalf("embedded password must be non-empty placeholder candidate, got %q", embeddedPassword)
	}

	var buf strings.Builder
	if err = WriteExample(&buf); err != nil {
		t.Fatalf("WriteExample failed: %v", err)
	}
	example := buf.String()
	assertExampleCommentsAndSections(t, example, embeddedPassword)

	parsed, err := decodeTOML([]byte(example), EmbeddedSource)
	if err != nil {
		t.Fatalf("example output must parse with decodeTOML: %v", err)
	}
	assertExampleCredentialsAndLanguage(t, example, parsed.GetString("qbittorrent.username"), parsed.GetString("qbittorrent.password"), parsed.GetString("external_lookup.api_key"), parsed.GetString("external_lookup.language"))

	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, example)
	cfg, err := load(dir, absent, absent)
	if err != nil || cfg == nil {
		t.Fatalf("example output must load cleanly: %v", err)
	}
	assertExampleCredentialsAndLanguage(t, example, cfg.QBittorrent.Username, cfg.QBittorrent.Password, cfg.ExternalLookup.APIKey, cfg.ExternalLookup.Language)
}

func assertExampleCredentialsAndLanguage(t *testing.T, example, user, pass, key, lang string) {
	t.Helper()
	if !strings.Contains(example, `language = ""`) && !strings.Contains(example, `language = ''`) {
		t.Fatalf("example output must include language default:\n%s", example)
	}
	if user != examplePlaceholder || pass != examplePlaceholder || key != "" || lang != "" {
		t.Fatalf("example credentials/language mismatch: user=%q pass=%q key=%q lang=%q", user, pass, key, lang)
	}
}

func assertExampleCommentsAndSections(t *testing.T, example, embeddedPassword string) {
	t.Helper()
	if strings.Contains(string(defaultConfigFile), "[log]") || strings.Contains(example, "[log]") {
		t.Fatalf("dead [log] section must be removed from config.toml and example output")
	}
	if strings.Contains(example, embeddedPassword) {
		t.Fatalf("example output must not contain embedded password")
	}
	for _, comment := range []string{
		"# таймаут одного запроса",
		"# попытки для критичных операций (UI-запросы)",
		"# Строгое разделение расширений по бизнес-ролям",
		"# СТРАТЕГИИ ДЛЯ СЕРИАЛОВ",
		"# СТРАТЕГИИ ДЛЯ КИНО",
		"# СТРАТЕГИИ ДЛЯ АНИМЕ (СЛОЖНЫЙ КОНВЕЙЕР)",
	} {
		if !strings.Contains(example, comment) {
			t.Fatalf("example output must preserve comment %q", comment)
		}
	}
	prevIdx := -1
	for _, section := range []string{
		"[data]", "[qbittorrent]", "[web]", "[anime_processing]",
		"[redownload]", "[external_lookup]", "[name_parser]",
		"[[serial_parser.strategies]]", "[[kino_parser.strategies]]",
		"[[anime_parser.strategies]]", "[anime_parser.extras]",
	} {
		idx := strings.Index(example, section)
		if idx <= prevIdx {
			t.Fatalf("section %q is missing or out of order in example output", section)
		}
		prevIdx = idx
	}
}

func TestRenderExampleClearsNonEmptyAPIKeyAndKeepsInlineComments(t *testing.T) {
	input := `[qbittorrent]
username = "secret-user" # qbit user
password = "secret\"pass" # qbit pass

[external_lookup]
enabled = true
api_key = "secret-api-key-123" # lookup key
`
	out, err := renderExample([]byte(input))
	if err != nil {
		t.Fatalf("renderExample failed: %v", err)
	}
	text := string(out)
	for _, secret := range []string{"secret-user", `secret\"pass`, "secret-api-key-123"} {
		if strings.Contains(text, secret) {
			t.Fatalf("renderExample leaked secret %q:\n%s", secret, text)
		}
	}
	for _, want := range []string{
		`username = "CHANGE_ME" # qbit user`,
		`password = "CHANGE_ME" # qbit pass`,
		`api_key = "" # lookup key`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("renderExample missing %q in:\n%s", want, text)
		}
	}
}

func TestLoadValidatesOrphanScanMin(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name    string
		value   int
		wantErr bool
	}{
		{"zero_disables_schedule", 0, false},
		{"positive_interval", 10, false},
		{"negative_rejected", -1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("CONFIG_DIR", dir)
			fixture := strings.Replace(string(defaultConfigFile), "orphan_scan_min = 10", fmt.Sprintf("orphan_scan_min = %d", tc.value), 1)
			writeSource(t, dir, fixture)

			cfg, err := Load()
			if tc.wantErr {
				got := requireValidationLoadError(t, cfg, err, LoadError{
					Stage: StageValidate, Source: filepath.Join(dir, "config.toml"), Key: "data.orphan_scan_min",
				})
				if !errors.Is(got, errNonNegativeMinutes) {
					t.Fatalf("expected errNonNegativeMinutes, got %v", got.Err)
				}
				return
			}
			if err != nil || cfg == nil {
				t.Fatalf("expected valid config for orphan_scan_min=%d, got err=%v", tc.value, err)
			}
			if cfg.Data.OrphanScanMin != tc.value {
				t.Fatalf("cfg.Data.OrphanScanMin = %d, want %d", cfg.Data.OrphanScanMin, tc.value)
			}
		})
	}
}
