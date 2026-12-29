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

// Manager хранит настройки уровней и общий писатель логов для одного экземпляра приложения.
type Manager struct {
	mu           sync.RWMutex
	globalLevel  *slog.LevelVar
	levelVars    map[string]*slog.LevelVar
	writer       io.Writer
	closer       io.Closer
	moduleLevels map[string]string
	closed       bool
}

// NewManager создаёт изолированный менеджер модульных JSON-логгеров.
// Если file пуст, используется os.Stdout без закрытия стандартного потока.
func NewManager(level, file string, levels map[string]string) (*Manager, error) {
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

	globalLevel := new(slog.LevelVar)
	globalLevel.Set(parseLevel(level))

	return &Manager{
		globalLevel:  globalLevel,
		levelVars:    make(map[string]*slog.LevelVar),
		writer:       writer,
		closer:       closer,
		moduleLevels: maps.Clone(levels),
	}, nil
}

// Logger возвращает JSON-логгер для указанного модуля.
// Приоритет уровня:
// 1. Специфичный уровень модуля (LOG_LEVEL_<MODULE>)
// 2. Глобальный уровень (LOG_LEVEL_GLOBAL)
func (m *Manager) Logger(module string) *slog.Logger {
	lvlVar, writer := m.getLevelVarAndWriter(module)
	opts := &slog.HandlerOptions{
		Level: lvlVar,
	}
	handler := slog.NewJSONHandler(writer, opts)
	return slog.New(handler).With("module", module)
}

// SetLevel динамически изменяет уровень логирования для модуля внутри данного менеджера.
func (m *Manager) SetLevel(module string, level slog.Level) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.levelVars[module]; !exists {
		m.levelVars[module] = new(slog.LevelVar)
	}
	m.levelVars[module].Set(level)
}

// Close безопасно и идемпотентно закрывает ресурс вывода логов этого менеджера.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	closer := m.closer
	m.writer = io.Discard
	m.closer = nopCloser{}
	m.mu.Unlock()

	if closer == nil {
		return nil
	}
	return closer.Close()
}

func (m *Manager) getLevelVarAndWriter(module string) (*slog.LevelVar, io.Writer) {
	m.mu.RLock()
	lvlVar, exists := m.levelVars[module]
	writer := m.writer
	m.mu.RUnlock()
	if exists {
		return lvlVar, writer
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if lvlVar, exists = m.levelVars[module]; exists {
		return lvlVar, m.writer
	}

	lvlVar = new(slog.LevelVar)
	if level, ok := m.moduleLevels[strings.ToLower(module)]; ok {
		lvlVar.Set(parseLevel(level))
	} else {
		lvlVar.Set(m.globalLevel.Level())
	}

	m.levelVars[module] = lvlVar
	return lvlVar, m.writer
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

type nopCloser struct{}

func (nopCloser) Close() error { return nil }
