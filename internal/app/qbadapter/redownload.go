package qbadapter

import (
	"context"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/usecase/redownload"
)

var (
	_ redownload.TorrentReader = (*qbRedownloadAdapter)(nil)
	_ redownload.PlanApplier   = (*applyRedownloadAdapter)(nil)

	redownloadReadErrorSentinels = errorSentinels{
		auth:        domain.ErrRedownloadQBAuthFailed,
		timeout:     domain.ErrRedownloadQBTimeout,
		unavailable: domain.ErrRedownloadQBUnavailable,
		rejected:    domain.ErrRedownloadQBRejected,
	}
	redownloadFilesErrorSentinels = errorSentinels{
		auth:        domain.ErrRedownloadQBAuthFailed,
		timeout:     domain.ErrRedownloadQBTimeout,
		unavailable: domain.ErrRedownloadQBUnavailable,
		notFound:    domain.ErrRedownloadNotFound,
		rejected:    domain.ErrRedownloadQBRejected,
	}
)

type qbRedownloadAdapter struct {
	client qbtypes.Client
}

// NewRedownload создаёт адаптер qBittorrent для сервиса обнаружения и обработки перезагрузок.
func NewRedownload(client qbtypes.Client) redownload.TorrentReader {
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
		return nil, mapQBError(err, &redownloadReadErrorSentinels)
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
		return nil, mapQBError(err, &redownloadFilesErrorSentinels)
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
	return resolveCategorySavePath(
		ctx,
		a.client,
		category,
		domain.ErrRedownloadQBUnavailable,
		domain.ErrRedownloadQBRejected,
		&redownloadReadErrorSentinels,
	)
}

// RedownloadApplyDelegate представляет сервис применения подтверждённых планов обогащения.
type RedownloadApplyDelegate interface {
	ApplyMovie(ctx context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error)
	ApplySeries(ctx context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error)
	ApplyAnime(ctx context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error)
}

type applyRedownloadAdapter struct {
	svc RedownloadApplyDelegate
}

// NewApplyRedownload создаёт адаптер делегирования перезагрузки в applyprocessing.
func NewApplyRedownload(svc RedownloadApplyDelegate) redownload.PlanApplier {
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
