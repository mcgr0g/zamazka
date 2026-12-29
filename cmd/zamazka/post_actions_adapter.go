package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type qbPostActionsAdapter struct {
	client qbtypes.Client
}

func newQBPostActionsAdapter(client qbtypes.Client) *qbPostActionsAdapter {
	if client == nil {
		return nil
	}
	return &qbPostActionsAdapter{client: client}
}

func (a *qbPostActionsAdapter) InspectWithFiles(ctx context.Context, hash string) (domain.PostActionTorrentView, error) {
	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.PostActionTorrentView{Hash: hash, Present: false}, nil
	}
	downloads, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return domain.PostActionTorrentView{}, mapQBPostActionReadError(err)
	}
	for i := range downloads {
		d := &downloads[i]
		if d.Hash != targetHash {
			continue
		}
		rawFiles, err := a.client.GetFiles(ctx, targetHash)
		if err != nil {
			return domain.PostActionTorrentView{}, mapQBPostActionReadError(err)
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

func (a *qbPostActionsAdapter) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if err := a.client.RenameFile(ctx, hash, oldPath, newPath); err != nil {
		return mapQBPostActionMutationError(err)
	}
	return nil
}

func mapQBPostActionReadError(err error) error {
	return mapQBPostActionError(err, false)
}

func mapQBPostActionMutationError(err error) error {
	return mapQBPostActionError(err, true)
}

func mapQBPostActionError(err error, mutation bool) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			if mutation {
				return fmt.Errorf("%w: %w", domain.ErrPostActionQBOutcomeUnknown, safeQBHistoryError{err: err})
			}
			return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
		case qbtypes.ConnectionNetwork, qbtypes.ConnectionTLS:
			return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
		default:
			if !mutation {
				return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
			}
		}
	}

	if errors.Is(err, context.DeadlineExceeded) {
		if mutation {
			return fmt.Errorf("%w: %w", domain.ErrPostActionQBOutcomeUnknown, safeQBHistoryError{err: err})
		}
		return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrPostActionQBUnavailable, safeQBHistoryError{err: err})
	}

	return fmt.Errorf("%w: %w", domain.ErrPostActionQBRejected, safeQBHistoryError{err: err})
}
