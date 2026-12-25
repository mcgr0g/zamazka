package config

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"zamazka/internal/domain"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

//go:embed config.toml
var defaultConfigFile []byte // Встраиваем дефолтный конфиг репозитория

const (
	minWebPort = 1
	maxWebPort = 65535
	webPortEnv = "WEB_PORT"
)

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
}

type ExternalLookupConfig struct {
	Enabled  bool   `mapstructure:"enabled"`
	Provider string `mapstructure:"provider"`
	Endpoint string `mapstructure:"endpoint"`
	Timeout  time.Duration
	APIKey   string `mapstructure:"api_key"`
}

type DataConfig struct {
	Dir           string `mapstructure:"dir"`
	OrphanScanMin int    `mapstructure:"orphan_scan_min"`
}

type WebConfig struct {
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
	HasRootFolder bool   `mapstructure:"has_root_folder"`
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

	portFromEnv, envErr := applyEnvironment(v)
	if envErr != nil {
		return nil, envErr
	}

	if unmarshalErr := unmarshalConfig(v, source, &cfg); unmarshalErr != nil {
		return nil, unmarshalErr
	}
	cfg.Anime.HasExtras = v.IsSet("anime_parser.extras")
	if cfg.QBittorrent.Timeout, err = decodeDuration(v, source, "qbittorrent.timeout"); err != nil {
		return nil, err
	}
	if cfg.QBittorrent.RetryDelay, err = decodeDuration(v, source, "qbittorrent.retry_delay"); err != nil {
		return nil, err
	}
	strategy, err := decodeString(v, source, "anime_processing.strategy")
	if err != nil {
		return nil, err
	}
	cfg.AnimeProcessing.Strategy = domain.AnimeStrategy(strategy)
	if cfg.AnimeProcessing.RemuxTag, err = decodeString(v, source, "anime_processing.remux_tag"); err != nil {
		return nil, err
	}
	redownloadStrategy, err := decodeString(v, source, "redownload.strategy")
	if err != nil {
		return nil, err
	}
	cfg.Redownload.Strategy = domain.RedownloadStrategy(redownloadStrategy)
	lookupTimeout, hasLookupTimeout, err := decodeExternalLookupTimeout(v, source, cfg.ExternalLookup.Enabled)
	if err != nil {
		return nil, err
	}
	cfg.ExternalLookup.Timeout = lookupTimeout
	portSource := source
	if portFromEnv {
		portSource = webPortEnv
	}
	if err := cfg.validate(source, portSource, hasLookupTimeout); err != nil {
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
		if module, ok := strings.CutPrefix(key, "log_level_"); ok && module != "global" {
			logging.ModuleLevels[module] = v.GetString(key)
		}
	}
	return logging
}

func unmarshalConfig(v *viper.Viper, source string, cfg *Config) error {
	if err := v.Unmarshal(cfg, func(decoder *mapstructure.DecoderConfig) {
		decoder.IgnoreUntaggedFields = true
	}); err != nil {
		var field *mapstructure.DecodeError
		key := ""
		if errors.As(err, &field) {
			key = knownDecodeKey(field.Name())
		}
		return &LoadError{Stage: StageDecode, Source: source, Key: key, Err: err}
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

func applyEnvironment(v *viper.Viper) (bool, error) {
	for _, override := range [...]struct{ name, key string }{
		{"DATA_DIR", "data.dir"},
		{"QBIT_ADDRESS", "qbittorrent.address"},
		{"QBIT_USERNAME", "qbittorrent.username"},
		{"QBIT_PASSWORD", "qbittorrent.password"},
	} {
		if value := os.Getenv(override.name); value != "" {
			v.Set(override.key, value)
		}
	}
	if value := os.Getenv(webPortEnv); value != "" {
		port, err := strconv.Atoi(value)
		if err != nil {
			return false, &LoadError{Stage: StageDecode, Source: webPortEnv, Key: "web.port", Err: err}
		}
		v.Set("web.port", port)
		return true, nil
	}
	return false, nil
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

func decodeExternalLookupTimeout(v *viper.Viper, source string, enabled bool) (time.Duration, bool, error) {
	duration, ok, err := decodeOptionalDuration(v, source, "external_lookup.timeout")
	if err != nil {
		if enabled {
			return 0, false, err
		}
		return 0, false, nil
	}
	return duration, ok, nil
}

func decodeOptionalDuration(v *viper.Viper, source, key string) (time.Duration, bool, error) {
	text, err := decodeString(v, source, key)
	if err != nil {
		return 0, false, err
	}
	if text == "" {
		return 0, false, nil
	}
	duration, err := time.ParseDuration(text)
	if err != nil {
		return 0, false, &LoadError{Stage: StageDecode, Source: source, Key: key, Err: err}
	}
	return duration, true, nil
}

func (c *Config) validate(source, portSource string, hasLookupTimeout bool) error {
	for _, field := range [...]struct {
		key     string
		missing bool
	}{
		{"data.dir", c.Data.Dir == ""},
		{"qbittorrent.address", c.QBittorrent.Address == ""},
		{"qbittorrent.username", c.QBittorrent.Username == ""},
		{"qbittorrent.password", c.QBittorrent.Password == ""},
		{"name_parser.extensions.video", len(c.Extensions.Extensions.Video) == 0},
		{"serial_parser.strategies", len(c.Serial.Strategies) == 0},
		{"kino_parser.strategies", len(c.Kino.Strategies) == 0},
		{"anime_parser.strategies", len(c.Anime.Strategies) == 0},
		{"anime_processing.strategy", c.AnimeProcessing.Strategy == ""},
		{"anime_processing.remux_tag", c.AnimeProcessing.RemuxTag == ""},
		{"redownload.strategy", c.Redownload.Strategy == ""},
	} {
		if field.missing {
			return &LoadError{Stage: StageValidate, Source: source, Key: field.key, Err: errRequiredValue}
		}
	}
	switch c.AnimeProcessing.Strategy {
	case domain.StrategyFlatRename, domain.StrategyRemux:
	default:
		return &LoadError{Stage: StageValidate, Source: source, Key: "anime_processing.strategy", Err: errAnimeStrategy}
	}
	if strings.TrimSpace(c.AnimeProcessing.RemuxTag) != c.AnimeProcessing.RemuxTag || strings.Contains(c.AnimeProcessing.RemuxTag, ",") {
		return &LoadError{Stage: StageValidate, Source: source, Key: "anime_processing.remux_tag", Err: errRemuxTag}
	}
	switch c.Redownload.Strategy {
	case domain.RedownloadManual, domain.RedownloadAuto:
	default:
		return &LoadError{Stage: StageValidate, Source: source, Key: "redownload.strategy", Err: errRedownloadStrategy}
	}
	if c.Web.Port < minWebPort || c.Web.Port > maxWebPort {
		return &LoadError{Stage: StageValidate, Source: portSource, Key: "web.port", Err: errWebPortRange}
	}
	if _, err := domain.NormalizeWebBasePath(c.Web.BasePath); err != nil {
		return &LoadError{Stage: StageValidate, Source: source, Key: "web.base_path", Err: errWebBasePath}
	}
	if c.ExternalLookup.Enabled {
		if strings.TrimSpace(c.ExternalLookup.Endpoint) == "" {
			return &LoadError{Stage: StageValidate, Source: source, Key: "external_lookup.endpoint", Err: errRequiredValue}
		}
		if !hasLookupTimeout {
			return &LoadError{Stage: StageValidate, Source: source, Key: "external_lookup.timeout", Err: errRequiredValue}
		}
		if c.ExternalLookup.Timeout <= 0 {
			return &LoadError{Stage: StageValidate, Source: source, Key: "external_lookup.timeout", Err: errPositiveDuration}
		}
	}
	return nil
}
