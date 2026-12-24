package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
	"zamazka/internal/usecase/processinghistory"
)

func TestTorrentMutationGuard_MutualExclusionAndParallelDifferentHashes(t *testing.T) {
	t.Parallel()

	guard := newTorrentMutationGuard()
	ctx := t.Context()

	release1, err := guard.Lock(ctx, "hash-1")
	require.NoError(t, err)

	// Другой хеш не блокируется.
	release2, err := guard.Lock(ctx, "hash-2")
	require.NoError(t, err)
	release2()

	// Тот же хеш ждёт освобождения.
	acquired := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		rel, lockErr := guard.Lock(ctx, " hash-1 ")
		if lockErr != nil {
			errCh <- lockErr
			return
		}
		close(acquired)
		rel()
		errCh <- nil
	}()

	select {
	case <-acquired:
		t.Fatal("same hash lock acquired while still held")
	case <-time.After(30 * time.Millisecond):
	}

	// Повторный вызов release1 идемпотентен и безопасен.
	release1()
	release1()

	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("waiting goroutine did not acquire lock after release")
	}
	require.NoError(t, <-errCh)
}

func TestTorrentMutationGuard_ContextCancelWhileWaiting(t *testing.T) {
	t.Parallel()

	guard := newTorrentMutationGuard()
	release, err := guard.Lock(t.Context(), "hash-cancel")
	require.NoError(t, err)

	waitCtx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()

	_, err = guard.Lock(waitCtx, "hash-cancel")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	release()

	// После отмены ожидания следующая блокировка работает штатно.
	releaseAfter, err := guard.Lock(t.Context(), "hash-cancel")
	require.NoError(t, err)
	releaseAfter()
}

func TestTorrentMutationGuard_EmptyHashIsNoOp(t *testing.T) {
	t.Parallel()

	guard := newTorrentMutationGuard()
	release, err := guard.Lock(t.Context(), "   ")
	require.NoError(t, err)
	release()
}

type guardCoordRepo struct {
	mu      sync.Mutex
	history *domain.CompletedEnrichment
	anime   *domain.Anime
	staged  *domain.RemuxCompletion
	removed bool
}

func (*guardCoordRepo) ListCompleted(_ context.Context, _ domain.DownloadCategory) ([]domain.HistorySummary, error) {
	return nil, nil
}

func (r *guardCoordRepo) GetCompleted(_ context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.history != nil && r.history.Summary.Key == key && !r.removed {
		cp := *r.history
		return &cp, nil
	}
	return nil, domain.ErrHistoryNotFound
}

func (r *guardCoordRepo) RemoveCompleted(_ context.Context, _ domain.HistoryKey, _ domain.HistoryRevision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = true
	return nil
}

func (*guardCoordRepo) SaveCompletedKino(_ context.Context, _ *domain.Kino, _ *domain.EnrichmentFact) (domain.HistoryKey, error) {
	return domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}, nil
}

func (*guardCoordRepo) SaveCompletedSerial(_ context.Context, _ *domain.Serial, _ *domain.EnrichmentFact) (domain.HistoryKey, error) {
	return domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}, nil
}

func (r *guardCoordRepo) GetAnimeByHash(_ context.Context, _ string) (*domain.Anime, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.anime, nil
}

func (r *guardCoordRepo) SaveAnime(_ context.Context, anime *domain.Anime) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *anime
	r.anime = &cp
	return nil
}

func (*guardCoordRepo) SaveCompletedFlatRename(_ context.Context, _ *domain.Anime, _ *domain.EnrichmentFact, _ []domain.ExternalArtifact) (domain.HistoryKey, error) {
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-1"}, nil
}

func (r *guardCoordRepo) UpdateAnimeProcessingStatus(_ context.Context, _, status, errText string, applied bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.anime != nil {
		r.anime.ProcessingStatus = status
		r.anime.ProcessingError = errText
		r.anime.Applied = applied
	}
	return nil
}

func (*guardCoordRepo) GetIncompleteRemux(_ context.Context, _ string) (*domain.AnimeRemuxCheckpoint, error) {
	return nil, nil
}

//nolint:gocritic // hugeParam: реализует animeprocessing.HistoryStore
func (*guardCoordRepo) UpsertRemuxEpisode(_ context.Context, _ string, _ domain.AnimeCompletedEpisodeRecord) error {
	return nil
}

func (*guardCoordRepo) DeleteRemuxEpisodes(_ context.Context, _ string) error { return nil }

//nolint:gocritic // hugeParam: реализует animeprocessing.HistoryStore
func (*guardCoordRepo) UpsertExternalArtifact(_ context.Context, _ domain.ExternalArtifact) error {
	return nil
}

func (*guardCoordRepo) ReplaceExternalArtifacts(_ context.Context, _ domain.DownloadCategory, _ string, _ []domain.ExternalArtifact) error {
	return nil
}

func (*guardCoordRepo) ListExternalArtifacts(_ context.Context, _ domain.DownloadCategory, _ string) ([]domain.ExternalArtifact, error) {
	return nil, nil
}

func (*guardCoordRepo) ListAnimeTargetPathOwners(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}

func (*guardCoordRepo) RecoverStaleAnimeProcessing(_ context.Context) (int64, error) {
	return 0, nil
}

func (r *guardCoordRepo) StageRemuxCompletion(_ context.Context, completion *domain.RemuxCompletion) (domain.RemuxFinalizationID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *completion
	r.staged = &cp
	return cp.ID, nil
}

func (r *guardCoordRepo) PublishRemuxCompletion(_ context.Context, _ domain.RemuxFinalizationID, _ domain.RemuxTagOutcome) (domain.HistoryKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.staged = nil
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux"}, nil
}

func (r *guardCoordRepo) ResetRemuxCompletion(_ context.Context, id domain.RemuxFinalizationID) (domain.RemuxResetResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.staged = nil
	return domain.RemuxResetResult{ID: id, Outcome: domain.RemuxResetCompleted}, nil
}

func (r *guardCoordRepo) GetRemuxFinalization(_ context.Context, _ string) (*domain.RemuxCompletion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.staged == nil {
		return nil, nil
	}
	cp := *r.staged
	return &cp, nil
}

func (*guardCoordRepo) ListRemuxFinalizations(_ context.Context) ([]domain.RemuxCompletion, error) {
	return nil, nil
}

type blockingRemuxRunner struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (*blockingRemuxRunner) CheckAvailable() error { return nil }

//nolint:gocritic // hugeParam: реализует animeprocessing.RemuxRunner
func (r *blockingRemuxRunner) RemuxEpisode(ctx context.Context, in animeprocessing.RemuxEpisodeInput) (animeprocessing.RemuxEpisodeOutput, error) {
	r.once.Do(func() { close(r.started) })
	select {
	case <-r.release:
		return animeprocessing.RemuxEpisodeOutput{FinalPath: in.TargetDir + "/" + in.TargetName, FileSize: 100}, nil
	case <-ctx.Done():
		return animeprocessing.RemuxEpisodeOutput{}, ctx.Err()
	}
}

type noopHistoryTorrents struct{}

func (noopHistoryTorrents) Inspect(_ context.Context, hash string) (domain.HistoryTorrentView, error) {
	return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
}
func (noopHistoryTorrents) DeleteWithFiles(_ context.Context, _ string) error { return nil }
func (noopHistoryTorrents) RemoveTag(_ context.Context, _, _ string) error    { return nil }

type noopHistoryCleanup struct{}

func (noopHistoryCleanup) InspectPaths(_ context.Context, _ []domain.HistoryScope) error { return nil }
func (noopHistoryCleanup) Cleanup(_ context.Context, _ *domain.HistoryScope) ([]domain.HistoryStep, error) {
	return nil, nil
}

type fakeCoordScopeCapturer struct{}

func (fakeCoordScopeCapturer) Capture(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		items = append(items, domain.HistoryPathEvidence{
			Path:     scope.Paths[i].Path,
			Kind:     scope.Paths[i].Kind,
			State:    domain.HistoryPathPresent,
			Identity: domain.FileIdentity{Size: 100, ModTimeUnixNano: 1},
		})
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

func TestTorrentMutationGuard_CoordinatesAnimeBackgroundWithHistoryWithoutDeadlock(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	guard := newTorrentMutationGuard()
	const hash = "h-coord"
	rawDir := t.TempDir()
	mediaRoot := t.TempDir()

	plan := newIntegrationRemuxPlan(t, hash, rawDir)

	qb := &integrationQBClient{
		downloads: []animeprocessing.TorrentDownload{{
			Hash:     hash,
			Category: "ani-raw",
			SavePath: rawDir,
		}},
		files: []applyprocessing.TorrentFile{
			{Name: "Show/ep01.mkv", Size: 1000},
			{Name: "Show/ep02.mkv", Size: 1000},
		},
		categorySavePath: map[string]string{"ani-ready": mediaRoot},
	}
	repo := &guardCoordRepo{
		history: &domain.CompletedEnrichment{
			Summary: domain.HistorySummary{
				Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-prev"},
				TorrentHash: hash,
				Revision:    "rev-prev",
			},
			Fact: domain.EnrichmentFact{Revision: "rev-prev"},
		},
	}

	runner := &blockingRemuxRunner{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))
	animeSvc := animeprocessing.NewService(ctx, qb, repo, runner, &integrationMKVChecker{}, integrationDiskChecker{}, animeprocessing.Options{
		EnrichedCategory: "ani-ready",
		RemuxTag:         "zamazano",
	}, silent)
	animeSvc.SetScopeCapturer(fakeCoordScopeCapturer{})
	animeSvc.SetMutationGuard(guard)

	applySvc := applyprocessing.NewService(&integrationApplyQB{qb: qb}, repo, animeSvc, applyprocessing.Options{}, silent)
	applySvc.SetMutationGuard(guard)

	historySvc, err := processinghistory.NewService(repo, noopHistoryTorrents{}, noopHistoryCleanup{}, guard, silent)
	require.NoError(t, err)

	// Делегирование через applyprocessing не вызывает взаимную блокировку (блокировку берёт только animeprocessing).
	res, err := applySvc.ApplyAnime(ctx, &domain.AnimeApplyRequest{
		Plan:     plan,
		Strategy: domain.StrategyRemux,
	})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res.State)

	<-runner.started

	// Пока фоновая переупаковка активна, операция истории по тому же хешу ждёт окончания работы.
	var historyDone atomic.Bool
	historyErrCh := make(chan error, 1)
	go func() {
		_, execErr := historySvc.Execute(ctx, domain.HistoryCommand{
			Key:      domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-prev"},
			Revision: "rev-prev",
			Action:   domain.HistoryActionForget,
		})
		historyDone.Store(true)
		historyErrCh <- execErr
	}()

	time.Sleep(40 * time.Millisecond)
	require.False(t, historyDone.Load(), "history mutation must wait while background remux holds per-hash lock")

	close(runner.release)
	animeSvc.Wait()

	execErr := <-historyErrCh
	require.NoError(t, execErr)
	require.True(t, historyDone.Load())
	require.True(t, errors.Is(func() error {
		_, e := repo.GetCompleted(ctx, domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-prev"})
		return e
	}(), domain.ErrHistoryNotFound))
}
