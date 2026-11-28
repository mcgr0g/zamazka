package processor

import (
	"context"
	"fmt"

	"zamazka/internal/domain"
)

// ProcessFixes — генерализованный Шаблонный Метод конвейера обогащения.
// Распределяет задачи по специализированным обработчикам доменов.
func (s *Service) ProcessFixes(ctx context.Context, req *domain.ApplyFixesRequest, fromCat, toCat string) error {
	s.logger.Debug("dispatching action execution phase", "hash", req.TorrentHash, "category", req.Category.String())

	switch req.Category {
	case domain.CategoryAnime:
		return s.processAnimePipeline(ctx, req, fromCat, toCat)
	case domain.CategorySerial, domain.CategoryKino:
		return s.processStandardPipeline(ctx, req, fromCat, toCat)
	default:
		return fmt.Errorf("processor: unsupported business category %q for action execution", req.Category)
	}
}

func contains(slice []string, val string) bool {
	for _, item := range slice {
		if item == val {
			return true
		}
	}
	return false
}
