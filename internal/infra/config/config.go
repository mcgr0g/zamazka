package config

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
)

//go:embed config.toml
var defaultConfigFile []byte // Встраиваем дефолтный конфиг репозитория

const (
	defaultWebPort = 20260
	dataDirPerm    = 0750
)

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
	v := viper.New()
	v.SetConfigName("config")
	v.SetConfigType("toml")

	// Приоритет конфигураций:
	// 1. ENV
	// 2. $CONFIG_DIR/config.toml пользовательский
	// 3. ./config/config.toml дефолт из репозитория

	if configDir := os.Getenv("CONFIG_DIR"); configDir != "" {
		v.AddConfigPath(configDir) // Приоритет 1 (Пользовательский volume в Docker)
	}
	v.AddConfigPath("./config") // Приоритет 2 (Локальный запуск при разработке)
	v.AddConfigPath("/config")  // Приоритет 3 (Стандартный путь в Docker)

	// Читаем файл с диска
	err := v.ReadInConfig()
	if err != nil {
		// Если файла на диске нет, Viper читает дефолт из памяти бинарника
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			// Читаем встроенный в бинарник TOML как фолбек-базу
			if errEmbed := v.ReadConfig(bytes.NewBuffer(defaultConfigFile)); errEmbed != nil {
				return nil, fmt.Errorf("failed to read embedded default config: %w", errEmbed)
			}
		} else {
			return nil, fmt.Errorf("error reading config file from disk: %w", err)
		}
	}

	// Читаем только файловые ключи до подключения переопределений окружения.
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

	//  Переменных окружения, перекрывают значения из файлов
	v.AutomaticEnv()
	v.SetEnvPrefix("ZAMAZKA")

	// Биндинг переменных окружения
	_ = v.BindEnv("data.dir", "DATA_DIR") // DATA_DIR → [data].dir
	_ = v.BindEnv("web.port", "WEB_PORT")
	_ = v.BindEnv("qbittorrent.address", "QBIT_ADDRESS")
	_ = v.BindEnv("qbittorrent.username", "QBIT_USERNAME")
	_ = v.BindEnv("qbittorrent.password", "QBIT_PASSWORD")

	// Дефолтные значения с учётом вложенности. Можно удалить после теста embedded toml
	// viper.SetDefault("LOG_LEVEL_GLOBAL", "INFO")
	// viper.SetDefault("LOG_FILE", "")
	// viper.SetDefault("data.dir", "./data")
	// viper.SetDefault("data.orphan_scan_min", 0)
	// viper.SetDefault("web.port", defaultWebPort)
	// viper.SetDefault("web.base_path", "/zamazka")
	// viper.SetDefault("qbittorrent.timeout", "2s")     // дефолт для таймаута
	// viper.SetDefault("qbittorrent.retry_delay", "3s") // дефолт для задержки
	// viper.SetDefault("qbittorrent.api_version", "v3") // дефолт для версии API в 5.0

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

	// работа с персистентными данными
	if cfg.Data.Dir == "" {
		return nil, fmt.Errorf("data.dir не задан (проверьте .env DATA_DIR или [data].dir в config.toml)")
	}

	if err := os.MkdirAll(cfg.Data.Dir, dataDirPerm); err != nil {
		return nil, fmt.Errorf("failed to create on FS %s: %w", cfg.Data.Dir, err)
	}

	return &cfg, nil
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
