package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
)

type integrationQBClient struct {
	mu               sync.Mutex
	downloads        []animeprocessing.TorrentDownload
	files            []applyprocessing.TorrentFile
	categorySavePath map[string]string
	tagCalls         []string
}

func (c *integrationQBClient) GetDownload(_ context.Context, hash string) (animeprocessing.TorrentDownload, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.downloads {
		if c.downloads[i].Hash == hash {
			return c.downloads[i], nil
		}
	}
	return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
}

func (c *integrationQBClient) GetCategorySavePath(_ context.Context, category string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.categorySavePath[category], nil
}

func (*integrationQBClient) RenameFile(_ context.Context, _, _, _ string) error { return nil }
func (*integrationQBClient) SetCategory(_ context.Context, _, _ string) error   { return nil }

func (c *integrationQBClient) EnsureTagAndAssign(_ context.Context, hash, tag string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tagCalls = append(c.tagCalls, tag)
	for i := range c.downloads {
		if c.downloads[i].Hash == hash {
			c.downloads[i].Tags = append(c.downloads[i].Tags, tag)
		}
	}
	return nil
}

func (c *integrationQBClient) getTagCalls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.tagCalls...)
}

type integrationApplyQB struct {
	qb *integrationQBClient
}

func (a *integrationApplyQB) GetDownload(ctx context.Context, hash string) (applyprocessing.TorrentDownload, error) {
	dl, err := a.qb.GetDownload(ctx, hash)
	if err != nil {
		return applyprocessing.TorrentDownload{}, err
	}
	return applyprocessing.TorrentDownload{
		Hash:     dl.Hash,
		Name:     dl.Name,
		Category: dl.Category,
		SavePath: dl.SavePath,
		State:    dl.State,
		AutoTMM:  dl.AutoTMM,
	}, nil
}

func (a *integrationApplyQB) GetFiles(_ context.Context, _ string) ([]applyprocessing.TorrentFile, error) {
	a.qb.mu.Lock()
	defer a.qb.mu.Unlock()
	return append([]applyprocessing.TorrentFile(nil), a.qb.files...), nil
}

func (a *integrationApplyQB) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	return a.qb.GetCategorySavePath(ctx, category)
}

func (*integrationApplyQB) RenameFile(_ context.Context, _, _, _ string) error { return nil }
func (*integrationApplyQB) SetCategory(_ context.Context, _, _ string) error   { return nil }

type integrationRemuxRunner struct {
	mu                sync.Mutex
	checkAvailableErr error
	checkCalled       bool
	builtTargets      []string
}

func (r *integrationRemuxRunner) CheckAvailable() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checkCalled = true
	return r.checkAvailableErr
}

//nolint:gocritic // hugeParam: тестовый двойник реализует контракт animeprocessing.RemuxRunner
func (r *integrationRemuxRunner) RemuxEpisode(_ context.Context, in animeprocessing.RemuxEpisodeInput) (animeprocessing.RemuxEpisodeOutput, error) {
	r.mu.Lock()
	r.builtTargets = append(r.builtTargets, in.TargetName)
	r.mu.Unlock()

	finalPath := filepath.Join(in.TargetDir, in.TargetName)
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o750); err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	data := make([]byte, 2048)
	if err := os.WriteFile(finalPath, data, 0o600); err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	return animeprocessing.RemuxEpisodeOutput{FinalPath: finalPath, FileSize: int64(len(data))}, nil
}

type integrationDiskChecker struct{}

func (integrationDiskChecker) CheckTargetSpace(_ context.Context, _ string, _, _ uint64) error {
	return nil
}

type integrationMKVChecker struct {
	statuses map[string]domain.RemuxFileStatus
}

func (c *integrationMKVChecker) CheckMKV(_ context.Context, path string, _ int64) (domain.RemuxFileStatus, error) {
	if st, ok := c.statuses[filepath.Clean(path)]; ok {
		return st, nil
	}
	return domain.RemuxFileMissing, nil
}

type integrationStageChecker struct {
	outcome animeprocessing.RemuxStageCheckOutcome
	reason  string
}

func (c *integrationStageChecker) CheckStagedArtifacts(_ context.Context, _ *domain.RemuxCompletion) (animeprocessing.RemuxStageCheckOutcome, string, error) {
	return c.outcome, c.reason, nil
}

type failOncePublishRepo struct {
	*db.Repository
	failPublish bool
}

func (r *failOncePublishRepo) PublishRemuxCompletion(
	ctx context.Context,
	id domain.RemuxFinalizationID,
	tag domain.RemuxTagOutcome,
) (domain.HistoryKey, error) {
	if r.failPublish {
		return domain.HistoryKey{}, errors.New("simulated publish failure")
	}
	return r.Repository.PublishRemuxCompletion(ctx, id, tag)
}

func newIntegrationRemuxPlan(t *testing.T, hash, rawDir string) domain.AnimeEnrichmentPlan {
	t.Helper()
	files := []domain.InputSnapshotFile{
		{Path: "Show/ep01.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/ep02.mkv", Size: 1000, Kind: "main"},
	}
	for _, f := range files {
		full := filepath.Join(rawDir, filepath.FromSlash(f.Path))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, make([]byte, f.Size), 0o600))
	}
	return domain.AnimeEnrichmentPlan{
		TorrentHash:      hash,
		Title:            "Frieren",
		SeasonCode:       "S01",
		Mode:             domain.ModeAuto,
		DefaultStrategy:  domain.StrategyRemux,
		SelectedStrategy: domain.StrategyRemux,
		Snapshot:         domain.BuildInputSnapshot(hash, files, "v1", "cfg1"),
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:    1,
				EpisodeCode:      "E01",
				VideoSourcePath:  "Show/ep01.mkv",
				BaseTargetName:   "Frieren - S01E01",
				RemuxTargetName:  "Frieren - S01E01.mkv",
				BuildFingerprint: "fp-ep1",
			},
			{
				EpisodeNumber:    2,
				EpisodeCode:      "E02",
				VideoSourcePath:  "Show/ep02.mkv",
				BaseTargetName:   "Frieren - S01E02",
				RemuxTargetName:  "Frieren - S01E02.mkv",
				BuildFingerprint: "fp-ep2",
			},
		},
	}
}

func TestRemuxFinalization_SQLiteIntegration(t *testing.T) {
	ctx := context.Background()
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("publish failure after tag recovers without mkvmerge or re-tagging", func(t *testing.T) {
		base := t.TempDir()
		rawDir := filepath.Join(base, "raw")
		mediaRoot := filepath.Join(base, "media")
		dataDir := filepath.Join(base, "data")
		require.NoError(t, os.MkdirAll(mediaRoot, 0o750))

		store, err := db.New(dataDir, silent)
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })
		repo := db.NewRepository(store, silent)
		wrapped := &failOncePublishRepo{Repository: repo, failPublish: true}

		const hash = "h-int-recover"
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
		runner := &integrationRemuxRunner{}
		svc := animeprocessing.NewService(ctx, qb, wrapped, runner, &integrationMKVChecker{}, integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		svc.SetScopeCapturer(historyfs.New())

		_, err = svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		// Stage is persisted in SQLite, tag was assigned once, row is not yet completed.
		staged, err := repo.GetRemuxFinalization(ctx, hash)
		require.NoError(t, err)
		require.NotNil(t, staged)
		require.Equal(t, []string{"zamazano"}, qb.getTagCalls())
		require.Len(t, staged.Fact.Scopes, 1)
		require.Equal(t, filepath.Clean(mediaRoot), staged.Fact.Scopes[0].MediaRoot)
		require.Nil(t, staged.Fact.Scopes[0].Paths)

		completedBefore, err := repo.ListCompleted(ctx, domain.CategoryAnime)
		require.NoError(t, err)
		require.Empty(t, completedBefore)

		// Restart with unavailable mkvmerge: recovery completes finalization without mkvmerge and without re-tagging.
		wrapped.failPublish = false
		restartRunner := &integrationRemuxRunner{checkAvailableErr: domain.ErrAnimeProcMKVMergeUnavailable}
		restartSvc := animeprocessing.NewService(ctx, qb, repo, restartRunner, &integrationMKVChecker{}, integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		restartSvc.SetRemuxStageChecker(&integrationStageChecker{outcome: animeprocessing.RemuxStageCheckOK})

		recovered, recErr := restartSvc.RecoverRemuxFinalizations(ctx)
		require.NoError(t, recErr)
		require.Equal(t, 1, recovered)
		require.False(t, restartRunner.checkCalled)
		require.Empty(t, restartRunner.builtTargets)
		require.Equal(t, []string{"zamazano"}, qb.getTagCalls())

		completedAfter, err := repo.ListCompleted(ctx, domain.CategoryAnime)
		require.NoError(t, err)
		require.Len(t, completedAfter, 1)
		require.True(t, completedAfter[0].TagAssigned)
		require.Equal(t, "zamazano", completedAfter[0].RemuxTag)
	})

	t.Run("transient_error preserves stage, missing_or_corrupted resets and rebuilds only missing episode", func(t *testing.T) {
		base := t.TempDir()
		rawDir := filepath.Join(base, "raw")
		mediaRoot := filepath.Join(base, "media")
		dataDir := filepath.Join(base, "data")
		require.NoError(t, os.MkdirAll(mediaRoot, 0o750))

		store, err := db.New(dataDir, silent)
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })
		repo := db.NewRepository(store, silent)
		wrapped := &failOncePublishRepo{Repository: repo, failPublish: true}

		const hash = "h-int-reset"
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
		targetDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
		ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		ep2Target := filepath.Join(targetDir, "Frieren - S01E02.mkv")
		mkvChecker := &integrationMKVChecker{
			statuses: map[string]domain.RemuxFileStatus{
				filepath.Clean(ep1Target): domain.RemuxFileIntact,
				filepath.Clean(ep2Target): domain.RemuxFileMissing,
			},
		}
		runner := &integrationRemuxRunner{}
		animeSvc := animeprocessing.NewService(ctx, qb, wrapped, runner, mkvChecker, integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		animeSvc.SetScopeCapturer(historyfs.New())
		animeSvc.SetRemuxStageChecker(&integrationStageChecker{
			outcome: animeprocessing.RemuxStageCheckTransientError,
			reason:  "storage offline",
		})
		applySvc := applyprocessing.NewService(&integrationApplyQB{qb: qb}, repo, animeSvc, applyprocessing.Options{}, silent)

		_, err = animeSvc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		animeSvc.Wait()

		// Step 1: transient_error preserves stage in SQLite.
		_, retryErr := applySvc.RetryAnimeRemux(ctx, hash)
		require.Error(t, retryErr)
		require.Contains(t, retryErr.Error(), "storage offline")
		staged, err := repo.GetRemuxFinalization(ctx, hash)
		require.NoError(t, err)
		require.NotNil(t, staged)

		// Step 2: missing_or_corrupted resets stage, gateway checks PlanDigest and InputSnapshot, rebuilds ONLY episode 2.
		wrapped.failPublish = false
		require.NoError(t, os.Remove(ep2Target))
		runner.mu.Lock()
		runner.builtTargets = nil
		runner.mu.Unlock()
		animeSvc.SetRemuxStageChecker(&integrationStageChecker{
			outcome: animeprocessing.RemuxStageCheckMissingOrCorrupted,
			reason:  "ep02 missing",
		})

		retryRes, retryErr := applySvc.RetryAnimeRemux(ctx, hash)
		require.NoError(t, retryErr)
		require.Equal(t, domain.AnimeProcessStateStarted, retryRes.State)
		require.Equal(t, 1, retryRes.ReusedEpisodesCount)
		require.Equal(t, 1, retryRes.BuildEpisodesCount)
		animeSvc.Wait()

		runner.mu.Lock()
		built := append([]string(nil), runner.builtTargets...)
		runner.mu.Unlock()
		require.Equal(t, []string{"Frieren - S01E02.mkv"}, built)

		completed, err := repo.ListCompleted(ctx, domain.CategoryAnime)
		require.NoError(t, err)
		require.Len(t, completed, 1)
	})

	t.Run("reset with rejected snapshot keeps row failed and visible even when tagged", func(t *testing.T) {
		base := t.TempDir()
		rawDir := filepath.Join(base, "raw")
		mediaRoot := filepath.Join(base, "media")
		dataDir := filepath.Join(base, "data")
		require.NoError(t, os.MkdirAll(mediaRoot, 0o750))

		store, err := db.New(dataDir, silent)
		require.NoError(t, err)
		t.Cleanup(func() { _ = store.Close() })
		repo := db.NewRepository(store, silent)
		wrapped := &failOncePublishRepo{Repository: repo, failPublish: true}

		const hash = "h-int-reset-reject"
		plan := newIntegrationRemuxPlan(t, hash, rawDir)
		rawPlanBytes, err := json.Marshal(plan)
		require.NoError(t, err)
		require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
			ID:               domain.NewUUIDv7(),
			TorrentHash:      hash,
			Title:            plan.Title,
			Season:           1,
			Strategy:         string(domain.StrategyRemux),
			Mode:             string(domain.ModeAuto),
			ProcessingStatus: string(domain.StatusProcessing),
			PlanJSON:         string(rawPlanBytes),
			PlanDigest:       domain.ComputePlanDigest(rawPlanBytes),
		}))

		qb := &integrationQBClient{
			downloads: []animeprocessing.TorrentDownload{{
				Hash:     hash,
				Category: "ani-raw",
				SavePath: rawDir,
				Tags:     []string{"zamazano"},
			}},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/ep01.mkv", Size: 999}, // Changed vs snapshot (1000)
			},
			categorySavePath: map[string]string{"ani-ready": mediaRoot},
		}
		_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
			ID:          domain.RemuxFinalizationID(domain.NewUUIDv7()),
			TorrentHash: hash,
			Tag:         "zamazano",
			Fact: domain.EnrichmentFact{
				TargetPath: filepath.Join(mediaRoot, "Frieren", "Season 01"),
				Summary:    domain.HistorySummaryData{Title: "Frieren", Subtitle: "S01"},
			},
		})
		require.NoError(t, err)

		animeSvc := animeprocessing.NewService(ctx, qb, wrapped, &integrationRemuxRunner{}, &integrationMKVChecker{}, integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		animeSvc.SetRemuxStageChecker(&integrationStageChecker{
			outcome: animeprocessing.RemuxStageCheckMissingOrCorrupted,
			reason:  "file missing",
		})
		applySvc := applyprocessing.NewService(&integrationApplyQB{qb: qb}, repo, animeSvc, applyprocessing.Options{}, silent)

		_, retryErr := applySvc.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplySnapshotMismatch)

		states, err := repo.ListAnimeStatesByHashes(ctx, []string{hash})
		require.NoError(t, err)
		require.Equal(t, domain.StatusFailed, states[hash].ProcessingStatus)
		require.False(t, states[hash].HasPreparedFinalization)
		require.False(t, states[hash].Applied)
	})
}
