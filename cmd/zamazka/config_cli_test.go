package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/viper"

	"zamazka/internal/infra/config"
	"zamazka/internal/infra/db"
)

const (
	cliFilePassword = "cli-file-password-private-7391"
	cliEnvPassword  = "cli-env-password-private-8264"
)

func TestRunCommandExampleAndInvalidFile(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	fixture := newCLIConfigFixture(t, server.URL, true)
	const testPlaceholder = "CHANGE_ME"
	var example []byte
	t.Run("example bypasses unusable file and environment", func(t *testing.T) {
		t.Setenv("WEB_PORT", "private-invalid-port-for-example")
		var stdout bytes.Buffer
		err := runCommand(t.Context(), []string{"--example-config"}, &stdout)
		assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword, os.Getenv("WEB_PORT"))
		if err != nil {
			t.Fatal("example command must succeed despite the unusable file and environment")
		}
		example = append([]byte(nil), stdout.Bytes()...)
		assertCLIExampleOutput(t, example, fixture.defaults, testPlaceholder)
		fixture.assertUnchanged(t)
		fixture.assertNoRuntimeFiles(t)
		if requests.Load() != 0 {
			t.Fatal("example command must not contact qBittorrent")
		}
	})

	t.Run("ordinary launch explains manual update", func(t *testing.T) {
		var stdout bytes.Buffer
		err := runCommand(t.Context(), nil, &stdout)
		assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword)
		assertCLILoadError(t, err, config.StageValidate, fixture.path, "anime_processing.remux_tag")
		assertCLIContains(t, err.Error(), "required", "update", "zamazka --example-config")
		if stdout.Len() != 0 {
			t.Fatal("ordinary configuration failure must not write to stdout")
		}
		fixture.assertUnchanged(t)
		fixture.assertNoRuntimeFiles(t)
		if requests.Load() != 0 {
			t.Fatal("ordinary launch with unusable settings must not contact qBittorrent")
		}
	})

	if len(example) == 0 {
		t.Fatal("example command did not provide TOML to validate")
	}
	// Validate the actual output with the production loader, without letting
	// environment overrides repair missing or unusable example settings.
	exampleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(exampleDir, "config.toml"), example, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", exampleDir)
	for _, name := range []string{
		"DATA_DIR", "WEB_HOST", "WEB_PORT", "WEB_BASE_PATH",
		"QBIT_ADDRESS", "QBIT_SSL_IGNORE", "QBIT_USERNAME", "QBIT_PASSWORD",
		"QBIT_CATEGORY_SERIES_PENDING", "QBIT_CATEGORY_SERIES_ENRICHED",
		"QBIT_CATEGORY_MOVIE_PENDING", "QBIT_CATEGORY_MOVIE_ENRICHED",
		"QBIT_CATEGORY_ANIME_PENDING", "QBIT_CATEGORY_ANIME_ENRICHED",
		"ANIME_STRATEGY", "ANIME_REMUX_TAG",
	} {
		t.Setenv(name, "")
	}
	cfg, err := config.Load()
	assertCLINoSecrets(t, "", err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword)
	if err != nil || cfg == nil {
		t.Fatal("example output must be usable without environment overrides")
	}
	if cfg.QBittorrent.Username != testPlaceholder || cfg.QBittorrent.Password != testPlaceholder || cfg.ExternalLookup.APIKey != "" {
		t.Fatal("loaded example must preserve redacted credentials")
	}
}

func assertCLIExampleOutput(t *testing.T, example, defaults []byte, placeholder string) {
	t.Helper()
	actual := parseCLITOML(t, example)
	if actual.GetString("qbittorrent.username") != placeholder {
		t.Fatal("example must replace the qBittorrent username with CHANGE_ME")
	}
	if actual.GetString("qbittorrent.password") != placeholder {
		t.Fatal("example must replace the qBittorrent password with CHANGE_ME")
	}
	if actual.GetString("external_lookup.api_key") != "" {
		t.Fatal("example must keep external_lookup.api_key empty")
	}
	if !strings.Contains(string(example), "# таймаут одного запроса") {
		t.Fatal("example must preserve comments from embedded config.toml")
	}
	if strings.Contains(string(example), "[log]") {
		t.Fatal("example must not include removed [log] section")
	}
	expected := parseCLITOML(t, defaults)
	expected.Set("qbittorrent.username", placeholder)
	expected.Set("qbittorrent.password", placeholder)
	expected.Set("external_lookup.api_key", "")
	if !reflect.DeepEqual(actual.AllSettings(), expected.AllSettings()) {
		t.Fatal("stdout must contain only the complete embedded example with credentials redacted")
	}
}

func TestRunCommandHelpAndUnexpectedArgs(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	fixture := newCLIConfigFixture(t, server.URL, true)

	for _, flag := range []string{"--help", "-h"} {
		t.Run("help/"+flag, func(t *testing.T) {
			var stdout bytes.Buffer
			err := runCommand(t.Context(), []string{flag}, &stdout)
			if err != nil {
				t.Fatalf("%s must succeed: %v", flag, err)
			}
			assertCLIContains(t, stdout.String(), "Usage: zamazka", "--example-config", "--help")
			fixture.assertUnchanged(t)
			fixture.assertNoRuntimeFiles(t)
			if requests.Load() != 0 {
				t.Fatalf("%s must not contact qBittorrent", flag)
			}
		})
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown_flag", []string{"--unknown"}},
		{"typo_example", []string{"--example-confg"}},
		{"extra_arg_after_example", []string{"--example-config", "extra"}},
		{"positional_arg", []string{"start"}},
	} {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := runCommand(t.Context(), tc.args, &stdout)
			if err == nil {
				t.Fatalf("%s must fail", tc.name)
			}
			assertCLIContains(t, err.Error(), "Usage: zamazka", "--example-config", "--help")
			if stdout.Len() != 0 {
				t.Fatalf("%s must not write to stdout", tc.name)
			}
			fixture.assertUnchanged(t)
			fixture.assertNoRuntimeFiles(t)
			if requests.Load() != 0 {
				t.Fatalf("%s must not contact qBittorrent", tc.name)
			}
		})
	}
}

func TestRunCommandOutOfRangeWebPort(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	for _, port := range []string{"0", "99999"} {
		t.Run("WEB_PORT="+port, func(t *testing.T) {
			fixture := newCLIConfigFixture(t, server.URL, false)
			t.Setenv("WEB_PORT", port)

			var stdout bytes.Buffer
			err := runCommand(t.Context(), nil, &stdout)
			assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword, port)
			assertCLILoadError(t, err, config.StageValidate, "WEB_PORT", "web.port")
			assertCLIContains(t, err.Error(), "WEB_PORT", "between 1 and 65535", "correct or unset")
			assertCLINoUpdate(t, err.Error()+stdout.String())
			if stdout.Len() != 0 {
				t.Fatal("environment error must not write to stdout")
			}
			fixture.assertUnchanged(t)
			fixture.assertNoRuntimeFiles(t)
			if requests.Load() != 0 {
				t.Fatal("environment error must stop before contacting qBittorrent")
			}
		})
	}
}

func TestRunCommandConfigAccessError(t *testing.T) {
	for _, kind := range []string{"broken symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusForbidden)
			}))
			defer server.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			if kind == "broken symlink" {
				if err := os.Symlink(filepath.Join(dir, "missing.toml"), path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			history := filepath.Join(dir, "history")
			setCLIEnvironment(t, dir, history, server.URL)

			var stdout bytes.Buffer
			err = runCommand(t.Context(), nil, &stdout)
			assertCLINoSecrets(t, stdout.String(), err, cliEnvPassword)
			assertCLILoadError(t, err, config.StageRead, path, "")
			assertCLIContains(t, err.Error(), "check", "path", "permissions")
			assertCLINoUpdate(t, err.Error()+stdout.String())
			if stdout.Len() != 0 {
				t.Fatal("configuration access error must not write to stdout")
			}
			after, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("configuration access error must leave the selected source unchanged")
			}
			if kind == "broken symlink" {
				target, err := os.Readlink(path)
				if err != nil || target != filepath.Join(dir, "missing.toml") {
					t.Fatal("configuration access error must not replace or retarget the symlink")
				}
			}
			assertCLIPathAbsent(t, history)
			if requests.Load() != 0 {
				t.Fatal("configuration access error must not contact qBittorrent")
			}
		})
	}
}

func TestRunCommandInvalidWebPort(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	const invalidPort = "private-invalid-web-port-4927"
	t.Setenv("WEB_PORT", invalidPort)

	var stdout bytes.Buffer
	err := runCommand(t.Context(), nil, &stdout)
	assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword, invalidPort)
	assertCLILoadError(t, err, config.StageDecode, "WEB_PORT", "web.port")
	assertCLIContains(t, err.Error(), "WEB_PORT", "integer", "correct or unset")
	assertCLINoUpdate(t, err.Error()+stdout.String())
	if stdout.Len() != 0 {
		t.Fatal("environment error must not write to stdout")
	}
	fixture.assertUnchanged(t)
	fixture.assertNoRuntimeFiles(t)
	if requests.Load() != 0 {
		t.Fatal("environment error must stop before contacting qBittorrent")
	}
}

func TestRunCommandInvalidWebHost(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	const invalidHost = "private-invalid-web-host-4927:20260"
	t.Setenv("WEB_HOST", invalidHost)

	var stdout bytes.Buffer
	err := runCommand(t.Context(), nil, &stdout)
	assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword, invalidHost)
	assertCLILoadError(t, err, config.StageValidate, "WEB_HOST", "web.host")
	assertCLIContains(t, err.Error(), "WEB_HOST", "web.host", "correct or unset")
	assertCLINoUpdate(t, err.Error()+stdout.String())
	if stdout.Len() != 0 {
		t.Fatal("environment error must not write to stdout")
	}
	fixture.assertUnchanged(t)
	fixture.assertNoRuntimeFiles(t)
	if requests.Load() != 0 {
		t.Fatal("environment error must stop before contacting qBittorrent")
	}
}

func TestStartupConfigErrorEnvHints(t *testing.T) {
	for _, envName := range []string{
		"DATA_DIR", "WEB_HOST", "WEB_PORT", "WEB_BASE_PATH",
		"QBIT_ADDRESS", "QBIT_SSL_IGNORE", "QBIT_USERNAME", "QBIT_PASSWORD",
		"QBIT_CATEGORY_SERIES_PENDING", "QBIT_CATEGORY_SERIES_ENRICHED",
		"QBIT_CATEGORY_MOVIE_PENDING", "QBIT_CATEGORY_MOVIE_ENRICHED",
		"QBIT_CATEGORY_ANIME_PENDING", "QBIT_CATEGORY_ANIME_ENRICHED",
		"ANIME_STRATEGY", "ANIME_REMUX_TAG",
		"EXT_LOOKUP_ENABLED", "EXT_LOOKUP_PROVIDER", "EXT_LOOKUP_ENDPOINT",
		"EXT_LOOKUP_TIMEOUT", "EXT_LOOKUP_LANGUAGE",
	} {
		t.Run(envName, func(t *testing.T) {
			err := startupConfigError(&config.LoadError{
				Stage:  config.StageValidate,
				Source: envName,
				Key:    "test.key",
				Err:    errors.New("secret-value-7391"),
			})
			assertCLINoSecrets(t, "", err, "secret-value-7391")
			assertCLIContains(t, err.Error(), envName, "; correct or unset the environment variable")
			assertCLINoUpdate(t, err.Error())
		})
	}
}

func TestRunCommandInvalidSSLIgnore(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	const invalidBool = "private-invalid-ssl-ignore-4927"
	t.Setenv("QBIT_SSL_IGNORE", invalidBool)

	var stdout bytes.Buffer
	err := runCommand(t.Context(), nil, &stdout)
	assertCLINoSecrets(t, stdout.String(), err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword, invalidBool)
	assertCLILoadError(t, err, config.StageDecode, "QBIT_SSL_IGNORE", "qbittorrent.ssl_ignore")
	assertCLIContains(t, err.Error(), "QBIT_SSL_IGNORE", "boolean", "correct or unset")
	assertCLINoUpdate(t, err.Error()+stdout.String())
	if stdout.Len() != 0 {
		t.Fatal("environment error must not write to stdout")
	}
	fixture.assertUnchanged(t)
	fixture.assertNoRuntimeFiles(t)
	if requests.Load() != 0 {
		t.Fatal("environment error must stop before contacting qBittorrent")
	}
}

func TestRunCommandValidFileDoesNotRequireUpdate(t *testing.T) {
	var requests atomic.Int32
	historyCheck := make(chan error, 1)
	history := filepath.Join(t.TempDir(), "history")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/auth/login" {
			t.Errorf("unexpected startup request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if requests.Add(1) == 1 {
			historyCheck <- checkStartupHistory(r.Context(), history)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	fixture := newCLIConfigFixture(t, server.URL, false)
	t.Setenv("DATA_DIR", history)

	var stdout bytes.Buffer
	err, logs := observeRunLog(t, fixture.log, "application ready", func(ctx context.Context) error {
		return runCommand(ctx, nil, &stdout)
	})
	assertCLINoSecrets(t, stdout.String()+logs, err, fixture.embeddedPassword, cliFilePassword, cliEnvPassword)
	if err != nil {
		t.Fatalf("valid configuration must remain usable after authentication refusal and stop cleanly: %v", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("ordinary startup must attempt login exactly once, got %d", requests.Load())
	}
	if histErr := <-historyCheck; histErr != nil {
		t.Fatalf("history must support reading and writing before login: %v", histErr)
	}
	assertCLIContains(t, logs, "qBittorrent authentication failed", "application ready", "shutting down gracefully")
	assertCLINoUpdate(t, logs+stdout.String())
	if stdout.Len() != 0 {
		t.Fatal("ordinary launch must not print a configuration example")
	}
	fixture.assertUnchanged(t)
	store, err := db.New(history, startupTestLogger(io.Discard))
	if err != nil {
		t.Fatalf("history must remain available after shutdown: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

type cliConfigFixture struct {
	path             string
	history          string
	log              string
	contents         []byte
	before           os.FileInfo
	defaults         []byte
	embeddedPassword string
}

func newCLIConfigFixture(t *testing.T, address string, missingRequiredKey bool) cliConfigFixture {
	t.Helper()
	defaults, err := os.ReadFile("../../internal/infra/config/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	embeddedPassword := parseCLITOML(t, defaults).GetString("qbittorrent.password")
	if embeddedPassword == "" || embeddedPassword == "CHANGE_ME" {
		t.Fatal("fixture must identify a non-placeholder embedded password to check for disclosure")
	}
	dir := t.TempDir()
	history := filepath.Join(dir, "history")
	logPath := filepath.Join(dir, "logs", "app.log")
	contents := string(defaults)
	passwordLine := "password = " + strconv.Quote(embeddedPassword)
	if strings.Count(contents, passwordLine) != 1 {
		t.Fatal("fixture must contain exactly one embedded password setting")
	}
	contents = strings.Replace(contents, passwordLine, "password = "+strconv.Quote(cliFilePassword), 1)
	if missingRequiredKey {
		const remuxTagLine = "remux_tag = \"zamazano\"\n"
		if strings.Count(contents, remuxTagLine) != 1 {
			t.Fatal("fixture must contain exactly one anime remux tag setting")
		}
		contents = strings.Replace(contents, remuxTagLine, "", 1)
	}
	contents = fmt.Sprintf("LOG_FILE = %q\n", logPath) + contents
	parseCLITOML(t, []byte(contents))
	path := filepath.Join(dir, "config.toml")
	//nolint:gosec // G703: тестовый файл в t.TempDir()
	if writeErr := os.WriteFile(path, []byte(contents), 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	setCLIEnvironment(t, dir, history, address)
	return cliConfigFixture{
		path:             path,
		history:          history,
		log:              logPath,
		contents:         []byte(contents),
		before:           before,
		defaults:         defaults,
		embeddedPassword: embeddedPassword,
	}
}

func setCLIEnvironment(t *testing.T, dir, history, address string) {
	t.Helper()
	t.Setenv("CONFIG_DIR", dir)
	t.Setenv("DATA_DIR", history)
	t.Setenv("WEB_HOST", "")
	t.Setenv("WEB_PORT", "")
	t.Setenv("WEB_BASE_PATH", "")
	t.Setenv("QBIT_ADDRESS", address)
	t.Setenv("QBIT_SSL_IGNORE", "")
	t.Setenv("QBIT_USERNAME", "cli-test-user")
	t.Setenv("QBIT_PASSWORD", cliEnvPassword)
	t.Setenv("QBIT_CATEGORY_SERIES_PENDING", "")
	t.Setenv("QBIT_CATEGORY_SERIES_ENRICHED", "")
	t.Setenv("QBIT_CATEGORY_MOVIE_PENDING", "")
	t.Setenv("QBIT_CATEGORY_MOVIE_ENRICHED", "")
	t.Setenv("QBIT_CATEGORY_ANIME_PENDING", "")
	t.Setenv("QBIT_CATEGORY_ANIME_ENRICHED", "")
	t.Setenv("ANIME_STRATEGY", "")
	t.Setenv("ANIME_REMUX_TAG", "")
}

func parseCLITOML(t *testing.T, contents []byte) *viper.Viper {
	t.Helper()
	v := viper.New()
	v.SetConfigType("toml")
	if err := v.ReadConfig(bytes.NewReader(contents)); err != nil {
		t.Fatal("configuration output or fixture must contain only valid TOML")
	}
	return v
}

func (f *cliConfigFixture) assertUnchanged(t *testing.T) {
	t.Helper()
	contents, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(contents, f.contents) || !os.SameFile(f.before, after) || f.before.Mode() != after.Mode() || !f.before.ModTime().Equal(after.ModTime()) {
		t.Fatal("command must not rewrite, replace, or change permissions of the user's configuration")
	}
}

func (f *cliConfigFixture) assertNoRuntimeFiles(t *testing.T) {
	t.Helper()
	assertCLIPathAbsent(t, f.history)
	assertCLIPathAbsent(t, filepath.Dir(f.log))
}

func assertCLIPathAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("command must not create history or log paths before usable settings are loaded")
	}
}

func assertCLILoadError(t *testing.T, err error, stage config.LoadStage, source, key string) {
	t.Helper()
	var loadErr *config.LoadError
	if !errors.As(err, &loadErr) {
		t.Fatal("command must preserve the structured configuration error")
	}
	if loadErr.Stage != stage || loadErr.Source != source || loadErr.Key != key {
		t.Fatal("command must preserve the configuration error's stage, source, and known key")
	}
	assertCLIContains(t, err.Error(), source)
	if key != "" {
		assertCLIContains(t, err.Error(), key)
	}
}

func assertCLIContains(t *testing.T, message string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(message, fragment) {
			t.Fatalf("diagnostic must include %q (message omitted to protect secrets)", fragment)
		}
	}
}

func assertCLINoUpdate(t *testing.T, message string) {
	t.Helper()
	if strings.Contains(strings.ToLower(message), "update") || strings.Contains(message, "--example-config") {
		t.Fatal("diagnostic must not suggest updating the configuration or obtaining an example")
	}
}

func assertCLINoSecrets(t *testing.T, stdout string, err error, secrets ...string) {
	t.Helper()
	message := stdout
	if err != nil {
		message += err.Error()
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(message, secret) {
			t.Fatal("command disclosed a secret or invalid environment value; output intentionally omitted")
		}
	}
}
