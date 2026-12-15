package processor

import (
	"log/slog"

	"zamazka/internal/mediaparse"
)

type Service struct {
	qbit   QBitClient
	repo   MediaRepository
	remux  RemuxRunner
	engine *mediaparse.Engine // Теперь скомпилируется без ошибок
	logger *slog.Logger
}

func NewService(qbit QBitClient, repo MediaRepository, remux RemuxRunner, engine *mediaparse.Engine, logger *slog.Logger) *Service {
	return &Service{
		qbit:   qbit,
		repo:   repo,
		remux:  remux,
		engine: engine,
		logger: logger,
	}
}
