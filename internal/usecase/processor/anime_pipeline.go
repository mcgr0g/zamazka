package processor

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

// processAnimePipeline обрабатывает файлы аниме, упаковывая дорожки в mkvmerge
func (s *Service) processAnimePipeline(ctx context.Context, req *domain.ApplyFixesRequest, fromCat, toCat string) error {
	qbitFiles, err := s.qbit.GetFiles(ctx, req.TorrentHash)
	if err != nil {
		return fmt.Errorf("processor: anime pipeline failed to get files: %w", err)
	}

	videoMap := make(map[string]string)
	audioMap := make(map[string][]string)
	subsMap := make(map[string][]string)

	// Читаем динамические списки расширений продакшена из движка
	videoExts := s.engine.VideoExtensions()
	audioExts := s.engine.AudioExtensions()
	subsExts := s.engine.SubtitleExtensions()

	// Разбираем файлы по бизнес-ролям на основе динамического конфига
	for _, f := range qbitFiles {
		s.classifyAnimeFile(f.Name, req, videoExts, audioExts, subsExts, videoMap, audioMap, subsMap)
	}

	proposal := &domain.RenameProposal{
		TorrentHash:  req.TorrentHash,
		DryRun:       req.DryRun,
		BusinessType: req.Category.String(),
		FromCategory: fromCat,
		ToCategory:   toCat,
	}

	var episodes []domain.AnimeEpisode
	for epNum, videoPath := range videoMap {
		targetName := fmt.Sprintf("%s - S%sE%s", req.Title, req.Season, epNum)
		proposal.ProcessedEpisodes = append(proposal.ProcessedEpisodes, epNum)
		proposal.Proposals = append(proposal.Proposals, domain.FileChange{
			OldPath: videoPath,
			NewPath: targetName + ".mkv",
		})

		episodes = append(episodes, domain.AnimeEpisode{
			EpisodeStr:    epNum,
			TargetName:    targetName,
			VideoPath:     videoPath,
			AudioPaths:    audioMap[epNum],
			SubtitlePaths: subsMap[epNum],
		})
	}

	if jsonLog, errMarshal := json.Marshal(proposal); errMarshal == nil {
		s.logger.Info("calculated rename proposals blueprint", "blueprint_json", string(jsonLog))
	}

	if req.DryRun {
		return nil
	}

	// ИСПРАВЛЕНО: Поддержка двух стратегий (remux или flat_rename) на основе конфигурации
	// По умолчанию берем из параметров, если пусто — выставляем remux
	animeStrategy := req.AnimeStrategy
	if animeStrategy == "" {
		animeStrategy = domain.StrategyRemux
	}

	if animeStrategy == domain.StrategyRemux {
		task := &domain.AnimeTask{
			TorrentHash: req.TorrentHash,
			Title:       req.Title,
			Strategy:    animeStrategy.String(),
			TargetPath:  req.TargetPath,
			Episodes:    episodes,
		}
		// Вызов системной утилиты mkvmerge
		if errRemux := s.remux.Execute(ctx, task); errRemux != nil {
			return fmt.Errorf("processor: anime remux pipeline failed: %w", errRemux)
		}
	} else {
		// ИСПРАВЛЕНО: Ветка flat_rename — просто переименовываем файлы на месте без mkvmerge
		for _, prop := range proposal.Proposals {
			if errRename := s.qbit.RenameFile(ctx, req.TorrentHash, prop.OldPath, prop.NewPath); errRename != nil {
				return fmt.Errorf("processor: flat_rename failed: %w", errRename)
			}
		}
	}

	if errCat := s.qbit.SetCategory(ctx, req.TorrentHash, toCat); errCat != nil {
		return fmt.Errorf("processor: failed to update qbit category for anime: %w", errCat)
	}
	uiTitle := fmt.Sprintf("%s (Сезон %s)", req.Title, req.Season)

	return s.repo.SaveAnime(ctx, &domain.Anime{
		ID:               req.TorrentHash,
		TorrentHash:      req.TorrentHash,
		Title:            uiTitle, // Унифицировано с сериалами для красивого Web UI,
		DetectedBase:     req.Title,
		DetectedParts:    proposal.ProcessedEpisodes,
		Strategy:         animeStrategy.String(),
		Mode:             req.Mode.String(),
		ProcessingStatus: "completed",
		Applied:          true,
		SavePath:         req.TorrentHash,
	})
}

func (s *Service) classifyAnimeFile(filename string, req *domain.ApplyFixesRequest, videoExts, audioExts, subsExts []string, vMap map[string]string, aMap, sMap map[string][]string) {
	ext := strings.ToLower(filepath.Ext(filename))
	cleanName := filepath.Base(filename)
	episodeNum := ""

	// Откуда берется meta["episode"]: Функция ExtractMetadata возвращает мапу,
	// где ключи — это имена групп захвата (наш %e компилируется в (?P<episode>\d+))
	if meta, _, ok := mediaparse.ExtractMetadata(cleanName, req.CustomPattern); ok && meta["episode"] != "" {
		episodeNum = meta["episode"]
	}
	if episodeNum == "" {
		return
	}

	// ИСПРАВЛЕНО: Проверка идет строго по динамическим срезам из конфига
	if contains(videoExts, ext) {
		vMap[episodeNum] = filename
	} else if contains(audioExts, ext) {
		aMap[episodeNum] = append(aMap[episodeNum], filename)
	} else if contains(subsExts, ext) {
		sMap[episodeNum] = append(sMap[episodeNum], filename)
	}
}
