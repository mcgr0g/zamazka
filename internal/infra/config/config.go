package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

//go:embed config.toml
var defaultConfigFile []byte // Встраиваем дефолтный конфиг репозитория

type Config struct {
	Data        DataConfig        `mapstructure:"data"` // вложенная структура для [data]
	Web         WebConfig         `mapstructure:"web"`
	QBittorrent QBittorrentConfig `mapstructure:"qbittorrent"`
	Extensions  ExtensionConfig   `mapstructure:"name_parser"`   // Секция [name_parser.extensions]
	Serial      ParserConfig      `mapstructure:"serial_parser"` // Секция [[serial_parser.strategies]]
	Kino        ParserConfig      `mapstructure:"kino_parser"`   // Секция [[kino_parser.strategies]]
	Anime       ParserConfig      `mapstructure:"anime_parser"`  // Секция [[anime_parser.strategies]]
	Logging     LoggingConfig     `mapstructure:"-"`
}

// LoggingConfig содержит параметры логирования из выбранного TOML.
type LoggingConfig struct {
	Level        string
	File         string
	ModuleLevels map[string]string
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
type Strategy struct {
	Name          string `mapstructure:"name"`
	HasRootFolder bool   `mapstructure:"has_root_folder"`
	FolderPattern string `mapstructure:"folder_pattern"`
	FilePattern   string `mapstructure:"file_pattern"`
}

type QBittorrentConfig struct {
	// При необходимости: LogLevelPerModule map[string]string
	LogLevelGlobal         string `mapstructure:"LOG_LEVEL_GLOBAL"` // INFO, DEBUG, WARN, ERROR
	LogFile                string `mapstructure:"LOG_FILE"`         // путь к файлу лога (опционально)
	Address                string `mapstructure:"address"`
	SSLIgnore              bool   `mapstructure:"ssl_ignore"`
	Username               string `mapstructure:"username"`
	Password               string `mapstructure:"password"`
	Timeout                time.Duration
	RetryDelay             time.Duration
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
	if err != nil {
		return nil, err
	}
	v := viper.New()
	v.SetConfigType("toml")
	if err := v.ReadConfig(bytes.NewReader(contents)); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", source, err)
	}

	var cfg Config
	cfg.Logging = LoggingConfig{
		Level:        v.GetString("LOG_LEVEL_GLOBAL"),
		File:         v.GetString("LOG_FILE"),
		ModuleLevels: make(map[string]string),
	}
	for _, key := range v.AllKeys() {
		if module, ok := strings.CutPrefix(key, "log_level_"); ok && module != "global" {
			cfg.Logging.ModuleLevels[module] = v.GetString(key)
		}
	}

	if err := applyEnvironment(v); err != nil {
		return nil, err
	}

	// Парсинг таймаутов до unmarshal
	timeoutStr := v.GetString("qbittorrent.timeout")
	timeout, err := time.ParseDuration(timeoutStr)
	if err != nil {
		return nil, fmt.Errorf("неверный формат qbittorrent.timeout: %w", err)
	}

	retryDelayStr := v.GetString("qbittorrent.retry_delay")
	retryDelay, err := time.ParseDuration(retryDelayStr)
	if err != nil {
		return nil, fmt.Errorf("неверный формат qbittorrent.retry_delay: %w", err)
	}

	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	// подкладываем маршалленые данные
	cfg.QBittorrent.Timeout = timeout
	cfg.QBittorrent.RetryDelay = retryDelay

	if cfg.Data.Dir == "" {
		return nil, errors.New("data.dir is required (set DATA_DIR or [data].dir in config.toml)")
	}

	return &cfg, nil
}

func readSource(configDir, localDir, systemDir string) ([]byte, string, error) {
	for _, dir := range [...]string{configDir, localDir, systemDir} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, "config.toml")
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, path, fmt.Errorf("inspect config: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			info, err = os.Stat(path)
			if err != nil {
				return nil, path, fmt.Errorf("resolve config link: %w", err)
			}
		}
		if !info.Mode().IsRegular() {
			return nil, path, fmt.Errorf("read config %q: not a regular file", path)
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return nil, path, fmt.Errorf("read config: %w", err)
		}
		return contents, path, nil
	}
	return defaultConfigFile, "embedded config.toml", nil
}

func applyEnvironment(v *viper.Viper) error {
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
	if value := os.Getenv("WEB_PORT"); value != "" {
		port, err := strconv.Atoi(value)
		if err != nil {
			// NumError includes the input; expose only its underlying reason.
			return fmt.Errorf("WEB_PORT: %w", err.(*strconv.NumError).Err)
		}
		v.Set("web.port", port)
	}
	return nil
}

func (c *Config) Validate() error {
	if c.QBittorrent.Address == "" {
		return fmt.Errorf("qbit.address is required")
	}
	if c.QBittorrent.Username == "" || c.QBittorrent.Password == "" {
		return fmt.Errorf("qbit.username and qbit.password are required")
	}
	// Валидация наличия расширений и стратегий
	if len(c.Extensions.Extensions.Video) == 0 {
		return fmt.Errorf("name_parser.extensions.video cannot be empty")
	}
	if len(c.Serial.Strategies) == 0 || len(c.Kino.Strategies) == 0 {
		return fmt.Errorf("parser strategies arrays cannot be empty")
	}
	return nil
}
