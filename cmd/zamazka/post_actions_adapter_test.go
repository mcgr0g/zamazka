package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type fakeQBPostActionsClient struct {
	qbtypes.Client
	downloads []qbtypes.Download
	files     []qbtypes.File
	listErr   error
	filesErr  error
	renameErr error

	listCategories  []string
	requestedHashes [][]string
	filesHashes     []string
	renameCalls     []renameCall
}

type renameCall struct {
	hash    string
	oldPath string
	newPath string
}

func (f *fakeQBPostActionsClient) GetDownloads(_ context.Context, category string) ([]qbtypes.Download, error) {
	f.listCategories = append(f.listCategories, category)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.downloads, nil
}

func (f *fakeQBPostActionsClient) GetDownloadsByHashes(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
	f.requestedHashes = append(f.requestedHashes, append([]string(nil), hashes...))
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.downloads, nil
}

func (f *fakeQBPostActionsClient) GetFiles(_ context.Context, hash string) ([]qbtypes.File, error) {
	f.filesHashes = append(f.filesHashes, hash)
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return f.files, nil
}

func (f *fakeQBPostActionsClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.renameCalls = append(f.renameCalls, renameCall{hash: hash, oldPath: oldPath, newPath: newPath})
	return f.renameErr
}

func TestNewQBPostActionsAdapterNilClient(t *testing.T) {
	require.Nil(t, newQBPostActionsAdapter(nil))
}

func TestQBPostActionsAdapterInspectWithFilesSuccess(t *testing.T) {
	client := &fakeQBPostActionsClient{
		downloads: []qbtypes.Download{
			{Hash: "other", Name: "Other"},
			{
				Hash:        "abc",
				Name:        "Frieren",
				Category:    "ani-raw",
				SavePath:    "/dl/frieren",
				ContentPath: "/dl/frieren/Season 01",
			},
		},
		files: []qbtypes.File{
			{Name: `Season 01\Ep01.mkv`, Size: 1024},
			{Name: "Season 01/./Ep02.mkv", Size: 2048},
		},
	}
	adapter := newQBPostActionsAdapter(client)

	view, err := adapter.InspectWithFiles(t.Context(), "abc")
	require.NoError(t, err)
	require.True(t, view.Present)
	require.Equal(t, "abc", view.Hash)
	require.Equal(t, "Frieren", view.Name)
	require.Equal(t, "ani-raw", view.Category)
	require.Equal(t, "/dl/frieren", view.SavePath)
	require.Equal(t, "/dl/frieren/Season 01", view.ContentPath)
	require.Equal(t, []domain.InputSnapshotFile{
		{Path: "Season 01/Ep01.mkv", Size: 1024},
		{Path: "Season 01/Ep02.mkv", Size: 2048},
	}, view.Files)
	require.Equal(t, [][]string{{"abc"}}, client.requestedHashes)
	require.Equal(t, []string{"abc"}, client.filesHashes)
}

func TestQBPostActionsAdapterInspectWithFilesMissingTorrent(t *testing.T) {
	client := &fakeQBPostActionsClient{
		downloads: []qbtypes.Download{{Hash: "other"}},
	}
	adapter := newQBPostActionsAdapter(client)

	view, err := adapter.InspectWithFiles(t.Context(), "abc")
	require.NoError(t, err)
	require.False(t, view.Present)
	require.Equal(t, "abc", view.Hash)
	require.Empty(t, view.Files)
	require.Empty(t, client.filesHashes)
}

func TestQBPostActionsAdapterInspectWithFilesErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantErr    error
		hiddenText string
		onGetFls   bool
	}{
		{name: "getDownloads auth error", err: &qbtypes.AuthError{Message: "expired-token-detail"}, wantErr: domain.ErrPostActionQBUnavailable, hiddenText: "expired-token-detail"},
		{name: "getDownloads connection network", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads connection tls", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads connection timeout", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads connection unknown kind", err: &qbtypes.ConnectionError{Kind: "other"}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads deadline exceeded", err: context.DeadlineExceeded, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads canceled", err: context.Canceled, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "getDownloads server rejection", err: errors.New("API error 500: raw-downloads-body"), wantErr: domain.ErrPostActionQBRejected, hiddenText: "raw-downloads-body"},
		{name: "getFiles auth error", err: &qbtypes.AuthError{Message: "files-auth-detail"}, wantErr: domain.ErrPostActionQBUnavailable, hiddenText: "files-auth-detail", onGetFls: true},
		{name: "getFiles connection network", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, wantErr: domain.ErrPostActionQBUnavailable, onGetFls: true},
		{name: "getFiles connection tls", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS}, wantErr: domain.ErrPostActionQBUnavailable, onGetFls: true},
		{name: "getFiles connection timeout", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}, wantErr: domain.ErrPostActionQBUnavailable, onGetFls: true},
		{name: "getFiles deadline exceeded", err: context.DeadlineExceeded, wantErr: domain.ErrPostActionQBUnavailable, onGetFls: true},
		{name: "getFiles canceled", err: context.Canceled, wantErr: domain.ErrPostActionQBUnavailable, onGetFls: true},
		{name: "getFiles server rejection", err: errors.New("API error 500: raw-files-body"), wantErr: domain.ErrPostActionQBRejected, hiddenText: "raw-files-body", onGetFls: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBPostActionsClient{
				downloads: []qbtypes.Download{{Hash: "abc"}},
			}
			if tc.onGetFls {
				client.filesErr = tc.err
			} else {
				client.listErr = tc.err
			}
			adapter := newQBPostActionsAdapter(client)

			_, err := adapter.InspectWithFiles(t.Context(), "abc")
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorIs(t, err, tc.err)
			if errors.Is(tc.wantErr, domain.ErrPostActionQBUnavailable) {
				require.NotErrorIs(t, err, domain.ErrPostActionQBRejected)
				require.NotErrorIs(t, err, domain.ErrPostActionQBOutcomeUnknown)
			}
			if tc.hiddenText != "" {
				require.NotContains(t, err.Error(), tc.hiddenText)
			}
			if !tc.onGetFls {
				require.Empty(t, client.filesHashes)
			}
		})
	}
}

func TestQBPostActionsAdapterRenameFileSuccess(t *testing.T) {
	client := &fakeQBPostActionsClient{}
	adapter := newQBPostActionsAdapter(client)

	err := adapter.RenameFile(t.Context(), "abc", "old.mkv", "new.mkv")
	require.NoError(t, err)
	require.Equal(t, []renameCall{{hash: "abc", oldPath: "old.mkv", newPath: "new.mkv"}}, client.renameCalls)
}

func TestQBPostActionsAdapterRenameFileErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantErr    error
		hiddenText string
	}{
		{name: "auth error", err: &qbtypes.AuthError{Message: "rename-auth-detail"}, wantErr: domain.ErrPostActionQBUnavailable, hiddenText: "rename-auth-detail"},
		{name: "connection network", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionNetwork}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "connection tls", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTLS}, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "canceled", err: context.Canceled, wantErr: domain.ErrPostActionQBUnavailable},
		{name: "connection timeout", err: &qbtypes.ConnectionError{Kind: qbtypes.ConnectionTimeout}, wantErr: domain.ErrPostActionQBOutcomeUnknown},
		{name: "deadline exceeded", err: context.DeadlineExceeded, wantErr: domain.ErrPostActionQBOutcomeUnknown},
		{name: "connection unknown kind", err: &qbtypes.ConnectionError{Kind: "other"}, wantErr: domain.ErrPostActionQBRejected},
		{name: "server 409 rejection", err: errors.New("API error 409: raw-rename-conflict-body"), wantErr: domain.ErrPostActionQBRejected, hiddenText: "raw-rename-conflict-body"},
		{name: "server 500 rejection", err: errors.New("API error 500: raw-rename-error-body"), wantErr: domain.ErrPostActionQBRejected, hiddenText: "raw-rename-error-body"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeQBPostActionsClient{renameErr: tc.err}
			adapter := newQBPostActionsAdapter(client)

			err := adapter.RenameFile(t.Context(), "abc", "old.mkv", "new.mkv")
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorIs(t, err, tc.err)
			if errors.Is(tc.wantErr, domain.ErrPostActionQBOutcomeUnknown) {
				require.NotErrorIs(t, err, domain.ErrPostActionQBRejected)
				require.NotErrorIs(t, err, domain.ErrPostActionQBUnavailable)
			}
			if errors.Is(tc.wantErr, domain.ErrPostActionQBUnavailable) {
				require.NotErrorIs(t, err, domain.ErrPostActionQBRejected)
				require.NotErrorIs(t, err, domain.ErrPostActionQBOutcomeUnknown)
			}
			if tc.hiddenText != "" {
				require.NotContains(t, err.Error(), tc.hiddenText)
			}
		})
	}
}
