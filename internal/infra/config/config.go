package config

import (
	"bytes"
	_ "embed"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"

	"zamazka/internal/domain"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

//go:embed config.toml
var defaultConfigFile []byte // Встраиваем дефолтный конфиг репозитория

const (
	minWebPort                   = 1
	maxWebPort                   = 65535
	defaultRedownloadScanMin     = 5
	dataDirEnv                   = "DATA_DIR"
	webHostEnv                   = "WEB_HOST"
	webPortEnv                   = "WEB_PORT"
	webBasePathEnv               = "WEB_BASE_PATH"
	qbitAddressEnv               = "QBIT_ADDRESS"
	qbitSSLIgnoreEnv             = "QBIT_SSL_IGNORE"
	qbitUsernameEnv              = "QBIT_USERNAME"
	qbitPasswordEnv              = "QBIT_PASSWORD"
	qbitCategorySeriesPendingEnv = "QBIT_CATEGORY_SERIES_PENDING"
	qbitCategorySeriesEnrichEnv  = "QBIT_CATEGORY_SERIES_ENRICHED"
	qbitCategoryMoviePendingEnv  = "QBIT_CATEGORY_MOVIE_PENDING"
	qbitCategoryMovieEnrichEnv   = "QBIT_CATEGORY_MOVIE_ENRICHED"
	qbitCategoryAnimePendingEnv  = "QBIT_CATEGORY_ANIME_PENDING"
	qbitCategoryAnimeEnrichEnv   = "QBIT_CATEGORY_ANIME_ENRICHED"
	animeStrategyEnv             = "ANIME_STRATEGY"
	animeRemuxTagEnv             = "ANIME_REMUX_TAG"
	extLookupEnabledEnv          = "EXT_LOOKUP_ENABLED"
	extLookupProviderEnv         = "EXT_LOOKUP_PROVIDER"
	extLookupEndpointEnv         = "EXT_LOOKUP_ENDPOINT"
	extLookupTimeoutEnv          = "EXT_LOOKUP_TIMEOUT"
	extLookupLanguageEnv         = "EXT_LOOKUP_LANGUAGE"
)

var supportedEnvSources = map[string]struct{}{
	dataDirEnv:                   {},
	webHostEnv:                   {},
	webPortEnv:                   {},
	webBasePathEnv:               {},
	qbitAddressEnv:               {},
	qbitSSLIgnoreEnv:             {},
	qbitUsernameEnv:              {},
	qbitPasswordEnv:              {},
	qbitCategorySeriesPendingEnv: {},
	qbitCategorySeriesEnrichEnv:  {},
	qbitCategoryMoviePendingEnv:  {},
	qbitCategoryMovieEnrichEnv:   {},
	qbitCategoryAnimePendingEnv:  {},
	qbitCategoryAnimeEnrichEnv:   {},
	animeStrategyEnv:             {},
	animeRemuxTagEnv:             {},
	extLookupEnabledEnv:          {},
	extLookupProviderEnv:         {},
	extLookupEndpointEnv:         {},
	extLookupTimeoutEnv:          {},
	extLookupLanguageEnv:         {},
}

// IsEnvSource reports whether source matches a supported environment override name.
func IsEnvSource(source string) bool {
	_, ok := supportedEnvSources[source]
	return ok
}

type Config struct {
	Data            DataConfig        `mapstructure:"data"` // вложенная структура для [data]
	Web             WebConfig         `mapstructure:"web"`
	QBittorrent     QBittorrentConfig `mapstructure:"qbittorrent"`
	Extensions      ExtensionConfig   `mapstructure:"name_parser"`   // Секция [name_parser.extensions]
	Serial          ParserConfig      `mapstructure:"serial_parser"` // Секция [[serial_parser.strategies]]
	Kino            ParserConfig      `mapstructure:"kino_parser"`   // Секция [[kino_parser.strategies]]
	Anime           AnimeParserConfig `mapstructure:"anime_parser"`  // Секции [[anime_parser.strategies]] и [anime_parser.extras]
	Logging         LoggingConfig
	AnimeProcessing AnimeProcessingConfig
	Redownload      RedownloadConfig
	ExternalLookup  ExternalLookupConfig `mapstructure:"external_lookup"`
}

// LoggingConfig содержит параметры логирования из выбранного TOML.
type LoggingConfig struct {
	Level        string
	File         string
	ModuleLevels map[string]string
}

type AnimeProcessingConfig struct {
	Strategy domain.AnimeStrategy
	RemuxTag string
}

type RedownloadConfig struct {
	Strategy domain.RedownloadStrategy
	ScanMin  int
}

type ExternalLookupConfig struct {
	Enabled         bool   `mapstructure:"enabled"`
	Provider        string `mapstructure:"provider"`
	Endpoint        string `mapstructure:"endpoint"`
	Timeout         time.Duration
	Language        string `mapstructure:"language"`
	APIKey          string `mapstructure:"api_key"`
	Status          domain.ExternalLookupStatusKind
	MisconfigReason domain.ExternalLookupMisconfigReason
}

type DataConfig struct {
	Dir           string `mapstructure:"dir"`
	OrphanScanMin int    `mapstructure:"orphan_scan_min"`
}

type WebConfig struct {
	Host     string `mapstructure:"host"`
	Port     int    `mapstructure:"port"`
	BasePath string `mapstructure:"base_path"`
}

// ExtensionConfig описывает поддерживаемые форматы файлов для медиапарсера
type ExtensionConfig struct {
	Extensions ExtensionsList `mapstructure:"extensions"`
}
type ExtensionsList struct {
	Video     []string `mapstructure:"video"`
	Audio     []string `mapstructure:"audio"`
	Subtitles []string `mapstructure:"subtitles"`
}

type ParserConfig struct {
	Strategies []Strategy `mapstructure:"strategies"`
}

// AnimeParserConfig содержит стратегии разбора аниме и опциональные правила бонусов extra.
type AnimeParserConfig struct {
	Strategies []Strategy        `mapstructure:"strategies"`
	Extras     AnimeExtrasConfig `mapstructure:"extras"`
	HasExtras  bool
}

// AnimeExtrasConfig задаёт перечни каталогов и маркеров бонусных материалов extra.
type AnimeExtrasConfig struct {
	Directories []string `mapstructure:"directories"`
	Markers     []string `mapstructure:"markers"`
}
type Strategy struct {
	Name          string `mapstructure:"name"`
	FolderPattern string `mapstructure:"folder_pattern"`
	FilePattern   string `mapstructure:"file_pattern"`
}

type QBittorrentConfig struct {
	Address   string `mapstructure:"address"`
	SSLIgnore bool   `mapstructure:"ssl_ignore"`
	Username  string `mapstructure:"username"`
	Password  string `mapstructure:"password"`

	Timeout    time.Duration
	RetryDelay time.Duration

	MaxRetries             int    `mapstructure:"max_retries"`
	CategorySeriesPending  string `mapstructure:"category_series_pending"`
	CategorySeriesEnriched string `mapstructure:"category_series_enriched"`
	CategoryMoviePending   string `mapstructure:"category_movie_pending"`
	CategoryMovieEnriched  string `mapstructure:"category_movie_enriched"`
	CategoryAnimePending   string `mapstructure:"category_anime_pending"`
	CategoryAnimeEnriched  string `mapstructure:"category_anime_enriched"`
	ApiVersion             string `mapstructure:"api_version"`
}

// Load загружает конфигурацию из доступных источников с каскадным приоритетом.
func Load() (*Config, error) {
	return load(os.Getenv("CONFIG_DIR"), "./config", "/config")
}

func load(configDir, localDir, systemDir string) (*Config, error) {
	contents, source, err := readSource(configDir, localDir, systemDir)
	if source != EmbeddedSource {
		if absolute, pathErr := filepath.Abs(source); pathErr == nil {
			source = absolute
		}
	}
	if err != nil {
		return nil, &LoadError{Stage: StageRead, Source: source, Err: err}
	}
	v, err := decodeTOML(contents, source)
	if err != nil {
		return nil, err
	}

	cfg := Config{
		Logging: decodeLoggingConfig(v),
	}

	envSources, envErr := applyEnvironment(v)
	if envErr != nil {
		return nil, envErr
	}

	if unmarshalErr := unmarshalConfig(v, source, envSources, &cfg); unmarshalErr != nil {
		return nil, unmarshalErr
	}
	cfg.Anime.HasExtras = v.IsSet("anime_parser.extras")
	if cfg.QBittorrent.Timeout, err = decodeDuration(v, source, "qbittorrent.timeout"); err != nil {
		return nil, err
	}
	if cfg.QBittorrent.RetryDelay, err = decodeDuration(v, source, "qbittorrent.retry_delay"); err != nil {
		return nil, err
	}
	strategy, err := decodeString(v, keySource(source, envSources, "anime_processing.strategy"), "anime_processing.strategy")
	if err != nil {
		return nil, err
	}
	cfg.AnimeProcessing.Strategy = domain.AnimeStrategy(strategy)
	if cfg.AnimeProcessing.RemuxTag, err = decodeString(v, keySource(source, envSources, "anime_processing.remux_tag"), "anime_processing.remux_tag"); err != nil {
		return nil, err
	}
	redownloadStrategy, err := decodeString(v, source, "redownload.strategy")
	if err != nil {
		return nil, err
	}
	cfg.Redownload.Strategy = domain.RedownloadStrategy(redownloadStrategy)
	cfg.Redownload.ScanMin, err = decodeOptionalInt(v, source, "redownload.scan_min", defaultRedownloadScanMin)
	if err != nil {
		return nil, err
	}
	rawLookupTimeout, err := decodeString(v, keySource(source, envSources, "external_lookup.timeout"), "external_lookup.timeout")
	if err != nil {
		return nil, err
	}
	if err := cfg.validate(source, envSources, rawLookupTimeout); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func decodeTOML(contents []byte, source string) (*viper.Viper, error) {
	v := viper.New()
	v.SetConfigType("toml")
	if err := v.ReadConfig(bytes.NewReader(contents)); err != nil {
		return nil, &LoadError{Stage: StageParse, Source: source, Err: err}
	}
	return v, nil
}

// A decoder path can include names from input maps. Only report paths of
// explicitly tagged fields, with numeric indexes for slices.
func knownDecodeKey(path string) string {
	typ := reflect.TypeFor[Config]()
	for segment := range strings.SplitSeq(path, ".") {
		if typ.Kind() != reflect.Struct {
			return ""
		}
		name, index, indexed := strings.Cut(segment, "[")
		var next reflect.Type
		for i := range typ.NumField() {
			field := typ.Field(i)
			if tag := field.Tag.Get("mapstructure"); tag != "" && tag == name {
				next = field.Type
				break
			}
		}
		if next == nil {
			return ""
		}
		if indexed {
			number, closed := strings.CutSuffix(index, "]")
			if _, err := strconv.ParseUint(number, 10, 64); !closed || err != nil || next.Kind() != reflect.Slice {
				return ""
			}
			next = next.Elem()
		}
		typ = next
	}
	return path
}

func decodeLoggingConfig(v *viper.Viper) LoggingConfig {
	logging := LoggingConfig{
		Level:        v.GetString("LOG_LEVEL_GLOBAL"),
		File:         v.GetString("LOG_FILE"),
		ModuleLevels: make(map[string]string),
	}
	for _, key := range v.AllKeys() {
		if module, ok := strings.CutPrefix(key, "log_level_"); ok && module != "" && module != "global" {
			logging.ModuleLevels[module] = v.GetString(key)
		}
	}
	return logging
}

func keySource(defaultSource string, envSources map[string]string, key string) string {
	if envSource, ok := envSources[key]; ok {
		return envSource
	}
	return defaultSource
}

func unmarshalConfig(v *viper.Viper, source string, envSources map[string]string, cfg *Config) error {
	if err := v.Unmarshal(cfg, func(decoder *mapstructure.DecoderConfig) {
		decoder.IgnoreUntaggedFields = true
		decoder.WeaklyTypedInput = false
	}); err != nil {
		var field *mapstructure.DecodeError
		key := ""
		if errors.As(err, &field) {
			key = knownDecodeKey(field.Name())
		}
		return &LoadError{Stage: StageDecode, Source: keySource(source, envSources, key), Key: key, Err: err}
	}
	return nil
}

func readSource(configDir, localDir, systemDir string) (contents []byte, source string, err error) {
	for _, dir := range [...]string{configDir, localDir, systemDir} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, "config.toml")
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return nil, path, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			info, statErr = os.Stat(path)
			if statErr != nil {
				return nil, path, statErr
			}
		}
		if !info.Mode().IsRegular() {
			return nil, path, errNotRegular
		}
		//nolint:gosec // G304: путь к config.toml вычисляется из доверенных каталогов конфигурации
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, path, readErr
		}
		return data, path, nil
	}
	return defaultConfigFile, EmbeddedSource, nil
}

func applyEnvironment(v *viper.Viper) (map[string]string, error) {
	sources := make(map[string]string)
	for _, override := range [...]struct{ name, key string }{
		{dataDirEnv, "data.dir"},
		{webHostEnv, "web.host"},
		{webBasePathEnv, "web.base_path"},
		{qbitAddressEnv, "qbittorrent.address"},
		{qbitUsernameEnv, "qbittorrent.username"},
		{qbitPasswordEnv, "qbittorrent.password"},
		{qbitCategorySeriesPendingEnv, "qbittorrent.category_series_pending"},
		{qbitCategorySeriesEnrichEnv, "qbittorrent.category_series_enriched"},
		{qbitCategoryMoviePendingEnv, "qbittorrent.category_movie_pending"},
		{qbitCategoryMovieEnrichEnv, "qbittorrent.category_movie_enriched"},
		{qbitCategoryAnimePendingEnv, "qbittorrent.category_anime_pending"},
		{qbitCategoryAnimeEnrichEnv, "qbittorrent.category_anime_enriched"},
		{animeStrategyEnv, "anime_processing.strategy"},
		{animeRemuxTagEnv, "anime_processing.remux_tag"},
		{extLookupProviderEnv, "external_lookup.provider"},
		{extLookupEndpointEnv, "external_lookup.endpoint"},
		{extLookupTimeoutEnv, "external_lookup.timeout"},
		{extLookupLanguageEnv, "external_lookup.language"},
	} {
		if value := os.Getenv(override.name); value != "" {
			v.Set(override.key, value)
			sources[override.key] = override.name
		}
	}
	if value := os.Getenv(webPortEnv); value != "" {
		port, err := strconv.Atoi(value)
		if err != nil {
			return nil, &LoadError{Stage: StageDecode, Source: webPortEnv, Key: "web.port", Err: err}
		}
		v.Set("web.port", port)
		sources["web.port"] = webPortEnv
	}
	if value := os.Getenv(qbitSSLIgnoreEnv); value != "" {
		sslIgnore, err := strconv.ParseBool(value)
		if err != nil {
			return nil, &LoadError{Stage: StageDecode, Source: qbitSSLIgnoreEnv, Key: "qbittorrent.ssl_ignore", Err: err}
		}
		v.Set("qbittorrent.ssl_ignore", sslIgnore)
		sources["qbittorrent.ssl_ignore"] = qbitSSLIgnoreEnv
	}
	if value := os.Getenv(extLookupEnabledEnv); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return nil, &LoadError{Stage: StageDecode, Source: extLookupEnabledEnv, Key: "external_lookup.enabled", Err: err}
		}
		v.Set("external_lookup.enabled", enabled)
		sources["external_lookup.enabled"] = extLookupEnabledEnv
	}
	return sources, nil
}

func decodeString(v *viper.Viper, source, key string) (string, error) {
	value := v.Get(key)
	if value == nil {
		return "", nil
	}
	if text, ok := value.(string); ok {
		return text, nil
	}
	return "", &LoadError{Stage: StageDecode, Source: source, Key: key, Err: errExpectedText}
}

func decodeOptionalInt(v *viper.Viper, source, key string, fallback int) (int, error) {
	if !v.IsSet(key) {
		return fallback, nil
	}
	switch val := v.Get(key).(type) {
	case int:
		return val, nil
	case int32:
		return int(val), nil
	case int64:
		if val > math.MaxInt || val < math.MinInt {
			return 0, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: errExpectedInteger}
		}
		return int(val), nil
	case uint:
		if uint64(val) > math.MaxInt {
			return 0, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: errExpectedInteger}
		}
		return int(val), nil
	case uint32:
		return int(val), nil
	case uint64:
		if val > math.MaxInt {
			return 0, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: errExpectedInteger}
		}
		return int(val), nil
	default:
		return 0, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: errExpectedInteger}
	}
}

func decodeDuration(v *viper.Viper, source, key string) (time.Duration, error) {
	text, err := decodeString(v, source, key)
	if err != nil {
		return 0, err
	}
	if text == "" {
		return 0, &LoadError{Stage: StageValidate, Source: source, Key: key, Err: errRequiredValue}
	}
	duration, err := time.ParseDuration(text)
	if err != nil {
		return 0, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: err}
	}
	return duration, nil
}

func (c *Config) validate(source string, envSources map[string]string, rawLookupTimeout string) error {
	for _, field := range [...]struct {
		key     string
		missing bool
	}{
		{"data.dir", strings.TrimSpace(c.Data.Dir) == ""},
		{"qbittorrent.address", strings.TrimSpace(c.QBittorrent.Address) == ""},
		{"qbittorrent.username", strings.TrimSpace(c.QBittorrent.Username) == ""},
		{"qbittorrent.password", c.QBittorrent.Password == ""},
		{"name_parser.extensions.video", !hasValidVideoExtension(c.Extensions.Extensions.Video)},
		{"serial_parser.strategies", len(c.Serial.Strategies) == 0},
		{"kino_parser.strategies", len(c.Kino.Strategies) == 0},
		{"anime_parser.strategies", len(c.Anime.Strategies) == 0},
		{"anime_processing.strategy", c.AnimeProcessing.Strategy == ""},
		{"anime_processing.remux_tag", c.AnimeProcessing.RemuxTag == ""},
		{"redownload.strategy", c.Redownload.Strategy == ""},
	} {
		if field.missing {
			return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, field.key), Key: field.key, Err: errRequiredValue}
		}
	}
	if c.Data.OrphanScanMin < 0 {
		return &LoadError{Stage: StageValidate, Source: source, Key: "data.orphan_scan_min", Err: errNonNegativeMinutes}
	}
	if err := c.validateQBittorrent(source, envSources); err != nil {
		return err
	}
	if err := validateParserStrategies(source, "serial_parser.strategies", c.Serial.Strategies); err != nil {
		return err
	}
	if err := validateParserStrategies(source, "kino_parser.strategies", c.Kino.Strategies); err != nil {
		return err
	}
	if err := validateParserStrategies(source, "anime_parser.strategies", c.Anime.Strategies); err != nil {
		return err
	}
	if err := c.validateAnimeProcessing(source, envSources); err != nil {
		return err
	}
	if err := c.validateRedownload(source); err != nil {
		return err
	}
	if err := c.validateWeb(source, envSources); err != nil {
		return err
	}
	c.evaluateExternalLookup(rawLookupTimeout)
	return nil
}

func (c *Config) validateAnimeProcessing(source string, envSources map[string]string) error {
	switch c.AnimeProcessing.Strategy {
	case domain.StrategyFlatRename, domain.StrategyRemux:
	default:
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "anime_processing.strategy"), Key: "anime_processing.strategy", Err: errAnimeStrategy}
	}
	if strings.TrimSpace(c.AnimeProcessing.RemuxTag) != c.AnimeProcessing.RemuxTag || strings.Contains(c.AnimeProcessing.RemuxTag, ",") {
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "anime_processing.remux_tag"), Key: "anime_processing.remux_tag", Err: errRemuxTag}
	}
	return nil
}

func (c *Config) validateWeb(source string, envSources map[string]string) error {
	normalizedHost, err := domain.NormalizeWebHost(c.Web.Host)
	if err != nil {
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "web.host"), Key: "web.host", Err: errWebHost}
	}
	c.Web.Host = normalizedHost
	if c.Web.Port < minWebPort || c.Web.Port > maxWebPort {
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "web.port"), Key: "web.port", Err: errWebPortRange}
	}
	if _, err := domain.NormalizeWebBasePath(c.Web.BasePath); err != nil {
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "web.base_path"), Key: "web.base_path", Err: errWebBasePath}
	}
	return nil
}

func (c *Config) validateRedownload(source string) error {
	switch c.Redownload.Strategy {
	case domain.RedownloadManual, domain.RedownloadAuto:
	default:
		return &LoadError{Stage: StageValidate, Source: source, Key: "redownload.strategy", Err: errRedownloadStrategy}
	}
	if c.Redownload.ScanMin < 1 {
		return &LoadError{Stage: StageValidate, Source: source, Key: "redownload.scan_min", Err: errPositiveMinutes}
	}
	return nil
}

func (c *Config) validateQBittorrent(source string, envSources map[string]string) error {
	if err := validateQBittorrentAddress(c.QBittorrent.Address); err != nil {
		return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, "qbittorrent.address"), Key: "qbittorrent.address", Err: err}
	}
	if c.QBittorrent.Timeout <= 0 {
		return &LoadError{Stage: StageValidate, Source: source, Key: "qbittorrent.timeout", Err: errPositiveDuration}
	}
	if c.QBittorrent.RetryDelay < 0 {
		return &LoadError{Stage: StageValidate, Source: source, Key: "qbittorrent.retry_delay", Err: errNonNegativeDuration}
	}
	if c.QBittorrent.ApiVersion == "" {
		c.QBittorrent.ApiVersion = "v3"
	} else if c.QBittorrent.ApiVersion != "v2" && c.QBittorrent.ApiVersion != "v3" {
		return &LoadError{Stage: StageValidate, Source: source, Key: "qbittorrent.api_version", Err: errAPIVersion}
	}
	return validateCategories(source, envSources, &c.QBittorrent)
}

func (c *Config) evaluateExternalLookup(rawTimeout string) {
	if !c.ExternalLookup.Enabled {
		if duration, err := time.ParseDuration(rawTimeout); err == nil {
			c.ExternalLookup.Timeout = duration
		}
		c.ExternalLookup.Status = domain.ExternalLookupDisabled
		c.ExternalLookup.MisconfigReason = domain.ExternalLookupMisconfigNone
		return
	}
	provider := strings.ToLower(strings.TrimSpace(c.ExternalLookup.Provider))
	if provider == "" {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigMissingProvider)
		return
	}
	if !isValidExternalLookupProvider(provider) {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigUnknownProvider)
		return
	}
	endpoint := strings.TrimSpace(c.ExternalLookup.Endpoint)
	if endpoint == "" {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigMissingEndpoint)
		return
	}
	if !isValidExternalLookupEndpoint(endpoint) {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigInvalidEndpoint)
		return
	}
	if rawTimeout == "" {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigMissingTimeout)
		return
	}
	duration, err := time.ParseDuration(rawTimeout)
	if err != nil || duration <= 0 {
		c.setExternalLookupMisconfigured(domain.ExternalLookupMisconfigInvalidTimeout)
		return
	}
	c.ExternalLookup.Provider = provider
	c.ExternalLookup.Endpoint = endpoint
	c.ExternalLookup.Language = strings.TrimSpace(c.ExternalLookup.Language)
	c.ExternalLookup.Timeout = duration
	c.ExternalLookup.Status = domain.ExternalLookupReady
	c.ExternalLookup.MisconfigReason = domain.ExternalLookupMisconfigNone
}

func (c *Config) setExternalLookupMisconfigured(reason domain.ExternalLookupMisconfigReason) {
	c.ExternalLookup.Timeout = 0
	c.ExternalLookup.Status = domain.ExternalLookupMisconfigured
	c.ExternalLookup.MisconfigReason = reason
}

func isValidExternalLookupProvider(provider string) bool {
	switch provider {
	case "openserp",
		"openserp:mega",
		"openserp:google",
		"openserp:yandex",
		"openserp:baidu",
		"openserp:bing",
		"openserp:duck",
		"openserp:ecosia":
		return true
	default:
		return false
	}
}

func isValidExternalLookupEndpoint(raw string) bool {
	for _, r := range raw {
		if unicode.IsControl(r) {
			return false
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (parsed.Scheme == "http" || parsed.Scheme == "https") &&
		parsed.Hostname() != "" &&
		parsed.User == nil &&
		parsed.Fragment == ""
}

func validateQBittorrentAddress(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errQBittorrentAddress
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" ||
		parsed.User != nil ||
		parsed.RawQuery != "" ||
		parsed.Fragment != "" {
		return errQBittorrentAddress
	}
	return nil
}

func validateCategories(source string, envSources map[string]string, qb *QBittorrentConfig) error {
	if err := validateCategoryValues(source, envSources, qb); err != nil {
		return err
	}
	if err := validateCategoryPairs(source, envSources, qb); err != nil {
		return err
	}
	return validateUniquePendingCategories(source, envSources, qb)
}

func validateCategoryValues(source string, envSources map[string]string, qb *QBittorrentConfig) error {
	categories := [...]struct {
		key   string
		value string
	}{
		{"qbittorrent.category_series_pending", qb.CategorySeriesPending},
		{"qbittorrent.category_series_enriched", qb.CategorySeriesEnriched},
		{"qbittorrent.category_movie_pending", qb.CategoryMoviePending},
		{"qbittorrent.category_movie_enriched", qb.CategoryMovieEnriched},
		{"qbittorrent.category_anime_pending", qb.CategoryAnimePending},
		{"qbittorrent.category_anime_enriched", qb.CategoryAnimeEnriched},
	}
	for _, cat := range categories {
		if cat.value == "" {
			return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, cat.key), Key: cat.key, Err: errRequiredValue}
		}
		if strings.TrimSpace(cat.value) != cat.value {
			return &LoadError{Stage: StageValidate, Source: keySource(source, envSources, cat.key), Key: cat.key, Err: errCategoryName}
		}
	}
	return nil
}

func validateCategoryPairs(source string, envSources map[string]string, qb *QBittorrentConfig) error {
	for _, pair := range [...]struct {
		pendingKey  string
		enrichedKey string
		pending     string
		enriched    string
	}{
		{"qbittorrent.category_series_pending", "qbittorrent.category_series_enriched", qb.CategorySeriesPending, qb.CategorySeriesEnriched},
		{"qbittorrent.category_movie_pending", "qbittorrent.category_movie_enriched", qb.CategoryMoviePending, qb.CategoryMovieEnriched},
		{"qbittorrent.category_anime_pending", "qbittorrent.category_anime_enriched", qb.CategoryAnimePending, qb.CategoryAnimeEnriched},
	} {
		if pair.pending == pair.enriched {
			conflictSource := keySource(keySource(source, envSources, pair.pendingKey), envSources, pair.enrichedKey)
			return &LoadError{Stage: StageValidate, Source: conflictSource, Key: pair.enrichedKey, Err: errCategoryPairConflict}
		}
	}
	return nil
}

func validateUniquePendingCategories(source string, envSources map[string]string, qb *QBittorrentConfig) error {
	seenPending := make(map[string]string, 3)
	for _, pending := range [...]struct {
		key   string
		value string
	}{
		{"qbittorrent.category_series_pending", qb.CategorySeriesPending},
		{"qbittorrent.category_movie_pending", qb.CategoryMoviePending},
		{"qbittorrent.category_anime_pending", qb.CategoryAnimePending},
	} {
		if firstKey, exists := seenPending[pending.value]; exists {
			conflictSource := keySource(keySource(source, envSources, firstKey), envSources, pending.key)
			return &LoadError{Stage: StageValidate, Source: conflictSource, Key: pending.key, Err: errDuplicatePendingCategory}
		}
		seenPending[pending.value] = pending.key
	}
	return nil
}

func hasValidVideoExtension(extensions []string) bool {
	for _, ext := range extensions {
		if strings.TrimPrefix(strings.TrimSpace(ext), ".") != "" {
			return true
		}
	}
	return false
}

func validateParserStrategies(source, key string, strategies []Strategy) error {
	for i := range strategies {
		if strings.TrimSpace(strategies[i].FilePattern) == "" {
			return &LoadError{
				Stage:  StageValidate,
				Source: source,
				Key:    key + "[" + strconv.Itoa(i) + "].file_pattern",
				Err:    errRequiredValue,
			}
		}
	}
	return nil
}
