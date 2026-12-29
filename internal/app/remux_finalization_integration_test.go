package app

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

	"zamazka/internal/app/qbadapter"
	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/syncguard"
	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/processinghistory"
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

func (*integrationMKVChecker) CheckDir(_ context.Context, _ string) error {
	return nil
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

func TestDeleteRemuxOnlyTagCaseMismatchAvoidsDownloadsLimbo(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	mediaRoot := t.TempDir()
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := db.New(dataDir, silent)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, silent)
	cleaner := historyfs.New()
	guard := syncguard.New()

	const hash = "h-case-limbo"
	seasonDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
	require.NoError(t, os.MkdirAll(seasonDir, 0o750))
	mkvPath := filepath.Join(seasonDir, "Frieren - S01E01.mkv")
	require.NoError(t, os.WriteFile(mkvPath, []byte("mkv-bytes"), 0o600))

	scope := domain.HistoryScope{
		Root:        mediaRoot,
		MediaRoot:   mediaRoot,
		PrivateDirs: []string{filepath.Join(mediaRoot, "Frieren"), seasonDir},
		Paths:       []domain.HistoryPath{{Path: mkvPath, Kind: domain.ArtifactRemuxEpisode}},
	}
	evidence, err := cleaner.Capture(ctx, &scope)
	require.NoError(t, err)
	require.Len(t, evidence.Items, 1)
	scope.Paths = nil

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID:               domain.NewUUIDv7(),
		TorrentHash:      hash,
		Title:            "Frieren",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             string(domain.ModeAuto),
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         filepath.Join(t.TempDir(), "ani-raw"),
		TargetPath:       seasonDir,
	}))
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		ID:          domain.RemuxFinalizationID(domain.NewUUIDv7()),
		TorrentHash: hash,
		Tag:         "zamazano",
		Fact: domain.EnrichmentFact{
			Category:   "ani-raw",
			Tag:        "zamazano",
			TargetPath: seasonDir,
			Summary: domain.HistorySummaryData{
				Title:    "Frieren",
				Subtitle: "S01",
				Strategy: domain.StrategyRemux,
				RemuxTag: "zamazano",
			},
			Files: []domain.HistoryFactFile{{
				Kind:     domain.ArtifactRemuxEpisode,
				Path:     mkvPath,
				Identity: evidence.Items[0].Identity,
			}},
			Scopes: []domain.HistoryScope{scope},
		},
	})
	require.NoError(t, err)
	key, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)

	qb := &remuxHistoryQBStub{
		downloads: []qbtypes.Download{{
			Hash:     hash,
			Name:     "Frieren",
			Category: "ani-raw",
			Tags:     "subs, Zamazano",
		}},
	}
	dlSvc := downloads.NewService(qbadapter.NewDownloads(qb), repo, downloads.Options{
		Categories: downloads.Categories{AnimePending: "ani-raw"},
		RemuxTag:   "zamazano",
	})
	before, err := dlSvc.List(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, before)

	historySvc, err := processinghistory.NewService(repo, qbadapter.NewHistory(qb), cleaner, guard, silent)
	require.NoError(t, err)
	detail, err := historySvc.Detail(ctx, key)
	require.NoError(t, err)

	// Simulate qBittorrent removing the exact tag passed in RemoveTags.
	outcome, err := historySvc.Execute(ctx, domain.HistoryCommand{
		Key:      key,
		Revision: detail.Revision,
		Action:   domain.HistoryActionDeleteRemuxFiles,
	})
	require.NoError(t, err)
	require.True(t, outcome.HistoryRemoved)
	require.Equal(t, []remuxRemoveTagsCall{{hash: hash, tags: []string{"Zamazano"}}}, qb.removeCalls)

	qb.downloads[0].Tags = "subs"
	after, err := dlSvc.List(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, after, 1)
	require.Equal(t, hash, after[0].Hash)
}

type remuxRemoveTagsCall struct {
	hash string
	tags []string
}

type remuxHistoryQBStub struct {
	qbtypes.Client
	downloads   []qbtypes.Download
	removeCalls []remuxRemoveTagsCall
}

func (s *remuxHistoryQBStub) GetDownloads(_ context.Context, _ string) ([]qbtypes.Download, error) {
	return s.downloads, nil
}

func (s *remuxHistoryQBStub) GetDownloadsByHashes(_ context.Context, _ []string) ([]qbtypes.Download, error) {
	return s.downloads, nil
}

func (s *remuxHistoryQBStub) RemoveTags(_ context.Context, hash string, tags []string) error {
	s.removeCalls = append(s.removeCalls, remuxRemoveTagsCall{hash: hash, tags: tags})
	return nil
}

func TestRemuxSupersededCleanupIntegration_WithHistoryFSAndRecovery(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()
	rawDir := t.TempDir()
	readyDir := t.TempDir()
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := db.New(dataDir, silent)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, silent)
	cleaner := historyfs.New()
	mkvChecker := remuxer.NewMKVChecker()
	guard := syncguard.New()

	const hash = "h-superseded-recover"
	oldDir := filepath.Join(readyDir, "Old Anime", "Season 01")
	require.NoError(t, os.MkdirAll(filepath.Join(oldDir, "extras"), 0o750))
	oldEp1 := filepath.Join(oldDir, "Old Anime - S01E01.mkv")
	oldExtra := filepath.Join(oldDir, "extras", "NCOP.mkv")
	require.NoError(t, os.WriteFile(oldEp1, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("old-ep1")...), 0o600))
	require.NoError(t, os.WriteFile(oldExtra, []byte("old-extra"), 0o600))

	newDir := filepath.Join(readyDir, "New Anime", "Season 01")
	require.NoError(t, os.MkdirAll(newDir, 0o750))
	newEp1 := filepath.Join(newDir, "New Anime - S01E01.mkv")
	require.NoError(t, os.WriteFile(newEp1, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("new-ep1")...), 0o600))

	// Capture old artifacts into DB as previous failed remux.
	oldScope := domain.HistoryScope{
		Root:      readyDir,
		MediaRoot: readyDir,
		Paths: []domain.HistoryPath{
			{Path: oldEp1, Kind: domain.ArtifactRemuxEpisode},
			{Path: oldExtra, Kind: domain.ArtifactRemuxExtra},
		},
	}
	oldEv, err := cleaner.Capture(ctx, &oldScope)
	require.NoError(t, err)

	require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
		ID:               domain.NewUUIDv7(),
		TorrentHash:      hash,
		Title:            "Old Anime",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             string(domain.ModeAuto),
		ProcessingStatus: string(domain.StatusFailed),
		SavePath:         rawDir,
		TargetPath:       oldDir,
	}))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, hash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:  1,
		TargetName:     "Old Anime - S01E01.mkv",
		TargetFilePath: oldEp1,
		FileSize:       oldEv.Items[0].Identity.Size,
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: hash,
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    oldEp1,
		Identity:    oldEv.Items[0].Identity,
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: hash,
		Kind:        domain.ArtifactRemuxExtra,
		FilePath:    oldExtra,
		Identity:    oldEv.Items[1].Identity,
	}))

	// Stage a new completion with SupersededScopes referencing old files, then recover it on startup.
	newScope := domain.HistoryScope{
		Root:        readyDir,
		MediaRoot:   readyDir,
		PrivateDirs: []string{filepath.Join(readyDir, "New Anime"), newDir},
		Paths:       []domain.HistoryPath{{Path: newEp1, Kind: domain.ArtifactRemuxEpisode}},
	}
	newEv, err := cleaner.Capture(ctx, &newScope)
	require.NoError(t, err)
	newScope.Paths = nil

	supersededScope := domain.HistoryScope{
		Root:        readyDir,
		MediaRoot:   readyDir,
		PrivateDirs: []string{filepath.Join(readyDir, "Old Anime"), oldDir, filepath.Join(oldDir, "extras")},
		Paths: []domain.HistoryPath{
			{Path: oldEp1, Kind: domain.ArtifactRemuxEpisode, Identity: oldEv.Items[0].Identity},
			{Path: oldExtra, Kind: domain.ArtifactRemuxExtra, Identity: oldEv.Items[1].Identity},
		},
	}

	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		ID:          domain.RemuxFinalizationID(domain.NewUUIDv7()),
		TorrentHash: hash,
		Tag:         "zamazano",
		Fact: domain.EnrichmentFact{
			Category:   "ani-raw",
			Tag:        "zamazano",
			TargetPath: newDir,
			Summary: domain.HistorySummaryData{
				Title:    "New Anime",
				Subtitle: "S01",
				Strategy: domain.StrategyRemux,
				RemuxTag: "zamazano",
			},
			Files: []domain.HistoryFactFile{{
				Kind:     domain.ArtifactRemuxEpisode,
				Path:     newEp1,
				Identity: newEv.Items[0].Identity,
			}},
			Scopes: []domain.HistoryScope{newScope},
		},
		SupersededScopes: []domain.HistoryScope{supersededScope},
	})
	require.NoError(t, err)

	qb := &integrationQBClient{
		downloads: []animeprocessing.TorrentDownload{{Hash: hash, Name: "Anime", Category: "ani-raw"}},
	}
	svc := animeprocessing.NewService(ctx, qb, repo, &integrationRemuxRunner{}, mkvChecker, integrationDiskChecker{}, animeprocessing.Options{
		EnrichedCategory: "ani-ready",
		RemuxTag:         "zamazano",
	}, silent)
	svc.SetScopeCapturer(cleaner)
	svc.SetScopeCleaner(cleaner)
	svc.SetRemuxStageChecker(qbadapter.NewRemuxStageChecker(cleaner, mkvChecker))
	svc.SetMutationGuard(guard)

	recovered, err := svc.RecoverRemuxFinalizations(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)

	// Old files and emptied old dirs are removed; new file remains intact.
	require.NoFileExists(t, oldEp1)
	require.NoFileExists(t, oldExtra)
	require.NoDirExists(t, filepath.Join(readyDir, "Old Anime"))
	require.FileExists(t, newEp1)
}

func TestSupersededCleanupViaProcessAnime_RealHistoryFS(t *testing.T) {
	ctx := t.Context()
	silent := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("remux re-plan removes real superseded episode via ProcessAnime", func(t *testing.T) {
		base := t.TempDir()
		dataDir := filepath.Join(base, "data")
		rawDir := filepath.Join(base, "raw")
		readyDir := filepath.Join(base, "ready")
		require.NoError(t, os.MkdirAll(filepath.Join(rawDir, "Show"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rawDir, "Show", "ep01.mkv"), []byte("video"), 0o600))

		store, err := db.New(dataDir, silent)
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		repo := db.NewRepository(store, silent)
		cleaner := historyfs.New()
		mkvChecker := remuxer.NewMKVChecker()

		const hash = "h-proc-sup-remux"
		oldDir := filepath.Join(readyDir, "Old Anime", "Season 01")
		require.NoError(t, os.MkdirAll(oldDir, 0o750))
		oldEp1 := filepath.Join(oldDir, "Old Anime - S01E01.mkv")
		require.NoError(t, os.WriteFile(oldEp1, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("old-ep1")...), 0o600))

		oldEv, err := cleaner.Capture(ctx, &domain.HistoryScope{
			Root:      readyDir,
			MediaRoot: readyDir,
			Paths:     []domain.HistoryPath{{Path: oldEp1, Kind: domain.ArtifactRemuxEpisode}},
		})
		require.NoError(t, err)

		require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
			ID:               domain.NewUUIDv7(),
			TorrentHash:      hash,
			Title:            "Old Anime",
			Season:           1,
			Strategy:         string(domain.StrategyRemux),
			Mode:             string(domain.ModeAuto),
			ProcessingStatus: string(domain.StatusFailed),
			SavePath:         rawDir,
			TargetPath:       oldDir,
		}))
		require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: hash,
			Kind:        domain.ArtifactRemuxEpisode,
			FilePath:    oldEp1,
			Identity:    oldEv.Items[0].Identity,
		}))

		qb := &integrationQBClient{
			downloads:        []animeprocessing.TorrentDownload{{Hash: hash, Name: "Show", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		svc := animeprocessing.NewService(ctx, qb, repo, &integrationRemuxRunner{}, mkvChecker, integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		svc.SetScopeCapturer(cleaner)
		svc.SetScopeCleaner(cleaner)
		svc.SetRemuxStageChecker(qbadapter.NewRemuxStageChecker(cleaner, mkvChecker))

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:      hash,
			Title:            "New Anime",
			SeasonCode:       "S02",
			DefaultStrategy:  domain.StrategyRemux,
			SelectedStrategy: domain.StrategyRemux,
			Episodes: []domain.AnimeEpisodePlan{{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "Show/ep01.mkv",
				RemuxTargetName: "New Anime - S02E01.mkv",
			}},
		}
		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		svc.Wait()

		require.NoFileExists(t, oldEp1)
		require.NoDirExists(t, filepath.Join(readyDir, "Old Anime"))
		require.FileExists(t, filepath.Join(readyDir, "New Anime", "Season 02", "New Anime - S02E01.mkv"))
	})

	t.Run("switch to flat_rename removes real superseded remux episode via ProcessAnime", func(t *testing.T) {
		base := t.TempDir()
		dataDir := filepath.Join(base, "data")
		rawDir := filepath.Join(base, "raw")
		readyDir := filepath.Join(base, "ready")
		require.NoError(t, os.MkdirAll(filepath.Join(rawDir, "Show"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rawDir, "Show", "ep01.mkv"), []byte("video"), 0o600))

		store, err := db.New(dataDir, silent)
		require.NoError(t, err)
		defer func() { _ = store.Close() }()
		repo := db.NewRepository(store, silent)
		cleaner := historyfs.New()

		const hash = "h-proc-sup-flat"
		oldDir := filepath.Join(readyDir, "Old Anime", "Season 01")
		require.NoError(t, os.MkdirAll(oldDir, 0o750))
		oldEp1 := filepath.Join(oldDir, "Old Anime - S01E01.mkv")
		require.NoError(t, os.WriteFile(oldEp1, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte("old-ep1")...), 0o600))

		oldEv, err := cleaner.Capture(ctx, &domain.HistoryScope{
			Root:      readyDir,
			MediaRoot: readyDir,
			Paths:     []domain.HistoryPath{{Path: oldEp1, Kind: domain.ArtifactRemuxEpisode}},
		})
		require.NoError(t, err)

		require.NoError(t, repo.SaveAnime(ctx, &domain.Anime{
			ID:               domain.NewUUIDv7(),
			TorrentHash:      hash,
			Title:            "Old Anime",
			Season:           1,
			Strategy:         string(domain.StrategyRemux),
			Mode:             string(domain.ModeAuto),
			ProcessingStatus: string(domain.StatusFailed),
			SavePath:         rawDir,
			TargetPath:       oldDir,
		}))
		require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: hash,
			Kind:        domain.ArtifactRemuxEpisode,
			FilePath:    oldEp1,
			Identity:    oldEv.Items[0].Identity,
		}))

		qb := &integrationQBClient{
			downloads:        []animeprocessing.TorrentDownload{{Hash: hash, Name: "Show", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		svc := animeprocessing.NewService(ctx, qb, repo, &integrationRemuxRunner{}, remuxer.NewMKVChecker(), integrationDiskChecker{}, animeprocessing.Options{
			EnrichedCategory: "ani-ready",
			RemuxTag:         "zamazano",
		}, silent)
		svc.SetScopeCapturer(cleaner)
		svc.SetScopeCleaner(cleaner)

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:      hash,
			Title:            "Old Anime",
			SeasonCode:       "S01",
			DefaultStrategy:  domain.StrategyFlatRename,
			SelectedStrategy: domain.StrategyFlatRename,
			Episodes: []domain.AnimeEpisodePlan{{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "Show/ep01.mkv",
				FlatVideoTarget: "Old Anime - S01E01.mkv",
			}},
		}
		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		for _, w := range res.Warnings {
			require.NotContains(t, w, "failed to clean superseded")
		}

		require.NoFileExists(t, oldEp1)
		require.NoDirExists(t, filepath.Join(readyDir, "Old Anime"))
	})
}
