package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/redownload"
)

var (
	_ redownload.TorrentReader = (*qbRedownloadAdapter)(nil)
	_ redownload.PlanApplier   = (*applyRedownloadAdapter)(nil)
)

type qbRedownloadAdapter struct {
	client qbtypes.Client
}

func newQBRedownloadAdapter(client qbtypes.Client) redownload.TorrentReader {
	if client == nil {
		return nil
	}
	return &qbRedownloadAdapter{client: client}
}

func (a *qbRedownloadAdapter) GetAllDownloads(ctx context.Context) ([]redownload.TorrentDownload, error) {
	if a.client == nil {
		return nil, domain.ErrRedownloadQBUnavailable
	}
	raw, err := a.client.GetDownloads(ctx, "")
	if err != nil {
		return nil, mapQBRedownloadError(err, false)
	}
	out := make([]redownload.TorrentDownload, 0, len(raw))
	for i := range raw {
		d := &raw[i]
		out = append(out, redownload.TorrentDownload{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			Size:        d.Size,
			NumFiles:    d.NumFiles,
			AddedOn:     d.AddedOn,
			State:       d.State,
			Progress:    d.Progress,
			AutoTMM:     d.AutoTMM,
			Tags:        parseQBTags(d.Tags),
		})
	}
	return out, nil
}

func (a *qbRedownloadAdapter) GetFiles(ctx context.Context, hash string) ([]domain.InputSnapshotFile, error) {
	if a.client == nil {
		return nil, domain.ErrRedownloadQBUnavailable
	}
	raw, err := a.client.GetFiles(ctx, strings.TrimSpace(hash))
	if err != nil {
		return nil, mapQBRedownloadError(err, true)
	}
	out := make([]domain.InputSnapshotFile, 0, len(raw))
	for i := range raw {
		out = append(out, domain.InputSnapshotFile{
			Path: raw[i].Name,
			Size: raw[i].Size,
		})
	}
	return out, nil
}

func (a *qbRedownloadAdapter) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	if a.client == nil {
		return "", domain.ErrRedownloadQBUnavailable
	}
	target := strings.TrimSpace(category)
	if target == "" {
		return "", fmt.Errorf("%w: category name is empty", domain.ErrRedownloadQBRejected)
	}
	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return "", mapQBRedownloadError(err, false)
	}
	cat, ok := categories[target]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", domain.ErrRedownloadQBRejected, target)
	}
	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", domain.ErrRedownloadQBRejected, target)
	}
	return savePath, nil
}

func mapQBRedownloadError(err error, allowNotFound bool) error {
	if err == nil {
		return nil
	}
	safeErr := safeQBHistoryError{err: err}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrRedownloadQBAuthFailed, safeErr)
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		if connErr.Kind == qbtypes.ConnectionTimeout {
			return fmt.Errorf("%w: %w", domain.ErrRedownloadQBTimeout, safeErr)
		}
		return fmt.Errorf("%w: %w", domain.ErrRedownloadQBUnavailable, safeErr)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", domain.ErrRedownloadQBTimeout, safeErr)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrRedownloadQBUnavailable, safeErr)
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return fmt.Errorf("%w: %w", domain.ErrRedownloadQBTimeout, safeErr)
		}
		return fmt.Errorf("%w: %w", domain.ErrRedownloadQBUnavailable, safeErr)
	}

	if allowNotFound && isQBNotFoundError(err) {
		return fmt.Errorf("%w: %w", domain.ErrRedownloadNotFound, safeErr)
	}
	return fmt.Errorf("%w: %w", domain.ErrRedownloadQBRejected, safeErr)
}

type redownloadApplyDelegate interface {
	ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
}

type applyRedownloadAdapter struct {
	svc redownloadApplyDelegate
}

func newApplyRedownloadAdapter(svc redownloadApplyDelegate) redownload.PlanApplier {
	if svc == nil {
		return nil
	}
	return &applyRedownloadAdapter{svc: svc}
}

func (a *applyRedownloadAdapter) ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	return a.svc.ApplyMovie(ctx, req)
}

func (a *applyRedownloadAdapter) ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	return a.svc.ApplySeries(ctx, req)
}

func (a *applyRedownloadAdapter) ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	return a.svc.ApplyAnime(ctx, req)
}
