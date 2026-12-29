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

type syncWriter struct {
	mu     sync.Mutex
	w      io.Writer
	c      io.Closer
	closed bool
}

func (sw *syncWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}

func (sw *syncWriter) Close() error {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	if sw.closed {
		return nil
	}
	sw.closed = true
	sw.w = io.Discard
	c := sw.c
	sw.c = nil
	if c == nil {
		return nil
	}
	return c.Close()
}

// Manager хранит настройки уровней и общий писатель логов для одного экземпляра приложения.
type Manager struct {
	mu           sync.RWMutex
	globalLevel  *slog.LevelVar
	levelVars    map[string]*slog.LevelVar
	sink         *syncWriter
	moduleLevels map[string]string
}

// NewManager создаёт изолированный менеджер модульных JSON-логгеров.
// Если file пуст, используется os.Stdout без закрытия стандартного потока.
func NewManager(level, file string, levels map[string]string) (*Manager, error) {
	var writer io.Writer = os.Stdout
	var closer io.Closer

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

	globalLevel := new(slog.LevelVar)
	globalLevel.Set(parseLevel(level))

	return &Manager{
		globalLevel:  globalLevel,
		levelVars:    make(map[string]*slog.LevelVar),
		sink:         &syncWriter{w: writer, c: closer},
		moduleLevels: maps.Clone(levels),
	}, nil
}

// Logger возвращает JSON-логгер для указанного модуля.
// Приоритет уровня:
// 1. Специфичный уровень модуля (LOG_LEVEL_<MODULE>)
// 2. Глобальный уровень (LOG_LEVEL_GLOBAL)
func (m *Manager) Logger(module string) *slog.Logger {
	lvlVar := m.getLevelVar(module)
	opts := &slog.HandlerOptions{
		Level: lvlVar,
	}
	handler := slog.NewJSONHandler(m.sink, opts)
	return slog.New(handler).With("module", module)
}

// SetLevel динамически изменяет уровень логирования для модуля внутри данного менеджера.
func (m *Manager) SetLevel(module string, level slog.Level) {
	key := strings.ToLower(module)
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.levelVars[key]; !exists {
		m.levelVars[key] = new(slog.LevelVar)
	}
	m.levelVars[key].Set(level)
}

// Close безопасно и идемпотентно закрывает ресурс вывода логов этого менеджера.
func (m *Manager) Close() error {
	if m == nil || m.sink == nil {
		return nil
	}
	return m.sink.Close()
}

func (m *Manager) getLevelVar(module string) *slog.LevelVar {
	key := strings.ToLower(module)
	m.mu.RLock()
	lvlVar, exists := m.levelVars[key]
	m.mu.RUnlock()
	if exists {
		return lvlVar
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if lvlVar, exists = m.levelVars[key]; exists {
		return lvlVar
	}

	lvlVar = new(slog.LevelVar)
	if level, ok := m.moduleLevels[key]; ok {
		lvlVar.Set(parseLevel(level))
	} else {
		lvlVar.Set(m.globalLevel.Level())
	}

	m.levelVars[key] = lvlVar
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
