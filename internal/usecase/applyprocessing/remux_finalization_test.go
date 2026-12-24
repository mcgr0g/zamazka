package applyprocessing_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/applyprocessing"
)

type sequenceAnimeProcessor struct {
	results []domain.AnimeProcessResult
	errs    []error
	calls   int
}

//nolint:gocritic // hugeParam: контракт AnimeProcessor принимает AnimeProcessRequest по значению
func (*sequenceAnimeProcessor) ProcessAnime(_ context.Context, _ domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	return domain.AnimeProcessResult{}, nil
}

func (s *sequenceAnimeProcessor) RetryAnimeRemux(_ context.Context, _ string) (domain.AnimeProcessResult, error) {
	idx := s.calls
	s.calls++
	var res domain.AnimeProcessResult
	var err error
	if idx < len(s.results) {
		res = s.results[idx]
	}
	if idx < len(s.errs) {
		err = s.errs[idx]
	}
	return res, err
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
		ap := &fakeAnimeProcessor{retryResult: want}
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

	t.Run("verifies PlanDigest and InputSnapshot after typed reset before calling rebuild", func(t *testing.T) {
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
		ap := &sequenceAnimeProcessor{
			results: []domain.AnimeProcessResult{
				{TorrentHash: hash, Strategy: domain.StrategyRemux, State: domain.AnimeProcessStateRemuxStageReset},
				wantStarted,
			},
		}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		res, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.NoError(t, retryErr)
		require.Equal(t, wantStarted, res)
		require.Equal(t, 2, ap.calls)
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
		ap := &sequenceAnimeProcessor{
			results: []domain.AnimeProcessResult{
				{TorrentHash: hash, Strategy: domain.StrategyRemux, State: domain.AnimeProcessStateRemuxStageReset},
			},
		}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		_, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplySnapshotMismatch)
		require.Equal(t, 1, ap.calls)
	})

	t.Run("returns conflict if concurrent stage appeared and reset on second call", func(t *testing.T) {
		files := make([]applyprocessing.TorrentFile, 0, len(snap.Files))
		for i := range snap.Files {
			files = append(files, applyprocessing.TorrentFile{Name: snap.Files[i].Path, Size: snap.Files[i].Size})
		}
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files:    files,
		}
		hs := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		ap := &sequenceAnimeProcessor{
			results: []domain.AnimeProcessResult{
				{TorrentHash: hash, Strategy: domain.StrategyRemux, State: domain.AnimeProcessStateRemuxStageReset},
			},
		}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		_, retryErr := svc.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrHistoryRemuxStageConflict)
		require.Equal(t, 1, ap.calls)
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
