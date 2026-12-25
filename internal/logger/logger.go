package logger

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	logFilePerm = 0600
	logDirPerm  = 0750
)

var (
	// уровень логирования по умолчанию
	globalLevel = new(slog.LevelVar)

	// Хранилище уровней для конкретных модулей
	// Защищено мьютексом для безопасного создания на лету
	levelVars = make(map[string]*slog.LevelVar)
	mu        sync.RWMutex

	// Единый писатель для всех логгеров приложения (защищён mu).
	sharedWriter io.Writer = os.Stdout
	moduleLevels map[string]string
)

// Инициализирует систему логирования.
func Init(level, file string, levels map[string]string) (io.Closer, error) {
	var writer io.Writer = os.Stdout
	var closer io.Closer = nopCloser{}

	if file != "" {
		if err := os.MkdirAll(filepath.Dir(file), logDirPerm); err != nil {
			return nil, fmt.Errorf("prepare log directory: %w", err)
		}
		// #nosec G304
		f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logFilePerm)
		if err != nil {
			return nil, fmt.Errorf("failed to open log file %q: %w", file, err)
		}
		writer = f
		closer = f
	}

	mu.Lock()
	globalLevel.Set(parseLevel(level))
	levelVars = make(map[string]*slog.LevelVar)
	moduleLevels = maps.Clone(levels)
	sharedWriter = writer
	mu.Unlock()

	return closer, nil
}

// New создает логгер для модуля.
// Если модуль запрашивается впервые, для него создается свой LevelVar.
// Уровень логирования определяется по приоритету:
// 1. Специфичный уровень для модуля (LOG_LEVEL_<MODULE>)
// 2. Глобальный уровень (LOG_LEVEL_GLOBAL)
func New(module string) *slog.Logger {
	lvlVar, writer := getLevelVarAndWriter(module)

	opts := &slog.HandlerOptions{
		Level: lvlVar,
		// AddSource: true, // показывать файл и строку
	}

	handler := slog.NewJSONHandler(writer, opts)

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

// getLevelVarAndWriter возвращает LevelVar для модуля и текущий sharedWriter.
// Потокобезопасна благодаря RWMutex.
func getLevelVarAndWriter(module string) (*slog.LevelVar, io.Writer) {
	// Быстрый путь: читаем без блокировки, если уже есть
	mu.RLock()
	lvlVar, exists := levelVars[module]
	writer := sharedWriter
	mu.RUnlock()
	if exists {
		return lvlVar, writer
	}

	// Медленный путь: создаём новую запись
	mu.Lock()
	defer mu.Unlock()

	// Повторная проверка после получения эксклюзивной блокировки (double-check)
	if lvlVar, exists = levelVars[module]; exists {
		return lvlVar, sharedWriter
	}

	lvlVar = new(slog.LevelVar)

	// Приоритет: специфичный уровень модуля > глобальный.
	if level, ok := moduleLevels[strings.ToLower(module)]; ok {
		lvlVar.Set(parseLevel(level))
	} else {
		// По умолчанию следуем за глобальным уровнем
		// (но это независимая переменная, чтобы в будущем можно было изменить её отдельно)
		lvlVar.Set(globalLevel.Level())
	}

	levelVars[module] = lvlVar
	return lvlVar, sharedWriter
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
