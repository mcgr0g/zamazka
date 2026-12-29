package qbadapter

import (
	"context"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

var (
	postActionReadErrorSentinels = errorSentinels{
		unavailable: domain.ErrPostActionQBUnavailable,
		rejected:    domain.ErrPostActionQBRejected,
	}
	postActionMutationErrorSentinels = errorSentinels{
		timeout:     domain.ErrPostActionQBOutcomeUnknown,
		unavailable: domain.ErrPostActionQBUnavailable,
		rejected:    domain.ErrPostActionQBRejected,
	}
)

// PostActionsAdapter адаптирует клиент qBittorrent для сервиса пост-действий.
type PostActionsAdapter struct {
	client qbtypes.Client
}

// NewPostActions создаёт адаптер qBittorrent для сервиса пост-действий.
func NewPostActions(client qbtypes.Client) *PostActionsAdapter {
	if client == nil {
		return nil
	}
	return &PostActionsAdapter{client: client}
}

func (a *PostActionsAdapter) InspectWithFiles(ctx context.Context, hash string) (domain.PostActionTorrentView, error) {
	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.PostActionTorrentView{Hash: hash, Present: false}, nil
	}
	downloads, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return domain.PostActionTorrentView{}, mapQBError(err, &postActionReadErrorSentinels)
	}
	for i := range downloads {
		d := &downloads[i]
		if d.Hash != targetHash {
			continue
		}
		rawFiles, err := a.client.GetFiles(ctx, targetHash)
		if err != nil {
			return domain.PostActionTorrentView{}, mapQBError(err, &postActionReadErrorSentinels)
		}
		files := make([]domain.InputSnapshotFile, 0, len(rawFiles))
		for j := range rawFiles {
			files = append(files, domain.InputSnapshotFile{
				Path: domain.NormalizeSnapshotPath(rawFiles[j].Name),
				Size: rawFiles[j].Size,
			})
		}
		return domain.PostActionTorrentView{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			Present:     true,
			Files:       files,
		}, nil
	}
	return domain.PostActionTorrentView{Hash: hash, Present: false}, nil
}

func (a *PostActionsAdapter) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if err := a.client.RenameFile(ctx, hash, oldPath, newPath); err != nil {
		return mapQBError(err, &postActionMutationErrorSentinels)
	}
	return nil
}
