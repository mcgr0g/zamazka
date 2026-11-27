package logger

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/spf13/viper"
)

const targetDirPerms = 0600

var (
	// уровень логирования по умолчанию
	globalLevel = new(slog.LevelVar)

	// Хранилище уровней для конкретных модулей
	// Защищено мьютексом для безопасного создания на лету
	levelVars = make(map[string]*slog.LevelVar)
	mu        sync.RWMutex

	// Единый писатель для всех логгеров приложения
	sharedWriter io.Writer
)

// Инициализирует систему логирования.
func Init() (io.Closer, error) {
	lvl := parseLevel(viper.GetString("LOG_LEVEL_GLOBAL"))
	globalLevel.Set(lvl)

	var writer io.Writer = os.Stdout
	var closer io.Closer = nopCloser{}

	if logFile := viper.GetString("LOG_FILE"); logFile != "" {
		// #nosec G304
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, targetDirPerms)
		if err != nil {
			return nil, fmt.Errorf("failed to open log file %q: %w", logFile, err)
		}
		writer = f
		closer = f
	}
	sharedWriter = writer

	return closer, nil
}

// New создает логгер для модуля.
// Если модуль запрашивается впервые, для него создается свой LevelVar.
// ровень логирования определяется по приоритету:
// 1. Специфичный уровень для модуля (LOG_LEVEL_<MODULE>)
// 2. Глобальный уровень (LOG_LEVEL_GLOBAL)
func New(module string) *slog.Logger {
	lvlVar := getLevelVar(module)

	opts := &slog.HandlerOptions{
		Level: lvlVar,
		// AddSource: true, // показывать файл и строку
	}

	// Можно переопределить формат через конфиг: viper.GetString("LOG_FORMAT")
	handler := slog.NewJSONHandler(sharedWriter, opts)

	return slog.New(handler).With("module", module)
}

// SetLevel позволяет динамически изменить уровень логирования для модуля.
// Полезно для Web UI или hot-reload конфигурации.
// Если модуль ещё не был запрошен, создаётся запись для него.
func SetLevel(module string, level slog.Level) {
	mu.Lock()
	defer mu.Unlock()

	if _, exists := levelVars[module]; !exists {
		levelVars[module] = new(slog.LevelVar)
	}
	levelVars[module].Set(level)
}

// getLevelVar возвращает LevelVar для модуля, создавая её при первом запросе.
// Потокобезопасна благодаря RWMutex.
func getLevelVar(module string) *slog.LevelVar {
	// Быстрый путь: читаем без блокировки, если уже есть
	mu.RLock()
	lvlVar, exists := levelVars[module]
	mu.RUnlock()
	if exists {
		return lvlVar
	}

	// Медленный путь: создаём новую запись
	mu.Lock()
	defer mu.Unlock()

	// Повторная проверка после получения эксклюзивной блокировки (double-check)
	if lvlVar, exists = levelVars[module]; exists {
		return lvlVar
	}

	lvlVar = new(slog.LevelVar)

	// Приоритет: специфичный уровень модуля > глобальный
	// Ключ конфига: LOG_LEVEL_<MODULE_IN_UPPERCASE>
	// Пример: модуль "qbittorrent" → ключ "LOG_LEVEL_QBIT" (если задано вручную)
	// Или автоматически: "LOG_LEVEL_QBITTORRENT"
	configKey := "LOG_LEVEL_" + strings.ToUpper(module)
	if viper.IsSet(configKey) {
		lvlVar.Set(parseLevel(viper.GetString(configKey)))
	} else {
		// По умолчанию следуем за глобальным уровнем
		// (но это независимая переменная, чтобы в будущем можно было изменить её отдельно)
		lvlVar.Set(globalLevel.Level())
	}

	levelVars[module] = lvlVar
	return lvlVar
}

func parseLevel(levelStr string) slog.Level {
	switch strings.ToUpper(levelStr) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// nopCloser — заглушка для io.Closer, когда писатель не требует закрытия (например, os.Stdout).
type nopCloser struct{}

func (nopCloser) Close() error { return nil }
