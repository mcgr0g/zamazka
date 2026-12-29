package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testDefaultRemuxTag = "zamazano"

var sourceOverrideNames = []string{
	"DATA_DIR",
	"WEB_HOST",
	"WEB_PORT",
	"WEB_BASE_PATH",
	"QBIT_ADDRESS",
	"QBIT_SSL_IGNORE",
	"QBIT_USERNAME",
	"QBIT_PASSWORD",
	"QBIT_CATEGORY_SERIES_PENDING",
	"QBIT_CATEGORY_SERIES_ENRICHED",
	"QBIT_CATEGORY_MOVIE_PENDING",
	"QBIT_CATEGORY_MOVIE_ENRICHED",
	"QBIT_CATEGORY_ANIME_PENDING",
	"QBIT_CATEGORY_ANIME_ENRICHED",
	"ANIME_STRATEGY",
	"ANIME_REMUX_TAG",
}

// Remove inherited settings, including unsupported names, without turning an
// absent variable into an empty one. Every mutation is restored by testing.
func sourceEnvironment(t *testing.T) {
	t.Helper()
	names := append([]string{
		"CONFIG_DIR", "QBITTORRENT_ADDRESS", "QBITTORRENT_USERNAME", "QBITTORRENT_PASSWORD",
		"QBIT_HOST", "QBIT_USER", "QBIT_PASS", "LOG_LEVEL_GLOBAL", "LOG_FILE",
		"EXT_LOOKUP_ENABLED", "EXT_LOOKUP_PROVIDER", "EXT_LOOKUP_ENDPOINT", "EXT_LOOKUP_TIMEOUT", "EXT_LOOKUP_LANGUAGE",
	}, sourceOverrideNames...)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "ZAMAZKA_") {
			names = append(names, name)
		}
	}
	for _, name := range names {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func sourceFixture(marker string) string {
	return strings.Replace(string(defaultConfigFile), `base_path = "/zamazka"`, fmt.Sprintf("base_path = %q", marker), 1)
}

func writeSource(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSourceOrder(t *testing.T) {
	sourceEnvironment(t)
	for _, tc := range []struct {
		name        string
		present     [3]bool
		noConfigDir bool
		want        string
	}{
		{"configured", [3]bool{true, true, true}, false, "/configured"},
		{"local", [3]bool{false, true, true}, false, "/local"},
		{"system", [3]bool{false, false, true}, false, "/system"},
		{"empty_config_dir", [3]bool{false, true, true}, true, "/local"},
		{"embedded", [3]bool{}, false, "/zamazka"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := [3]string{t.TempDir(), t.TempDir(), t.TempDir()}
			for i, marker := range []string{"/configured", "/local", "/system"} {
				if tc.present[i] {
					writeSource(t, dirs[i], sourceFixture(marker))
				}
				// Only config.toml is eligible, not another basename or format.
				for _, name := range []string{"config.yaml", "other.toml"} {
					if err := os.WriteFile(filepath.Join(dirs[i], name), []byte("not valid TOML ["), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.noConfigDir {
				dirs[0] = ""
			}
			cfg, err := load(dirs[0], dirs[1], dirs[2])
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Web.BasePath != tc.want {
				t.Fatalf("selected base path = %q, want %q", cfg.Web.BasePath, tc.want)
			}
		})
	}
}

func TestLoadSelectedSourceErrorsDoNotFallBack(t *testing.T) {
	sourceEnvironment(t)
	for _, kind := range []string{"malformed", "invalid_duration", "directory", "broken_symlink"} {
		t.Run(kind, func(t *testing.T) {
			dirs := [3]string{t.TempDir(), t.TempDir(), t.TempDir()}
			writeSource(t, dirs[1], sourceFixture("/lower-local"))
			writeSource(t, dirs[2], sourceFixture("/lower-system"))
			path := filepath.Join(dirs[0], "config.toml")
			switch kind {
			case "malformed":
				writeSource(t, dirs[0], "[qbittorrent\npassword = 'private-file-value'")
			case "invalid_duration":
				writeSource(t, dirs[0], strings.Replace(sourceFixture("/selected"), `timeout = "800ms"`, `timeout = "not-a-duration"`, 1))
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "broken_symlink":
				if err := os.Symlink(filepath.Join(dirs[0], "missing.toml"), path); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := load(dirs[0], dirs[1], dirs[2])
			if err == nil || cfg != nil {
				t.Fatalf("selected %s must fail without configuration: has config=%t, has error=%t", kind, cfg != nil, err != nil)
			}
		})
	}
}

func TestLoadDoesNotMergeOrLeakBetweenCalls(t *testing.T) {
	sourceEnvironment(t)
	first, second, absent := t.TempDir(), t.TempDir(), t.TempDir()
	writeSource(t, first, sourceFixture("/first-only"))
	fixture := strings.Replace(sourceFixture("/second"), "base_path = \"/second\"\n", "", 1)
	fixture = strings.Replace(fixture, `audio = ["mka", "mp3", "aac", "flac", "m4a", "ogg"]`, "", 1)
	writeSource(t, second, fixture)
	one, err := load(first, absent, absent)
	if err != nil {
		t.Fatal(err)
	}
	if one.Web.BasePath != "/first-only" || len(one.Extensions.Extensions.Audio) == 0 {
		t.Fatal("first fixture did not establish the fields used to detect leakage")
	}
	two, err := load(second, first, absent)
	if err != nil {
		t.Fatal(err)
	}
	if two.Web.BasePath != "" || len(two.Extensions.Extensions.Audio) != 0 {
		t.Fatalf("missing optional fields inherited from lower, embedded, or previous source: web=%#v, audio=%v", two.Web, two.Extensions.Extensions.Audio)
	}
	if one.Web.BasePath != "/first-only" || len(one.Extensions.Extensions.Audio) == 0 {
		t.Fatal("second load mutated the first result")
	}
}

func TestLoadSupportedEnvironment(t *testing.T) {
	for _, state := range []string{"absent", "empty", "nonempty"} {
		t.Run(state, func(t *testing.T) {
			sourceEnvironment(t)
			dir, absent := t.TempDir(), t.TempDir()
			writeSource(t, dir, `[data]
dir = "./file-history"
[web]
port = 12345
base_path = "/file"
[qbittorrent]
address = "https://file.invalid"
ssl_ignore = false
username = "file-user"
password = "file-password"
timeout = "1s"
retry_delay = "1s"
category_series_pending = "sonarr"
category_series_enriched = "series"
category_movie_pending = "radarr"
category_movie_enriched = "movie"
category_anime_pending = "ani-raw"
category_anime_enriched = "ani-ready"
[name_parser.extensions]
video = ["mkv"]
[[serial_parser.strategies]]
name = "series"
file_pattern = "%t"
[[kino_parser.strategies]]
name = "movies"
file_pattern = "%t"
[[anime_parser.strategies]]
name = "anime"
file_pattern = "%t"
[anime_processing]
strategy = "flat_rename"
remux_tag = "zamazano"
[redownload]
strategy = "manual"
`)
			want := struct {
				dataDir, webHost, webBasePath, address, user, password string
				webPort                                                int
				sslIgnore                                              bool
				seriesPending, seriesEnriched                          string
				moviePending, movieEnriched                            string
				animePending, animeEnriched                            string
				animeStrategy, animeRemuxTag                           string
			}{
				dataDir:        "./file-history",
				webHost:        "127.0.0.1",
				webPort:        12345,
				webBasePath:    "/file",
				address:        "https://file.invalid",
				sslIgnore:      false,
				user:           "file-user",
				password:       "file-password",
				seriesPending:  "sonarr",
				seriesEnriched: "series",
				moviePending:   "radarr",
				movieEnriched:  "movie",
				animePending:   "ani-raw",
				animeEnriched:  "ani-ready",
				animeStrategy:  "flat_rename",
				animeRemuxTag:  testDefaultRemuxTag,
			}
			values := []string{
				filepath.Join(t.TempDir(), "independent-history"),
				"0.0.0.0",
				"31234",
				"/custom",
				"https://environment.invalid",
				"true",
				"environment-user",
				"environment-password",
				"tv-in",
				"tv-out",
				"film-in",
				"film-out",
				"anime-in",
				"anime-out",
				"remux",
				"env-tag",
			}
			if state == "nonempty" {
				want.dataDir, want.webHost, want.webPort, want.webBasePath = values[0], values[1], 31234, values[3]
				want.address, want.sslIgnore, want.user, want.password = values[4], true, values[6], values[7]
				want.seriesPending, want.seriesEnriched = values[8], values[9]
				want.moviePending, want.movieEnriched = values[10], values[11]
				want.animePending, want.animeEnriched = values[12], values[13]
				want.animeStrategy, want.animeRemuxTag = values[14], values[15]
			}
			for i, name := range sourceOverrideNames {
				switch state {
				case "empty":
					t.Setenv(name, "")
				case "nonempty":
					t.Setenv(name, values[i])
				}
			}
			cfg, err := load(dir, absent, absent)
			if err != nil {
				t.Fatal(err)
			}
			got := struct {
				dataDir, webHost, webBasePath, address, user, password string
				webPort                                                int
				sslIgnore                                              bool
				seriesPending, seriesEnriched                          string
				moviePending, movieEnriched                            string
				animePending, animeEnriched                            string
				animeStrategy, animeRemuxTag                           string
			}{
				dataDir:        cfg.Data.Dir,
				webHost:        cfg.Web.Host,
				webPort:        cfg.Web.Port,
				webBasePath:    cfg.Web.BasePath,
				address:        cfg.QBittorrent.Address,
				sslIgnore:      cfg.QBittorrent.SSLIgnore,
				user:           cfg.QBittorrent.Username,
				password:       cfg.QBittorrent.Password,
				seriesPending:  cfg.QBittorrent.CategorySeriesPending,
				seriesEnriched: cfg.QBittorrent.CategorySeriesEnriched,
				moviePending:   cfg.QBittorrent.CategoryMoviePending,
				movieEnriched:  cfg.QBittorrent.CategoryMovieEnriched,
				animePending:   cfg.QBittorrent.CategoryAnimePending,
				animeEnriched:  cfg.QBittorrent.CategoryAnimeEnriched,
				animeStrategy:  string(cfg.AnimeProcessing.Strategy),
				animeRemuxTag:  cfg.AnimeProcessing.RemuxTag,
			}
			if got != want {
				t.Fatalf("incorrect values for %s environment: got %+v, want %+v", state, got, want)
			}
		})
	}
}

func TestLoadIgnoresUnsupportedEnvironment(t *testing.T) {
	sourceEnvironment(t)
	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, sourceFixture("/selected"))
	baseline, err := load(dir, absent, absent)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"ZAMAZKA_DATA.DIR", "ZAMAZKA_WEB.HOST", "ZAMAZKA_WEB.PORT", "ZAMAZKA_WEB.BASE_PATH",
		"ZAMAZKA_QBITTORRENT.ADDRESS", "ZAMAZKA_QBITTORRENT.USERNAME", "ZAMAZKA_QBITTORRENT.PASSWORD",
		"ZAMAZKA_QBITTORRENT.TIMEOUT", "ZAMAZKA_QBITTORRENT.SSL_IGNORE",
		"ZAMAZKA_DATA_DIR", "ZAMAZKA_WEB_HOST", "ZAMAZKA_WEB_PORT", "ZAMAZKA_WEB_BASE_PATH", "ZAMAZKA_QBIT_ADDRESS",
		"ZAMAZKA_ANIME_STRATEGY", "ZAMAZKA_ANIME_REMUX_TAG",
		"QBITTORRENT_ADDRESS", "QBITTORRENT_USERNAME", "QBITTORRENT_PASSWORD",
		"QBIT_HOST", "QBIT_USER", "QBIT_PASS", "LOG_LEVEL_GLOBAL", "LOG_FILE",
	} {
		t.Setenv(name, "unsupported-private-value")
	}
	cfg, err := load(dir, absent, absent)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, baseline) {
		t.Fatal("unsupported environment changed selected settings")
	}
}

func TestLoadInvalidEnvironmentPortIsRedacted(t *testing.T) {
	sourceEnvironment(t)
	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, sourceFixture("/selected"))
	const secret = "private-not-an-integer-7391"
	t.Setenv("WEB_PORT", secret)
	cfg, err := load(dir, absent, absent)
	if err == nil || cfg != nil {
		t.Fatalf("invalid WEB_PORT must fail without configuration: has config=%t, has error=%t", cfg != nil, err != nil)
	}
	if !strings.Contains(err.Error(), "WEB_PORT") || strings.Contains(err.Error(), secret) {
		t.Fatal("WEB_PORT error must identify the variable without its value")
	}
}

func TestLoadInvalidEnvironmentSSLIgnoreIsRedacted(t *testing.T) {
	sourceEnvironment(t)
	dir, absent := t.TempDir(), t.TempDir()
	writeSource(t, dir, sourceFixture("/selected"))
	const secret = "private-not-a-bool-7391"
	t.Setenv("QBIT_SSL_IGNORE", secret)
	cfg, err := load(dir, absent, absent)
	got := requireValidationLoadError(t, cfg, err, LoadError{
		Stage: StageDecode, Source: "QBIT_SSL_IGNORE", Key: "qbittorrent.ssl_ignore",
	}, secret)
	if !strings.Contains(got.Error(), "expected a boolean") {
		t.Fatalf("expected boolean decode reason, got %q", got.Error())
	}
}

func TestPublicLoadSelectsConfiguredAndLocalDirectories(t *testing.T) {
	sourceEnvironment(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, configured := t.TempDir(), t.TempDir()
	writeSource(t, configured, sourceFixture("/configured-public"))
	writeSource(t, filepath.Join(root, "config"), sourceFixture("/local-public"))
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct{ dir, want string }{
		{configured, "/configured-public"},
		{t.TempDir(), "/local-public"},
		{"", "/local-public"},
	} {
		t.Setenv("CONFIG_DIR", tc.dir)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Web.BasePath != tc.want {
			t.Fatalf("public Load selected base path %q, want %q", cfg.Web.BasePath, tc.want)
		}
	}
}
