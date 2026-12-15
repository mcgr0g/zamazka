package processor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

// ProcessTorrentAnalysis выполняет оркестрацию автоматического анализа раздачи.
// Возвращает строго типизированное DTO для Web UI.
func (s *Service) ProcessTorrentAnalysis(ctx context.Context, hash string, cat domain.DownloadCategory) (any, error) {
	s.logger.Debug("starting business analysis flow", "hash", hash, "category", cat.String())

	// 1. Получаем файлы раздачи из qBittorrent через инфраструктурный слой
	qbitFiles, err := s.qbit.GetFiles(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("qbit: failed to fetch files for analysis: %w", err)
	}
	if len(qbitFiles) == 0 {
		return nil, fmt.Errorf("analysis failed: torrent %s contains no files", hash)
	}

	fileNames := make([]string, len(qbitFiles))
	for i := range qbitFiles {
		fileNames[i] = qbitFiles[i].Name
	}

	// 2. Автоматически вычисляем имя корневого каталога на основе относительных путей
	rootFolder := detectRootFolder(fileNames)

	// 3. Вызываем нужный пул стратегий из скомпилированного движка
	parser, err := s.engine.GetParser(cat)
	if err != nil {
		return nil, fmt.Errorf("processor: %w", err)
	}

	metadata, err := parser.Parse(rootFolder, fileNames)
	if err != nil {
		return nil, fmt.Errorf("processor: name parser failed: %w", err)
	}

	// 4. Сборка строго типизированного DTO под конкретный UI-шаблон
	switch cat {
	case domain.CategorySerial:
		return &domain.SerialAnalysisResult{
			TorrentHash: hash,
			Title:       metadata.Title,
			Season:      metadata.Season,
			Episode:     metadata.Episode,
		}, nil
	case domain.CategoryKino:
		return &domain.KinoAnalysisResult{
			TorrentHash: hash,
			Title:       metadata.Title,
			Year:        metadata.Year,
			Version:     metadata.Version,
		}, nil
	case domain.CategoryAnime:
		return &domain.AnimeAnalysisResult{
			TorrentHash: hash,
			Title:       metadata.Title,
			Season:      metadata.Season,
		}, nil
	default:
		return nil, fmt.Errorf("processor: unknown target domain category")
	}
}

// detectRootFolder вычисляет имя корневого каталога из относительных путей файлов.
// Если файлы лежат в куче (без папки) или папок несколько — возвращает пустую строку (has_root_folder = false).
func detectRootFolder(files []string) string {
	if len(files) == 0 {
		return ""
	}
	// Берем первый элемент слайса [0] перед разбором пути
	parts := strings.Split(filepath.ToSlash(files[0]), "/")
	if len(parts) <= 1 {
		return ""
	}
	possibleRoot := parts[0]

	for _, f := range files {
		p := strings.Split(filepath.ToSlash(f), "/")
		if len(p) <= 1 || p[0] != possibleRoot {
			return ""
		}
	}
	return possibleRoot
}
