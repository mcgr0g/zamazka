package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type qbHistoryAdapter struct {
	client qbtypes.Client
}

func newQBHistoryAdapter(client qbtypes.Client) *qbHistoryAdapter {
	if client == nil {
		return nil
	}
	return &qbHistoryAdapter{client: client}
}

func (a *qbHistoryAdapter) Inspect(ctx context.Context, hash string) (domain.HistoryTorrentView, error) {
	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
	}
	downloads, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return domain.HistoryTorrentView{}, mapQBHistoryReadError(err)
	}
	for i := range downloads {
		d := &downloads[i]
		if d.Hash != targetHash {
			continue
		}
		return domain.HistoryTorrentView{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			Tags:        parseQBTags(d.Tags),
			Present:     true,
		}, nil
	}
	return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
}

func (a *qbHistoryAdapter) DeleteWithFiles(ctx context.Context, hash string) error {
	view, err := a.Inspect(ctx, hash)
	if err != nil {
		return err
	}
	if !view.Present {
		return domain.ErrHistoryTorrentAbsent
	}
	if err := a.client.Delete(ctx, hash, true); err != nil {
		return mapQBHistoryDeleteError(err)
	}
	return nil
}

func (a *qbHistoryAdapter) RemoveTag(ctx context.Context, hash, tag string) error {
	view, err := a.Inspect(ctx, hash)
	if err != nil {
		return err
	}
	if !view.Present {
		return nil
	}
	matched := domain.MatchingRemuxTags(view.Tags, tag)
	if len(matched) == 0 {
		return nil
	}
	if err := a.client.RemoveTags(ctx, hash, matched); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTagRemoveFailed, mapQBHistoryDeleteError(err))
	}
	return nil
}

func mapQBHistoryReadError(err error) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentUnavailable, safeQBHistoryError{err: err})
	}
	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentUnavailable, safeQBHistoryError{err: err})
	}
	return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentRejected, safeQBHistoryError{err: err})
}

func mapQBHistoryDeleteError(err error) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentUnavailable, safeQBHistoryError{err: err})
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentOutcomeUnknown, safeQBHistoryError{err: err})
		case qbtypes.ConnectionNetwork, qbtypes.ConnectionTLS:
			return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentUnavailable, safeQBHistoryError{err: err})
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentOutcomeUnknown, safeQBHistoryError{err: err})
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentUnavailable, safeQBHistoryError{err: err})
	}

	return fmt.Errorf("%w: %w", domain.ErrHistoryTorrentRejected, safeQBHistoryError{err: err})
}

// safeQBHistoryError скрывает сырой текст ответа клиента от пользовательских
// ошибок, сохраняя исходную причину для errors.As/errors.Is.
type safeQBHistoryError struct {
	err error
}

func (e safeQBHistoryError) Error() string {
	if e.err == nil {
		return "qbittorrent client error"
	}
	// Безопасное описание без сырого тела ответа: только категория/тип ошибки.
	var authErr *qbtypes.AuthError
	if errors.As(e.err, &authErr) {
		return "qbittorrent authentication failed"
	}
	var connErr *qbtypes.ConnectionError
	if errors.As(e.err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			return "qbittorrent connection timed out"
		case qbtypes.ConnectionTLS:
			return "qbittorrent TLS connection failed"
		default:
			return "qbittorrent network connection failed"
		}
	}
	if errors.Is(e.err, context.DeadlineExceeded) {
		return "qbittorrent request timed out"
	}
	if errors.Is(e.err, context.Canceled) {
		return "qbittorrent request canceled"
	}
	return "qbittorrent request failed"
}

func (e safeQBHistoryError) Unwrap() error {
	return e.err
}
