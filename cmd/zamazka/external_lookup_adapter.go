package main

import (
	"context"
	"fmt"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

// qbExternalLookupAdapter читает сведения о загрузке и её файлах для внешнего поиска названия
// по всем категориям qBittorrent без требования завершённости или доступа к диску.
type qbExternalLookupAdapter struct {
	base qbAnalysisClient
}

func newQBExternalLookupAdapter(client qbtypes.Client) *qbExternalLookupAdapter {
	if client == nil {
		return nil
	}
	return &qbExternalLookupAdapter{
		base: newQBAnalysisClient(client, "", "", nil),
	}
}

func (a *qbExternalLookupAdapter) GetLookupInput(ctx context.Context, hash string) (domain.ExternalLookupTorrentInput, error) {
	if a == nil {
		return domain.ExternalLookupTorrentInput{}, domain.ErrAnalysisQBittorrentUnavailable
	}

	download, err := a.base.getDownload(ctx, hash)
	if err != nil {
		return domain.ExternalLookupTorrentInput{}, err
	}

	files, err := a.base.getFiles(ctx, hash)
	if err != nil {
		return domain.ExternalLookupTorrentInput{}, err
	}

	filePaths := make([]string, 0, len(files))
	for _, f := range files {
		filePaths = append(filePaths, f.Name)
	}

	return domain.ExternalLookupTorrentInput{
		Name:      download.Name,
		FilePaths: filePaths,
	}, nil
}

type postActionEditLoader interface {
	LoadEditForm(ctx context.Context, key domain.HistoryKey) (*domain.PostActionEditView, error)
}

// postActionLookupAdapter получает исходные пути файлов и доступность записи истории
// для построения запроса внешнего поиска без использования отредактированного названия.
type postActionLookupAdapter struct {
	loader postActionEditLoader
}

func newPostActionLookupAdapter(loader postActionEditLoader) *postActionLookupAdapter {
	if loader == nil {
		return nil
	}
	return &postActionLookupAdapter{loader: loader}
}

func (a *postActionLookupAdapter) GetLookupInput(ctx context.Context, key domain.HistoryKey) (domain.ExternalLookupPostActionInput, error) {
	if a == nil || a.loader == nil {
		return domain.ExternalLookupPostActionInput{}, domain.ErrExternalLookupUnavailable
	}

	view, err := a.loader.LoadEditForm(ctx, key)
	if err != nil {
		return domain.ExternalLookupPostActionInput{}, err
	}
	if view == nil {
		return domain.ExternalLookupPostActionInput{}, fmt.Errorf("%w: empty post-action edit view", domain.ErrExternalLookupUnavailable)
	}

	return domain.ExternalLookupPostActionInput{
		ContentType:   view.ContentType,
		Available:     view.Available,
		BlockedReason: view.BlockedReason,
		// Оставляем RootFolder пустым, чтобы BuildExternalLookupQuery вывел общий корень
		// из неизменных OriginalPaths, а не из отредактированного Title или подкаталога сезона.
		RootFolder:    "",
		OriginalPaths: append([]string(nil), view.OriginalNames...),
	}, nil
}
