package processinghistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

const (
	remuxKeyStr = "anime/a2"
	flatKeyStr  = "anime/a1"
)

func remuxFixture() *serviceFixture {
	f := newFixture(map[string]*domain.CompletedEnrichment{
		remuxKeyStr: remuxEnrichment(),
	})
	f.torrents.views["hash-a2"] = domain.HistoryTorrentView{
		Hash: "hash-a2", Name: "Frieren", Category: "ani-raw",
		SavePath: "/dl/anime/frieren", Tags: []string{"zamazano"}, Present: true,
	}
	// Шаги очистки, которые вернул бы реальный Cleaner для двух областей факта.
	f.cleanup.stepsByRoot["/dl/anime/frieren"] = []domain.HistoryStep{
		{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: "/dl/anime/frieren/.ignore"},
		{Kind: domain.HistoryStepDirCleanup, Outcome: domain.HistoryStepDone, Target: "/dl/anime/frieren"},
	}
	f.cleanup.stepsByRoot["/media/anime/frieren"] = []domain.HistoryStep{
		{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: "/media/anime/frieren/S01E01.mkv"},
	}
	return f
}

func flatFixture() *serviceFixture {
	f := newFixture(map[string]*domain.CompletedEnrichment{
		flatKeyStr: flatRenameEnrichment(),
	})
	f.torrents.views["hash-a1"] = domain.HistoryTorrentView{
		Hash: "hash-a1", Name: "Flat", Category: "ani-raw",
		SavePath: "/dl/anime/flat", Present: true,
	}
	return f
}

func remuxCommand(action domain.HistoryAction, revision domain.HistoryRevision) domain.HistoryCommand {
	return domain.HistoryCommand{
		Key:      domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"},
		Revision: revision,
		Action:   action,
	}
}

func flatCommand(action domain.HistoryAction) domain.HistoryCommand {
	return domain.HistoryCommand{
		Key:      domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"},
		Revision: "rev-a1",
		Action:   action,
	}
}

func TestExecuteForgetRemovesOnlyLocalRecord(t *testing.T) {
	f := remuxFixture()

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Len(t, outcome.Steps, 1)
	require.Equal(t, domain.HistoryStepHistoryDelete, outcome.Steps[0].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[0].Outcome)

	// «Забыть» не обращается ни к qBittorrent, ни к файловой системе.
	require.Empty(t, f.torrents.inspectCalls)
	require.Empty(t, f.torrents.deleteCalls)
	require.Empty(t, f.torrents.tagCalls)
	require.Zero(t, f.cleanup.inspectCalls)
	require.Zero(t, f.cleanup.cleanupCalls)

	require.Len(t, f.repo.removed, 1)
	require.Equal(t, domain.HistoryRevision("rev-a2"), f.repo.removed[0].Revision)
}

func TestExecuteForgetWorksOffline(t *testing.T) {
	f := remuxFixture()
	// Клиент недоступен: Inspect возвращает ошибку, но Forget не должен его вызывать.
	f.torrents.inspectErr["hash-a2"] = domain.ErrHistoryTorrentUnavailable

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Empty(t, f.torrents.inspectCalls)
}

func TestExecuteForgetKeepsRecordOnDBError(t *testing.T) {
	f := remuxFixture()
	f.repo.removeErr[remuxKeyStr] = errors.New("database is locked")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, "rev-a2"))
	require.Error(t, err)
	require.False(t, outcome.HistoryRemoved)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
}

func TestExecuteLocksHashForEveryAction(t *testing.T) {
	cases := []struct {
		name   string
		setup  func() *serviceFixture
		action domain.HistoryAction
	}{
		{name: "forget", setup: remuxFixture, action: domain.HistoryActionForget},
		{name: "delete", setup: remuxFixture, action: domain.HistoryActionDelete},
		{name: "delete-remux-files", setup: remuxFixture, action: domain.HistoryActionDeleteRemuxFiles},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.setup()
			_, err := f.service.Execute(context.Background(), remuxCommand(tc.action, "rev-a2"))
			require.NoError(t, err)
			require.Equal(t, []string{"hash-a2"}, f.guard.locked)
			require.Equal(t, 1, f.guard.released)
		})
	}
}

func TestExecuteStopsWhenLockFails(t *testing.T) {
	f := remuxFixture()
	f.guard.lockErr = errors.New("lock unavailable")

	_, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, "rev-a2"))
	require.Error(t, err)
	require.Empty(t, f.repo.removed)
}

func TestExecuteDeleteAllHappyPath(t *testing.T) {
	f := remuxFixture()

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Empty(t, outcome.ProblemPaths)

	// Порядок шагов: проверка → удаление загрузки → зачистка → удаление записи.
	require.Len(t, outcome.Steps, 6)
	require.Equal(t, domain.HistoryStepTorrentInspect, outcome.Steps[0].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[0].Outcome)
	require.Equal(t, domain.HistoryStepTorrentDelete, outcome.Steps[1].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[1].Outcome)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[2].Kind)
	require.Equal(t, domain.HistoryStepHistoryDelete, outcome.Steps[5].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[5].Outcome)

	// Две области из факта: каталог загрузки (.ignore) и медиатека (результат).
	require.Equal(t, []string{"hash-a2"}, f.torrents.inspectCalls)
	require.Equal(t, []string{"hash-a2"}, f.torrents.deleteCalls)
	require.Equal(t, 2, f.cleanup.cleanupCalls)
	require.Len(t, f.cleanup.scopes, 2)
	require.Equal(t, domain.CategoryAnime, f.repo.removed[0].Key.ContentType)
	require.Equal(t, domain.HistoryRevision("rev-a2"), f.repo.removed[0].Revision)
}

func TestExecuteDeleteAllCleansBothScopesWithArtifacts(t *testing.T) {
	f := remuxFixture()

	_, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.NoError(t, err)

	byRoot := map[string]domain.HistoryScope{}
	for i := range f.cleanup.scopes {
		byRoot[f.cleanup.scopes[i].Root] = f.cleanup.scopes[i]
	}
	require.Len(t, byRoot, 2)

	dl := byRoot["/dl/anime/frieren"]
	require.Len(t, dl.Paths, 1)
	require.Equal(t, "/dl/anime/frieren/.ignore", dl.Paths[0].Path)
	require.Equal(t, domain.ArtifactIgnoreFile, dl.Paths[0].Kind)
	require.Equal(t, []string{"/dl/anime/frieren"}, dl.PrivateDirs)

	media := byRoot["/media/anime/frieren"]
	require.Len(t, media.Paths, 1)
	require.Equal(t, "/media/anime/frieren/S01E01.mkv", media.Paths[0].Path)
	require.Equal(t, domain.ArtifactRemuxEpisode, media.Paths[0].Kind)
	require.Equal(t, int64(100), media.Paths[0].Identity.Size)
}

func TestExecuteDeleteAllAbsentTorrentContinuesCleanup(t *testing.T) {
	f := remuxFixture()
	delete(f.torrents.views, "hash-a2")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)

	// Подтверждённое отсутствие: повторное удаление не отправляется.
	require.Empty(t, f.torrents.deleteCalls)
	require.Contains(t, outcome.Warnings, "torrent_absent")
	require.Equal(t, domain.HistoryStepAlreadyAbsent, outcome.Steps[0].Outcome)
	require.Equal(t, 2, f.cleanup.cleanupCalls)
	require.Len(t, f.repo.removed, 1)
}

func TestExecuteDeleteAllStopsWhenInspectUnavailable(t *testing.T) {
	f := remuxFixture()
	f.torrents.inspectErr["hash-a2"] = domain.ErrHistoryTorrentUnavailable

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.torrents.deleteCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)

	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
	require.Equal(t, domain.HistoryStepTorrentInspect, outcome.Steps[0].Kind)
}

func TestExecuteDeleteAllStopsOnDeleteTimeout(t *testing.T) {
	f := remuxFixture()
	f.torrents.deleteErr["hash-a2"] = domain.ErrHistoryTorrentOutcomeUnknown

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTorrentOutcomeUnknown)
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)

	// Таймаут: исход удаления неизвестен, локальная зачистка не начата.
	require.Equal(t, domain.HistoryStepUnknown, outcome.Steps[1].Outcome)
}

func TestExecuteDeleteAllStopsOnDeleteRejected(t *testing.T) {
	f := remuxFixture()
	f.torrents.deleteErr["hash-a2"] = domain.ErrHistoryTorrentRejected

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTorrentRejected)
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[1].Outcome)
}

func TestExecuteDeleteAllContinuesWhenDeleteRacedAbsent(t *testing.T) {
	f := remuxFixture()
	f.torrents.deleteErr["hash-a2"] = domain.ErrHistoryTorrentAbsent

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Contains(t, outcome.Warnings, "torrent_absent")
	require.Equal(t, domain.HistoryStepAlreadyAbsent, outcome.Steps[1].Outcome)
	require.Equal(t, 2, f.cleanup.cleanupCalls)
	require.Len(t, f.repo.removed, 1)
}

func TestExecuteDeleteAllCleanupFailureKeepsRecord(t *testing.T) {
	f := remuxFixture()
	f.cleanup.cleanupErr = &domain.HistoryCleanupError{
		ProblemPaths: []string{"/dl/anime/frieren/.ignore"},
		Err:          errors.New("permission denied"),
	}

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryCleanupFailed)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.repo.removed)
	require.Equal(t, []string{"/dl/anime/frieren/.ignore"}, outcome.ProblemPaths)
}

func TestExecuteDeleteAllCommitFailureKeepsRecord(t *testing.T) {
	f := remuxFixture()
	f.repo.removeErr[remuxKeyStr] = errors.New("disk I/O error")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.Error(t, err)
	require.False(t, outcome.HistoryRemoved)

	// Внешние эффекты не откатываются: загрузка удалена, зачистка выполнена.
	require.Len(t, f.torrents.deleteCalls, 1)
	require.Equal(t, 2, f.cleanup.cleanupCalls)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[1].Outcome)
	require.Equal(t, domain.HistoryStepTorrentDelete, outcome.Steps[1].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[4].Outcome)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[4].Kind)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[5].Outcome)
}

func TestExecuteDeleteAllStaleRevisionRejectedBeforeMutations(t *testing.T) {
	f := remuxFixture()

	_, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-old"))
	require.ErrorIs(t, err, domain.ErrHistoryRevisionConflict)
	require.Empty(t, f.torrents.inspectCalls)
	require.Zero(t, f.cleanup.inspectCalls)
	require.Empty(t, f.repo.removed)
}

func TestExecuteDeleteAllBlocksUncoveredArtifact(t *testing.T) {
	f := remuxFixture()
	// Артефакт без зарегистрированной области: владение не доказано.
	agg := f.repo.completed[remuxKeyStr]
	agg.Artifacts = append(agg.Artifacts, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: "hash-a2",
		Kind:        domain.ArtifactPosterFile,
		FilePath:    "/media/posters/frieren.jpg",
		Identity:    domain.FileIdentity{Size: 10, ModTimeUnixNano: 1},
	})

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.torrents.inspectCalls)
	require.Empty(t, f.torrents.deleteCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[0].Kind)
}

func TestExecuteDeleteAllInspectPathsBlocksScopeConflict(t *testing.T) {
	f := remuxFixture()
	f.cleanup.inspectErr = domain.ErrHistoryScopeConflict

	_, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.Empty(t, f.torrents.inspectCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
}

func TestExecuteDeleteRemuxOnlyRemovesRemuxFilesAndTag(t *testing.T) {
	f := remuxFixture()

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)

	// Исходник сохранён: удаление загрузки не отправлялось.
	require.Empty(t, f.torrents.deleteCalls)
	require.Equal(t, [][2]string{{"hash-a2", "zamazano"}}, f.torrents.tagCalls)

	// Очищается только медиатека: .ignore из каталога загрузки не затрагивается.
	require.Equal(t, 1, f.cleanup.cleanupCalls)
	require.Len(t, f.cleanup.scopes, 1)
	require.Equal(t, "/media/anime/frieren", f.cleanup.scopes[0].Root)
	require.Len(t, f.cleanup.scopes[0].Paths, 1)
	require.Equal(t, domain.ArtifactRemuxEpisode, f.cleanup.scopes[0].Paths[0].Kind)

	require.Len(t, outcome.Steps, 4)
	require.Equal(t, domain.HistoryStepTorrentInspect, outcome.Steps[0].Kind)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[1].Kind)
	require.Equal(t, domain.HistoryStepTagRemove, outcome.Steps[2].Kind)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[2].Outcome)
	require.Equal(t, domain.HistoryStepHistoryDelete, outcome.Steps[3].Kind)
}

func TestExecuteDeleteRemuxOnlyIncludesPostActionArtifactsInsideMediaRoot(t *testing.T) {
	f := remuxFixture()
	agg := f.repo.completed[remuxKeyStr]
	agg.Artifacts = append(agg.Artifacts,
		domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: "hash-a2",
			Kind:        domain.ArtifactPosterFile,
			FilePath:    "/media/anime/frieren/poster.jpg",
			Identity:    domain.FileIdentity{Size: 42, ModTimeUnixNano: 555},
		},
		domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: "hash-a2",
			Kind:        domain.ArtifactNFOFile,
			FilePath:    "/media/anime/frieren/S01E01.nfo",
			Identity:    domain.FileIdentity{Size: 24, ModTimeUnixNano: 666},
		},
		domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: "hash-a2",
			Kind:        domain.ArtifactPosterFile,
			FilePath:    "/dl/anime/frieren/poster.jpg",
			Identity:    domain.FileIdentity{Size: 12, ModTimeUnixNano: 777},
		},
	)

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Len(t, f.cleanup.scopes, 1)

	got := f.cleanup.scopes[0]
	require.Equal(t, "/media/anime/frieren", got.Root)
	require.Equal(t, []domain.HistoryPath{
		{
			Path:     "/media/anime/frieren/S01E01.mkv",
			Kind:     domain.ArtifactRemuxEpisode,
			Identity: domain.FileIdentity{Size: 100, ModTimeUnixNano: 111},
		},
		{
			Path:     "/media/anime/frieren/poster.jpg",
			Kind:     domain.ArtifactPosterFile,
			Identity: domain.FileIdentity{Size: 42, ModTimeUnixNano: 555},
		},
		{
			Path:     "/media/anime/frieren/S01E01.nfo",
			Kind:     domain.ArtifactNFOFile,
			Identity: domain.FileIdentity{Size: 24, ModTimeUnixNano: 666},
		},
	}, got.Paths)
}

func TestExecuteDeleteRemuxOnlySkipsTagWhenSourceAbsent(t *testing.T) {
	f := remuxFixture()
	delete(f.torrents.views, "hash-a2")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)

	// Исходная загрузка отсутствует: тег не снимается, зачистка и удаление записи выполняются.
	require.Empty(t, f.torrents.tagCalls)
	require.Contains(t, outcome.Warnings, "source_torrent_absent")
	require.Equal(t, domain.HistoryStepNotPerformed, outcome.Steps[2].Outcome)
	require.Equal(t, domain.HistoryStepTagRemove, outcome.Steps[2].Kind)
	require.Equal(t, 1, f.cleanup.cleanupCalls)
	require.Len(t, f.repo.removed, 1)
}

func TestExecuteDeleteRemuxOnlyStopsWhenInspectUnavailable(t *testing.T) {
	f := remuxFixture()
	f.torrents.inspectErr["hash-a2"] = domain.ErrHistoryTorrentUnavailable

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
	require.Equal(t, domain.HistoryStepTorrentInspect, outcome.Steps[0].Kind)
}

func TestExecuteDeleteRemuxOnlyStopsOnInspectPathsConflict(t *testing.T) {
	f := remuxFixture()
	f.cleanup.inspectErr = domain.ErrHistoryScopeConflict

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.torrents.inspectCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
	require.Equal(t, domain.HistoryStepFileCleanup, outcome.Steps[0].Kind)
}

func TestExecuteDeleteRemuxOnlyCleanupFailureKeepsRecord(t *testing.T) {
	f := remuxFixture()
	f.cleanup.cleanupErr = &domain.HistoryCleanupError{
		ProblemPaths: []string{"/media/anime/frieren/S01E01.mkv"},
		Err:          errors.New("permission denied"),
	}

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryCleanupFailed)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.repo.removed)

	// Остановка до снятия тега: зачистка неуспешна, исходник остаётся с тегом.
	require.Empty(t, f.torrents.tagCalls)
	require.Equal(t, []string{"/media/anime/frieren/S01E01.mkv"}, outcome.ProblemPaths)
}

func TestExecuteDeleteRemuxOnlyCommitFailureKeepsRecord(t *testing.T) {
	f := remuxFixture()
	f.repo.removeErr[remuxKeyStr] = errors.New("disk I/O error")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.Error(t, err)
	require.False(t, outcome.HistoryRemoved)

	// Выполненная часть отражена: зачистка и снятие тега прошли, запись осталась.
	require.Equal(t, 1, f.cleanup.cleanupCalls)
	require.Len(t, f.torrents.tagCalls, 1)
	require.Equal(t, domain.HistoryStepDone, outcome.Steps[2].Outcome)
	require.Equal(t, domain.HistoryStepTagRemove, outcome.Steps[2].Kind)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[3].Outcome)
	require.Equal(t, domain.HistoryStepHistoryDelete, outcome.Steps[3].Kind)
}

func TestExecuteForgetStaleRevisionRejected(t *testing.T) {
	f := remuxFixture()

	_, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, "rev-old"))
	require.ErrorIs(t, err, domain.ErrHistoryRevisionConflict)
	require.Empty(t, f.repo.removed)
	require.Empty(t, f.torrents.inspectCalls)
	require.Zero(t, f.cleanup.inspectCalls)
}

func TestExecuteDeleteRemuxOnlyKeepsRecordOnTagFailure(t *testing.T) {
	f := remuxFixture()
	f.torrents.tagErr["zamazano"] = domain.ErrHistoryTagRemoveFailed

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTagRemoveFailed)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.repo.removed)

	// Зачистка медиатеки фактически выполнена, тег не снят: исход показывает выполненную часть.
	require.Equal(t, 1, f.cleanup.cleanupCalls)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[2].Outcome)
}

func TestExecuteDeleteRemuxOnlyTagFailurePreservesCause(t *testing.T) {
	f := remuxFixture()
	// Клиент недоступен во внутреннем Inspect RemoveTag: причина должна сохраниться,
	// чтобы веб-слой различал 503 (недоступность) и 502 (отказ).
	f.torrents.tagErr["zamazano"] = domain.ErrHistoryTorrentUnavailable

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTagRemoveFailed)
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)
	require.False(t, outcome.HistoryRemoved)
	require.Empty(t, f.repo.removed)
}

func TestExecuteDeleteRemuxOnlyRejectedForFlatRename(t *testing.T) {
	f := flatFixture()

	_, err := f.service.Execute(context.Background(), flatCommand(domain.HistoryActionDeleteRemuxFiles))
	require.ErrorIs(t, err, domain.ErrHistoryActionNotAllowed)
	require.Empty(t, f.torrents.inspectCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
}

func TestExecuteDeleteRemuxOnlyRequiresMediaRoot(t *testing.T) {
	f := remuxFixture()
	// Факт без подтверждённого корня медиатеки: владение результатами не доказано.
	agg := f.repo.completed[remuxKeyStr]
	agg.Fact.Scopes = []domain.HistoryScope{{Root: "/dl/anime/frieren"}}

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
}

func TestExecuteDeleteRemuxOnlyRejectsRemuxArtifactOutsideMediaRoot(t *testing.T) {
	f := remuxFixture()
	// Remux-артефакт лежит вне подтверждённого корня медиатеки: владение не доказано.
	agg := f.repo.completed[remuxKeyStr]
	agg.Artifacts[0].FilePath = "/media/other/frieren/S01E01.mkv"

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.Contains(t, err.Error(), "/media/other/frieren/S01E01.mkv")
	require.False(t, outcome.HistoryRemoved)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Empty(t, f.repo.removed)
	require.Equal(t, domain.HistoryStepError, outcome.Steps[0].Outcome)
}

func TestExecuteInvalidCommandsRejected(t *testing.T) {
	f := remuxFixture()

	// Невалидный ключ.
	_, err := f.service.Execute(context.Background(), domain.HistoryCommand{
		Key: domain.HistoryKey{ContentType: "phone", ID: "a2"}, Revision: "rev-a2", Action: domain.HistoryActionForget,
	})
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)

	// Пустая ревизия.
	_, err = f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionForget, ""))
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)

	// Неизвестное действие.
	_, err = f.service.Execute(context.Background(), remuxCommand(domain.HistoryAction("purge"), "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryActionNotAllowed)

	// Ни одна валидация не дошла до записи.
	require.Empty(t, f.repo.removed)
	require.Zero(t, f.cleanup.cleanupCalls)
}

func TestExecuteMissingEntryRejected(t *testing.T) {
	f := newFixture(nil)

	_, err := f.service.Execute(context.Background(), domain.HistoryCommand{
		Key:      domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "missing"},
		Revision: "rev-1",
		Action:   domain.HistoryActionForget,
	})
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)
	require.Empty(t, f.repo.removed)
}

type blockingGuard struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newBlockingGuard() *blockingGuard {
	return &blockingGuard{locks: map[string]*sync.Mutex{}}
}

func (g *blockingGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.mu.Lock()
	m, ok := g.locks[hash]
	if !ok {
		m = &sync.Mutex{}
		g.locks[hash] = m
	}
	g.mu.Unlock()
	m.Lock()
	return func() { m.Unlock() }, nil
}

type hookRepo struct {
	*fakeRepo
	onGet func(call int)
	calls int
	mu    sync.Mutex
}

func (r *hookRepo) GetCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	r.mu.Lock()
	r.calls++
	call := r.calls
	fn := r.onGet
	r.mu.Unlock()
	if fn != nil {
		fn(call)
	}
	return r.fakeRepo.GetCompleted(ctx, key)
}

func TestExecuteRechecksRevisionUnderLock(t *testing.T) {
	cases := []struct {
		name   string
		action domain.HistoryAction
	}{
		{name: "delete", action: domain.HistoryActionDelete},
		{name: "forget", action: domain.HistoryActionForget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := remuxFixture()
			guard := newBlockingGuard()
			repo := &hookRepo{fakeRepo: base.repo}
			// До захвата блокировки возвращаем rev-a2; другая операция успевает сменить ревизию.
			releaseOther, err := guard.Lock(context.Background(), "hash-a2")
			require.NoError(t, err)

			firstReadDone := make(chan struct{})
			repo.onGet = func(call int) {
				if call == 1 {
					close(firstReadDone)
				}
			}

			svc, err := NewService(repo, base.torrents, base.cleanup, guard, nil)
			require.NoError(t, err)

			errCh := make(chan error, 1)
			go func() {
				_, execErr := svc.Execute(context.Background(), remuxCommand(tc.action, "rev-a2"))
				errCh <- execErr
			}()

			select {
			case <-firstReadDone:
			case <-time.After(5 * time.Second):
				t.Fatal("first repository read did not complete before timeout")
			}
			// Меняем ревизию пока первая горутина ждёт блокировку.
			base.repo.mu.Lock()
			agg := base.repo.completed[remuxKeyStr]
			updated := *agg
			updated.Summary.Revision = "rev-new"
			updated.Fact.Revision = "rev-new"
			base.repo.completed[remuxKeyStr] = &updated
			base.repo.mu.Unlock()
			releaseOther()

			execErr := <-errCh
			require.ErrorIs(t, execErr, domain.ErrHistoryRevisionConflict)
			require.Empty(t, base.torrents.inspectCalls)
			require.Empty(t, base.torrents.deleteCalls)
			require.Zero(t, base.cleanup.cleanupCalls)
			require.Empty(t, base.repo.removed)
		})
	}
}

func TestExecuteDeleteAllWithZeroExternalFiles(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k1"}
	agg := &domain.CompletedEnrichment{
		Summary: domain.HistorySummary{
			HistorySummaryData: domain.HistorySummaryData{Title: "Kino", BasePath: "/dl/kino/film"},
			Key:                key,
			TorrentHash:        "hash-k1",
			Revision:           "rev-k1",
		},
		Fact: domain.EnrichmentFact{
			ReportVersion: domain.HistoryReportVersion,
			Revision:      "rev-k1",
		},
		Artifacts: nil,
	}
	f := newFixture(map[string]*domain.CompletedEnrichment{key.String(): agg})
	f.torrents.views["hash-k1"] = domain.HistoryTorrentView{Hash: "hash-k1", Present: true}

	outcome, err := f.service.Execute(context.Background(), domain.HistoryCommand{
		Key:      key,
		Revision: "rev-k1",
		Action:   domain.HistoryActionDelete,
	})
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Equal(t, []string{"hash-k1"}, f.torrents.deleteCalls)
	require.Zero(t, f.cleanup.cleanupCalls)
	require.Len(t, f.repo.removed, 1)
}

func TestExecuteDeleteRemuxOnlyPreservesPrivateDirsSharedPathsAndDifferentRoot(t *testing.T) {
	f := remuxFixture()
	agg := f.repo.completed[remuxKeyStr]
	agg.Fact.Scopes = []domain.HistoryScope{
		{
			Root:        "/dl/anime/frieren",
			MediaRoot:   "/media/anime/frieren",
			PrivateDirs: []string{"/dl/anime/frieren", "/media/anime/frieren", "/media/anime/frieren/Season 1"},
			SharedPaths: []string{"/dl/anime/shared", "/media/anime/frieren/common"},
		},
	}

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Len(t, f.cleanup.scopes, 1)
	got := f.cleanup.scopes[0]
	require.Equal(t, "/media/anime/frieren", got.Root)
	require.Equal(t, "/media/anime/frieren", got.MediaRoot)
	require.Equal(t, []string{"/media/anime/frieren/Season 1"}, got.PrivateDirs)
	require.Equal(t, []string{"/media/anime/frieren/common"}, got.SharedPaths)
}

func TestExecuteDeleteAllWarnsOnAlreadyAbsentCleanupStep(t *testing.T) {
	f := remuxFixture()
	f.cleanup.stepsByRoot["/media/anime/frieren"] = []domain.HistoryStep{
		{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepAlreadyAbsent, Target: "/media/anime/frieren/S01E01.mkv"},
	}

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.NotEmpty(t, outcome.Warnings)
	require.Contains(t, outcome.Warnings, "cleanup_path_absent")
}

func TestExecuteDeleteAllCleanupErrorWithoutStepsMarksOutcomeFailed(t *testing.T) {
	f := remuxFixture()
	f.cleanup.stepsByRoot = map[string][]domain.HistoryStep{}
	f.cleanup.cleanupErr = errors.New("open root failed")

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryCleanupFailed)
	require.True(t, outcome.Failed())
	require.False(t, outcome.HistoryRemoved)
}

func TestExecuteDeleteRemuxOnlySkipsEmptyTag(t *testing.T) {
	f := remuxFixture()
	agg := f.repo.completed[remuxKeyStr]
	agg.Fact.Tag = ""
	agg.Summary.RemuxTag = ""

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Empty(t, f.torrents.tagCalls)
	require.Equal(t, domain.HistoryStepTagRemove, outcome.Steps[2].Kind)
	require.Equal(t, domain.HistoryStepNotPerformed, outcome.Steps[2].Outcome)
}

func TestExecuteDeleteRemuxOnlyFallsBackToSummaryRemuxTag(t *testing.T) {
	f := remuxFixture()
	agg := f.repo.completed[remuxKeyStr]
	agg.Fact.Tag = ""
	agg.Summary.RemuxTag = "custom-tag"

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDeleteRemuxFiles, "rev-a2"))
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Equal(t, [][2]string{{"hash-a2", "custom-tag"}}, f.torrents.tagCalls)
}

func TestExecuteRejectsEmptyTorrentHashBeforeInspect(t *testing.T) {
	f := remuxFixture()
	f.repo.completed[remuxKeyStr].Summary.TorrentHash = ""

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.Error(t, err)
	require.True(t, outcome.Failed())
	require.Empty(t, f.torrents.inspectCalls)
}

func TestExecuteDeleteAllScopeErrorsMarkOutcomeFailed(t *testing.T) {
	f := remuxFixture()
	f.cleanup.inspectErr = domain.ErrHistoryScopeConflict

	outcome, err := f.service.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryScopeConflict)
	require.True(t, outcome.Failed())
	require.False(t, outcome.HistoryRemoved)
}

func TestWithinRootRejectsSameDirAndRelativeTraversal(t *testing.T) {
	require.False(t, withinRoot("/media/anime/frieren", "/media/anime/frieren"))
	require.False(t, withinRoot("/media/anime/frieren", "/media/anime/frieren/."))
	require.False(t, withinRoot("/media/anime/frieren", "/media/anime/frieren/../other"))
	require.False(t, withinRoot("/media/anime/frieren", "/media/anime/other"))
	require.True(t, withinRoot("/media/anime/frieren", "/media/anime/frieren/Season 1"))
}

func TestExecuteLogsStructuredFailureFieldsWithoutRawQBResponse(t *testing.T) {
	f := remuxFixture()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	svc, err := NewService(f.repo, f.torrents, f.cleanup, f.guard, log)
	require.NoError(t, err)

	f.torrents.inspectErr["hash-a2"] = fmt.Errorf("%w: secret-raw-qb-body-cookie", domain.ErrHistoryTorrentUnavailable)

	_, err = svc.Execute(context.Background(), remuxCommand(domain.HistoryActionDelete, "rev-a2"))
	require.ErrorIs(t, err, domain.ErrHistoryTorrentUnavailable)

	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "anime", entry["content_type"])
	require.Equal(t, "a2", entry["id"])
	require.Equal(t, "delete", entry["action"])
	require.Equal(t, "torrent_inspect", entry["stage"])
	require.Equal(t, "qbittorrent_unavailable", entry["error_class"])
	require.NotContains(t, buf.String(), "secret-raw-qb-body-cookie")
}
