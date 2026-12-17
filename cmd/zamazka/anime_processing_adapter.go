package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/usecase/animeprocessing"
)

// qbAnimeProcessingAdapter адаптирует клиент qBittorrent к потребительскому интерфейсу обработки аниме.
type qbAnimeProcessingAdapter struct {
	client qbtypes.Client
}

// newQBAnimeProcessingAdapter создаёт адаптер qBittorrent для сервиса обработки сложных аниме.
func newQBAnimeProcessingAdapter(client qbtypes.Client) animeprocessing.TorrentClient {
	return &qbAnimeProcessingAdapter{client: client}
}

func (a *qbAnimeProcessingAdapter) GetDownload(ctx context.Context, hash string) (animeprocessing.TorrentDownload, error) {
	if a.client == nil {
		return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
	}

	items, err := a.client.GetDownloads(ctx, "")
	if err != nil {
		return animeprocessing.TorrentDownload{}, mapQBAnimeProcessingError(err)
	}

	for i := range items {
		d := &items[i]
		if d.Hash != targetHash {
			continue
		}
		return animeprocessing.TorrentDownload{
			Hash:     d.Hash,
			Name:     d.Name,
			Category: d.Category,
			SavePath: d.SavePath,
			State:    d.State,
			AutoTMM:  d.AutoTMM,
			Tags:     parseQBTags(d.Tags),
		}, nil
	}

	return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
}

func (a *qbAnimeProcessingAdapter) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	if a.client == nil {
		return "", domain.ErrAnimeProcQBittorrentUnavailable
	}

	targetCategory := strings.TrimSpace(category)
	if targetCategory == "" {
		return "", fmt.Errorf("%w: category name is empty", domain.ErrAnimeProcTargetCategoryNotSet)
	}

	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return "", mapQBAnimeProcessingError(err)
	}

	cat, ok := categories[targetCategory]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", domain.ErrAnimeProcTargetCategoryNotSet, targetCategory)
	}

	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", domain.ErrAnimeProcTargetCategoryNotSet, targetCategory)
	}

	return savePath, nil
}

func (a *qbAnimeProcessingAdapter) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	if err := a.client.RenameFile(ctx, strings.TrimSpace(hash), oldPath, newPath); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	return nil
}

func (a *qbAnimeProcessingAdapter) SetCategory(ctx context.Context, hash, category string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	if err := a.client.SetCategory(ctx, strings.TrimSpace(hash), strings.TrimSpace(category)); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	return nil
}

func (a *qbAnimeProcessingAdapter) EnsureTagAndAssign(ctx context.Context, hash, tag string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	trimmedTag := strings.TrimSpace(tag)
	if trimmedTag == "" {
		return errors.New("remux tag is required")
	}

	tags := []string{trimmedTag}
	if err := a.client.CreateTags(ctx, tags); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	if err := a.client.AddTags(ctx, strings.TrimSpace(hash), tags); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	return nil
}

func mapQBAnimeProcessingError(err error) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, err)
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, err)
	}

	return err
}

// remuxRunnerAdapter адаптирует remuxer.MKVMergeRunner к интерфейсу animeprocessing.RemuxRunner.
type remuxRunnerAdapter struct {
	runner *remuxer.MKVMergeRunner
}

// newRemuxRunnerAdapter создаёт адаптер раннера mkvmerge для сервиса обработки аниме.
func newRemuxRunnerAdapter(runner *remuxer.MKVMergeRunner) animeprocessing.RemuxRunner {
	return &remuxRunnerAdapter{runner: runner}
}

func (a *remuxRunnerAdapter) CheckAvailable() error {
	if a.runner == nil {
		return errors.New("remux runner is not configured")
	}
	return a.runner.CheckAvailable()
}

//nolint:gocritic // hugeParam: удовлетворяет контракту animeprocessing.RemuxRunner
func (a *remuxRunnerAdapter) RemuxEpisode(ctx context.Context, in animeprocessing.RemuxEpisodeInput) (animeprocessing.RemuxEpisodeOutput, error) {
	if a.runner == nil {
		return animeprocessing.RemuxEpisodeOutput{}, errors.New("remux runner is not configured")
	}
	out, err := a.runner.RemuxPlanEpisode(ctx, &remuxer.PlanEpisodeInput{
		SourceDir:  in.SourceDir,
		TargetDir:  in.TargetDir,
		TargetName: in.TargetName,
		VideoPath:  in.VideoPath,
		Tracks:     in.Tracks,
		FontPaths:  in.FontPaths,
		TempSubDir: in.TempSubDir,
	})
	if err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	return animeprocessing.RemuxEpisodeOutput{
		FinalPath: out.FinalPath,
		FileSize:  out.FileSize,
	}, nil
}
