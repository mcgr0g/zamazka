package animeprocessing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

type fakeRemuxStageChecker struct {
	outcome RemuxStageCheckOutcome
	reason  string
	err     error
	calls   int
}

func (f *fakeRemuxStageChecker) CheckStagedArtifacts(_ context.Context, _ *domain.RemuxCompletion) (RemuxStageCheckOutcome, string, error) {
	f.calls++
	return f.outcome, f.reason, f.err
}

type staticPresentCapturer struct {
	calls int
	err   error
}

func (f *staticPresentCapturer) Capture(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	f.calls++
	if f.err != nil {
		return domain.HistoryPathEvidenceSet{}, f.err
	}
	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		p := &scope.Paths[i]
		items = append(items, domain.HistoryPathEvidence{
			Path:  p.Path,
			Kind:  p.Kind,
			State: domain.HistoryPathPresent,
			Identity: domain.FileIdentity{
				DeviceID:        1,
				Inode:           uint64(100 + i),
				Size:            2048,
				ModTimeUnixNano: 1700000000,
			},
		})
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

func TestService_ProcessAnime_RemuxTwoPhaseFinalization(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("stages completion with MediaRoot and identities before tagging and publishes assigned outcome", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		var order []string
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{
			onStage: func() {
				order = append(order, "stage")
			},
		}
		capturer := &staticPresentCapturer{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 2048)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
			},
		}

		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(capturer)

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		svc.Wait()

		require.Equal(t, 1, capturer.calls)
		require.Len(t, history.stagedCalls, 1)
		staged := history.stagedCalls[0]
		require.Equal(t, "h-frieren", staged.TorrentHash)
		require.Equal(t, "zamazano", staged.Tag)
		require.NotEmpty(t, staged.Fact.Steps)
		require.True(t, staged.Fact.CompletedAt.IsZero())
		require.NotEmpty(t, staged.Fact.Files)
		for i := range staged.Fact.Files {
			require.True(t, staged.Fact.Files[i].Identity.HasNodeIdentity())
		}
		require.Len(t, staged.Fact.Scopes, 1)
		scope := staged.Fact.Scopes[0]
		require.Equal(t, filepath.Clean(readyDir), scope.MediaRoot)
		require.Nil(t, scope.Paths)
		require.NotEmpty(t, scope.PrivateDirs)
		for _, dir := range scope.PrivateDirs {
			require.NotEqual(t, filepath.Clean(readyDir), filepath.Clean(dir))
		}

		require.Len(t, history.publishCalls, 1)
		require.Equal(t, staged.ID, history.publishCalls[0].id)
		require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[0].tag)

		// Stage must occur strictly before EnsureTagAndAssign and PublishRemuxCompletion.
		calls, _, _, _, _ := history.snapshot()
		stageIdx := -1
		publishIdx := -1
		for i, c := range calls {
			if c == "StageRemuxCompletion:h-frieren" {
				stageIdx = i
			}
			if c == "PublishRemuxCompletion:"+string(staged.ID)+":assigned" {
				publishIdx = i
			}
		}
		require.NotEqual(t, -1, stageIdx)
		require.Greater(t, publishIdx, stageIdx)
		require.Equal(t, []string{"zamazano"}, qbit.getTagCalls())
		require.Equal(t, []string{"stage"}, order)
	})

	t.Run("fails before tagging when scope capturer is missing", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		require.Empty(t, history.stagedCalls)
		require.Empty(t, history.publishCalls)
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
	})

	t.Run("stage failure forbids tag creation and assignment", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{stageErr: errors.New("sqlite busy")}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		require.Empty(t, history.publishCalls)
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
	})

	t.Run("tag assignment failure publishes not_assigned without failing job", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
			tagErr:           errors.New("createTags forbidden"),
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Len(t, history.publishCalls, 1)
		require.Equal(t, domain.RemuxTagNotAssigned, history.publishCalls[0].tag)
	})

	t.Run("tag timeout publishes unknown outcome", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
			tagErr:           context.DeadlineExceeded,
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Len(t, history.publishCalls, 1)
		require.Equal(t, domain.RemuxTagUnknown, history.publishCalls[0].tag)
	})

	t.Run("publish failure after tag preserves stage and startup recovery finishes without mkvmerge or re-tagging", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{publishErr: errors.New("publish failed")}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		// Stage is preserved with recovery reason, not marked failed or applied.
		require.NotNil(t, history.staged)
		require.Len(t, qbit.getTagCalls(), 1)
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusProcessing), updates[0].status)
		require.False(t, updates[0].applied)
		require.Contains(t, updates[0].errText, "publish failed")

		// Startup recovery without mkvmerge and with tag already present on download.
		qbitRestart := &fakeTorrentClient{
			downloads: []TorrentDownload{{
				Hash:     "h-frieren",
				Category: "ani-raw",
				SavePath: rawDir,
				Tags:     []string{"zamazano"},
			}},
		}
		history.publishErr = nil
		runnerRestart := &fakeRemuxRunner{checkAvailableErr: domain.ErrAnimeProcMKVMergeUnavailable}
		svcRestart := NewService(ctx, qbitRestart, history, runnerRestart, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svcRestart.SetRemuxStageChecker(&fakeRemuxStageChecker{outcome: RemuxStageCheckOK})

		recovered, recErr := svcRestart.RecoverRemuxFinalizations(ctx)
		require.NoError(t, recErr)
		require.Equal(t, 1, recovered)
		require.Nil(t, history.staged)

		checkCalled, inputs := runnerRestart.snapshot()
		require.False(t, checkCalled)
		require.Empty(t, inputs)
		require.Empty(t, qbitRestart.getTagCalls())
		require.Len(t, history.publishCalls, 2)
		require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[1].tag)
	})
}

func TestService_RetryAnimeRemux_StagedFinalizationOutcomes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("ok completes publication without mkvmerge and without re-tagging", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{
			ID:          "stage-1",
			TorrentHash: "h-staged",
			Tag:         "zamazano",
			Fact: domain.EnrichmentFact{
				TargetPath: "/media/Frieren/Season 01",
				Summary:    domain.HistorySummaryData{Title: "Frieren", Subtitle: "S01"},
			},
		}
		history := &fakeHistoryStore{staged: stage, publishedKey: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "hist-1"}}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-staged", Tags: []string{"zamazano"}}},
		}
		runner := &fakeRemuxRunner{checkAvailableErr: domain.ErrAnimeProcMKVMergeUnavailable}
		checker := &fakeRemuxStageChecker{outcome: RemuxStageCheckOK}

		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			RemuxTag: "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(checker)

		res, err := svc.RetryAnimeRemux(ctx, "h-staged")
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, "hist-1", res.HistoryID)
		require.Equal(t, 1, checker.calls)
		require.Nil(t, history.staged)
		require.Empty(t, history.resetCalls)
		require.Empty(t, qbit.getTagCalls())
		checkCalled, inputs := runner.snapshot()
		require.False(t, checkCalled)
		require.Empty(t, inputs)
	})

	t.Run("transient_error keeps stage without reset", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{
			ID:          "stage-2",
			TorrentHash: "h-transient",
			Tag:         "zamazano",
		}
		history := &fakeHistoryStore{staged: stage}
		checker := &fakeRemuxStageChecker{outcome: RemuxStageCheckTransientError, reason: "nas temporarily unmounted"}
		svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(checker)

		_, err := svc.RetryAnimeRemux(ctx, "h-transient")
		require.Error(t, err)
		require.Contains(t, err.Error(), "nas temporarily unmounted")
		require.NotNil(t, history.staged)
		require.Empty(t, history.resetCalls)
		require.Empty(t, history.publishCalls)
		require.False(t, svc.isActive("h-transient"))
	})

	t.Run("missing_or_corrupted resets stage, releases lock, and returns typed reset state", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{
			ID:          "stage-3",
			TorrentHash: "h-corrupt",
			Tag:         "zamazano",
			Fact:        domain.EnrichmentFact{TargetPath: "/media/Frieren/Season 01"},
		}
		history := &fakeHistoryStore{
			staged: stage,
			anime:  &domain.Anime{TorrentHash: "h-corrupt", ProcessingStatus: string(domain.StatusProcessing)},
		}
		checker := &fakeRemuxStageChecker{outcome: RemuxStageCheckMissingOrCorrupted, reason: "episode 2 missing"}
		svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(checker)

		res, err := svc.RetryAnimeRemux(ctx, "h-corrupt")
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateRemuxStageReset, res.State)
		require.Equal(t, "h-corrupt", res.TorrentHash)
		require.Equal(t, []domain.RemuxFinalizationID{"stage-3"}, history.resetCalls)
		require.Nil(t, history.staged)
		require.False(t, svc.isActive("h-corrupt"))
	})
}

func TestService_RecoverRemuxFinalizations_RequiresCheckerAndPersistsReasons(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("returns error when stage checker is missing", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{ID: "stage-no-checker", TorrentHash: "h-1", Tag: "zamazano"}
		history := &fakeHistoryStore{staged: stage}
		svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		recovered, err := svc.RecoverRemuxFinalizations(ctx)
		require.Error(t, err)
		require.Zero(t, recovered)
		require.NotNil(t, history.staged)
		require.Empty(t, history.publishCalls)
	})

	t.Run("persists processing_error without resetting stage on transient_error and missing_or_corrupted", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name    string
			outcome RemuxStageCheckOutcome
			reason  string
		}{
			{name: "transient_error", outcome: RemuxStageCheckTransientError, reason: "disk temporarily unavailable"},
			{name: "missing_or_corrupted", outcome: RemuxStageCheckMissingOrCorrupted, reason: "episode 2 missing"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				stage := &domain.RemuxCompletion{ID: "stage-err", TorrentHash: "h-err", Tag: "zamazano"}
				history := &fakeHistoryStore{staged: stage}
				svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
				svc.SetRemuxStageChecker(&fakeRemuxStageChecker{outcome: tc.outcome, reason: tc.reason})

				recovered, err := svc.RecoverRemuxFinalizations(ctx)
				require.NoError(t, err)
				require.Zero(t, recovered)
				require.NotNil(t, history.staged)
				require.Empty(t, history.publishCalls)
				require.Empty(t, history.resetCalls)

				_, _, updates, _, _ := history.snapshot()
				require.Len(t, updates, 1)
				require.Equal(t, string(domain.StatusProcessing), updates[0].status)
				require.Contains(t, updates[0].errText, tc.reason)
			})
		}
	})
}

func TestService_ProcessAnime_RejectsBothStrategiesWhenStageExists(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, strategy := range []domain.AnimeStrategy{domain.StrategyRemux, domain.StrategyFlatRename} {
		t.Run(string(strategy), func(t *testing.T) {
			t.Parallel()

			stage := &domain.RemuxCompletion{ID: "stage-existing", TorrentHash: "h-frieren", Tag: "zamazano"}
			history := &fakeHistoryStore{staged: stage}
			svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
				EnrichedCategory: "ani-ready",
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
				Plan:     sampleRemuxPlan(),
				Strategy: strategy,
			})
			require.ErrorIs(t, err, domain.ErrHistoryRemuxStageConflict)
		})
	}
}

type recordingAnimeGuard struct {
	mu       sync.Mutex
	locked   []string
	released int
	active   map[string]bool
}

func newRecordingAnimeGuard() *recordingAnimeGuard {
	return &recordingAnimeGuard{active: make(map[string]bool)}
}

func (g *recordingAnimeGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.mu.Lock()
	g.locked = append(g.locked, hash)
	g.active[hash] = true
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		g.active[hash] = false
		g.released++
		g.mu.Unlock()
	}, nil
}

func (g *recordingAnimeGuard) isLocked(hash string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active[hash]
}

func TestService_MutationGuardLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("remux holds per-hash guard until background job completes; DryRun does not lock", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		started := make(chan struct{})
		releaseJob := make(chan struct{})
		var startOnce sync.Once
		runner := &fakeRemuxRunner{
			remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				startOnce.Do(func() { close(started) })
				select {
				case <-releaseJob:
				case <-runCtx.Done():
					return RemuxEpisodeOutput{}, runCtx.Err()
				}
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}

		guard := newRecordingAnimeGuard()
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})
		svc.SetMutationGuard(guard)

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: true})
		require.NoError(t, err)
		require.Empty(t, guard.locked)

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)

		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("remux job did not start before timeout")
		}
		require.True(t, guard.isLocked("h-frieren"))

		close(releaseJob)
		svc.Wait()
		require.False(t, guard.isLocked("h-frieren"))
		require.Equal(t, 1, guard.released)
	})

	t.Run("RecoverRemuxFinalizations acquires and releases guard per stage", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{ID: "stage-rec", TorrentHash: "h-rec", Tag: "zamazano"}
		history := &fakeHistoryStore{staged: stage}
		qbit := &fakeTorrentClient{downloads: []TorrentDownload{{Hash: "h-rec", Tags: []string{"zamazano"}}}}
		guard := newRecordingAnimeGuard()

		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(&fakeRemuxStageChecker{outcome: RemuxStageCheckOK})
		svc.SetMutationGuard(guard)

		recovered, err := svc.RecoverRemuxFinalizations(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, recovered)
		require.Equal(t, []string{"h-rec"}, guard.locked)
		require.Equal(t, 1, guard.released)
		require.False(t, guard.isLocked("h-rec"))
	})

	t.Run("RecoverRemuxFinalizations recognizes existing remux tag case-insensitively", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{ID: "stage-case", TorrentHash: "h-case", Tag: "zamazano"}
		history := &fakeHistoryStore{staged: stage}
		qbit := &fakeTorrentClient{downloads: []TorrentDownload{{Hash: "h-case", Tags: []string{" ZaMaZaNo "}}}}

		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			RemuxTag: "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(&fakeRemuxStageChecker{outcome: RemuxStageCheckOK})

		recovered, err := svc.RecoverRemuxFinalizations(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, recovered)
		require.Empty(t, qbit.getTagCalls())
		require.Len(t, history.publishCalls, 1)
		require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[0].tag)
	})

	t.Run("canceled context before tag check keeps stage unpublished", func(t *testing.T) {
		t.Parallel()

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()

		stage := &domain.RemuxCompletion{ID: "stage-cancel", TorrentHash: "h-cancel", Tag: "zamazano"}
		history := &fakeHistoryStore{staged: stage}
		qbit := &fakeTorrentClient{downloads: []TorrentDownload{{Hash: "h-cancel"}}}

		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			RemuxTag: "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, _, err := svc.finalizeRemuxCompletion(canceledCtx, stage)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, history.publishCalls)
		require.Empty(t, qbit.getTagCalls())
	})

	t.Run("canceled context during EnsureTagAndAssign keeps stage unpublished", func(t *testing.T) {
		t.Parallel()

		stage := &domain.RemuxCompletion{ID: "stage-cancel-tag", TorrentHash: "h-cancel-tag", Tag: "zamazano"}
		history := &fakeHistoryStore{staged: stage}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-cancel-tag"}},
			tagErr:    fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, context.Canceled),
		}

		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			RemuxTag: "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, _, err := svc.finalizeRemuxCompletion(ctx, stage)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, history.publishCalls)
	})

	t.Run("runRemuxJob records recovery failure when PublishRemuxCompletion fails", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{publishErr: errors.New("db locked")}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}

		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusProcessing), updates[0].status)
		require.Contains(t, updates[0].errText, "db locked")
	})
}
