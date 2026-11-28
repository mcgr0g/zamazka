package processor

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// processStandardPipeline обрабатывает файлы сериалов и кино.
func (s *Service) processStandardPipeline(ctx context.Context, req *domain.ApplyFixesRequest, fromCat, toCat string) error {
	qbitFiles, err := s.qbit.GetFiles(ctx, req.TorrentHash)
	if err != nil {
		return fmt.Errorf("processor: standard pipeline failed to get files: %w", err)
	}

	// Формируем единый доменный план
	proposal := &domain.RenameProposal{
		TorrentHash:  req.TorrentHash,
		DryRun:       req.DryRun,
		BusinessType: req.Category.String(),
		FromCategory: fromCat,
		ToCategory:   toCat,
	}

	for _, f := range qbitFiles {
		episodeNum := s.resolveEpisodeNumber(f.Name, req)
		if req.Category == domain.CategorySerial {
			proposal.ProcessedEpisodes = append(proposal.ProcessedEpisodes, episodeNum)
		}

		jellyfinName := s.calculateTargetName(f.Name, episodeNum, req)
		dir := filepath.Dir(f.Name)

		proposal.Proposals = append(proposal.Proposals, domain.FileChange{
			OldPath: f.Name,
			NewPath: filepath.Join(dir, jellyfinName),
		})
	}

	// Вывод JSON Dry-Run лога
	if jsonLog, errMarshal := json.Marshal(proposal); errMarshal == nil {
		s.logger.Info("calculated rename proposals blueprint", "blueprint_json", string(jsonLog))
	}

	if req.DryRun {
		return nil
	}

	// Исполнение во внешнем мире (qBit)
	for _, prop := range proposal.Proposals {
		if errRename := s.qbit.RenameFile(ctx, req.TorrentHash, prop.OldPath, prop.NewPath); errRename != nil {
			return fmt.Errorf("processor: qbit failed to rename item: %w", errRename)
		}
	}

	if errCat := s.qbit.SetCategory(ctx, req.TorrentHash, toCat); errCat != nil {
		return fmt.Errorf("processor: qbit failed to update category: %w", errCat)
	}

	// Исполнение во внутреннем мире (SQLite Персистентность)
	return s.commitStandardMetadataToRepo(ctx, req, proposal)
}

func (s *Service) resolveEpisodeNumber(filename string, req *domain.ApplyFixesRequest) string {
	if req.Category != domain.CategorySerial {
		return ""
	}
	cleanFileName := filepath.Base(filename)

	// ИСПРАВЛЕНО: Мы больше не перебираем массивы, а используем утвержденную маску из запроса напрямую
	if meta, _, ok := mediaparse.ExtractMetadata(cleanFileName, req.CustomPattern); ok && meta["episode"] != "" {
		return meta["episode"]
	}
	return "01"
}

func (s *Service) calculateTargetName(filename, episodeNum string, req *domain.ApplyFixesRequest) string {
	ext := filepath.Ext(filename)
	if req.Category == domain.CategorySerial {
		return fmt.Sprintf("%s - S%sE%s%s", req.Title, req.Season, episodeNum, ext)
	}
	// Если года нет (пустая строка), скобки опускаются по конвенции Jellyfin
	if req.Season == "" {
		return fmt.Sprintf("%s%s", req.Title, ext)
	}
	return fmt.Sprintf("%s (%s)%s", req.Title, req.Season, ext)
}

func (s *Service) commitStandardMetadataToRepo(ctx context.Context, req *domain.ApplyFixesRequest, prop *domain.RenameProposal) error {
	if req.Category == domain.CategorySerial {
		// Формируем красивое имя для главного экрана Web UI: "Stranger Things (S05)"
		uiTitle := fmt.Sprintf("%s (S%s)", req.Title, req.Season)

		return s.repo.SaveSerial(ctx, &domain.Serial{
			ID:            req.TorrentHash,
			TorrentHash:   req.TorrentHash,
			Title:         uiTitle,
			DetectedBase:  req.Title,
			CustomPattern: req.CustomPattern,
			DetectedParts: prop.ProcessedEpisodes,
			Mode:          req.Mode.String(),
			Applied:       true,
			SavePath:      req.TorrentHash,
		})
	}

	// ИСПРАВЛЕНО: Добавлено полноценное сохранение фильмов в базу данных
	return s.repo.SaveKino(ctx, &domain.Kino{
		ID:           req.TorrentHash,
		TorrentHash:  req.TorrentHash,
		Title:        req.Title,
		Year:         req.Season,
		DetectedBase: req.Title,
		Mode:         req.Mode.String(),
		Applied:      true,
		SavePath:     req.TorrentHash,
	})
}
