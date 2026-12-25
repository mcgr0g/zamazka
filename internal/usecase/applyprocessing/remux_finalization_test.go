package applyprocessing_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/applyprocessing"
)

type singleCallStagedAnimeProcessor struct {
	history     *fakeHistoryStore
	stagedState domain.AnimeProcessState
	retryResult domain.AnimeProcessResult
	calls       int
	rebuilt     bool
}

//nolint:gocritic // hugeParam: контракт AnimeProcessor принимает AnimeProcessRequest по значению
func (*singleCallStagedAnimeProcessor) ProcessAnimeWithVerifier(
	_ context.Context,
	_ domain.AnimeProcessRequest,
	_ func(ctx context.Context) error,
) (domain.AnimeProcessResult, error) {
	return domain.AnimeProcessResult{}, nil
}

func (s *singleCallStagedAnimeProcessor) RetryAnimeRemuxWithVerifier(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (domain.AnimeProcessResult, error) {
	s.calls++
	staged, err := s.history.GetRemuxFinalization(ctx, hash)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}
	if staged != nil && s.stagedState != domain.AnimeProcessStateRemuxStageReset {
		return s.retryResult, nil
	}
	anime, err := s.history.GetAnimeByHash(ctx, hash)
	if err != nil {
		return domain.AnimeProcessResult{}, err
	}
	if verifyPlan != nil {
		if verifyErr := verifyPlan(ctx, anime); verifyErr != nil {
			return domain.AnimeProcessResult{}, verifyErr
		}
	}
	s.rebuilt = true
	return s.retryResult, nil
}

func TestRetryAnimeRemux_StagedFinalizationGateway(t *testing.T) {
	ctx := context.Background()
	const hash = "h-staged-gw"
	snap := newTestSnapshot(hash)
	validPlan := newTestAnimePlan(hash, &snap, domain.StrategyRemux)
	validPlanBytes, err := json.Marshal(validPlan)
	require.NoError(t, err)
	validDigest := domain.ComputePlanDigest(validPlanBytes)

	t.Run("routes directly to finalizer without checking PlanDigest or InputSnapshot when stage exists", func(t *testing.T) {
		tc := &fakeTorrentClient{downloadErr: domain.ErrApplyQBittorrentUnavailable}
		hs := &fakeHistoryStore{
			stagedRemux: &domain.RemuxCompletion{ID: "stage-1", TorrentHash: hash, Tag: "zamazano"},
			animeRecord: &domain.Anime{TorrentHash: hash, Strategy: string(domain.StrategyRemux), PlanJSON: "{bad", PlanDigest: "bad"},
		}
		want := domain.AnimeProcessResult{
			TorrentHash: hash,
			Strategy:    domain.StrategyRemux,
			State:       domain.AnimeProcessStateCompleted,
			HistoryID:   "hist-1",
		}
		ap := &fakeAnimeProcessor{history: hs, retryResult: want}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		res, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.NoError(t, retryErr)
		require.Equal(t, want, res)
		require.Equal(t, 1, hs.getStageCalls)
		require.Zero(t, hs.getAnimeCalls)
		require.Zero(t, tc.getDownloadCalls)
		require.Zero(t, tc.getFilesCalls)
		require.Equal(t, 1, ap.retryCalls)
	})

	t.Run("verifies PlanDigest and InputSnapshot after typed reset in single processor call", func(t *testing.T) {
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{
			stagedRemux: &domain.RemuxCompletion{ID: "stage-2", TorrentHash: hash, Tag: "zamazano"},
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		wantStarted := domain.AnimeProcessResult{
			TorrentHash: hash,
			Strategy:    domain.StrategyRemux,
			State:       domain.AnimeProcessStateStarted,
		}
		ap := &singleCallStagedAnimeProcessor{
			history:     hs,
			stagedState: domain.AnimeProcessStateRemuxStageReset,
			retryResult: wantStarted,
		}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		res, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.NoError(t, retryErr)
		require.Equal(t, wantStarted, res)
		require.Equal(t, 1, ap.calls)
		require.True(t, ap.rebuilt)
		require.Equal(t, 1, hs.getStageCalls)
		require.Equal(t, 1, hs.getAnimeCalls)
		require.Equal(t, 1, tc.getDownloadCalls)
		require.Equal(t, 1, tc.getFilesCalls)
	})

	t.Run("rejects rebuild after typed reset when snapshot mismatch occurs", func(t *testing.T) {
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files:    []applyprocessing.TorrentFile{{Name: "Show/Ep01.mkv", Size: 999}},
		}
		hs := &fakeHistoryStore{
			stagedRemux: &domain.RemuxCompletion{ID: "stage-3", TorrentHash: hash, Tag: "zamazano"},
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		ap := &singleCallStagedAnimeProcessor{
			history:     hs,
			stagedState: domain.AnimeProcessStateRemuxStageReset,
		}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		_, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplySnapshotMismatch)
		require.Equal(t, 1, ap.calls)
		require.False(t, ap.rebuilt)
	})

	t.Run("requires anime processor when retrying without history reads outside lock", func(t *testing.T) {
		svc := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{}, nil, applyprocessing.Options{}, nil)
		_, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.Error(t, retryErr)
		require.Contains(t, retryErr.Error(), "anime processor is required")
	})
}

type recordingMutationGuard struct {
	locked []string
	unlock int
}

func (g *recordingMutationGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.locked = append(g.locked, hash)
	return func() { g.unlock++ }, nil
}

func TestService_MutationGuardUsage(t *testing.T) {
	ctx := context.Background()

	t.Run("sync apply acquires and releases guard; DryRun skips guard", func(t *testing.T) {
		const hash = "h-guard-sync"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl/pending"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{}
		guard := &recordingMutationGuard{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movie-ready"}, nil)
		svc.SetMutationGuard(guard)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Empty(t, guard.locked)

		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.NoError(t, err)
		require.Equal(t, []string{hash}, guard.locked)
		require.Equal(t, 1, guard.unlock)
	})

	t.Run("anime delegation does not lock in applyprocessing", func(t *testing.T) {
		const hash = "h-guard-anime"
		snap := newTestSnapshot(hash)
		plan := newTestAnimePlan(hash, &snap, domain.StrategyFlatRename)
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/dl"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		guard := &recordingMutationGuard{}
		ap := &fakeAnimeProcessor{}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)
		svc.SetMutationGuard(guard)

		_, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Empty(t, guard.locked)
		require.Equal(t, 1, ap.processCalls)
	})
}
