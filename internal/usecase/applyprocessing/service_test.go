package applyprocessing_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/applyprocessing"
)

type fakeTorrentClient struct {
	download    applyprocessing.TorrentDownload
	downloadErr error
	files       []applyprocessing.TorrentFile
	filesErr    error

	getDownloadCalls int
	getFilesCalls    int
	renameCalls      int
	setCategoryCalls int
	getCatPathCalls  int
}

func (f *fakeTorrentClient) GetDownload(_ context.Context, _ string) (applyprocessing.TorrentDownload, error) {
	f.getDownloadCalls++
	if f.downloadErr != nil {
		return applyprocessing.TorrentDownload{}, f.downloadErr
	}
	return f.download, nil
}

func (f *fakeTorrentClient) GetFiles(_ context.Context, _ string) ([]applyprocessing.TorrentFile, error) {
	f.getFilesCalls++
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	return append([]applyprocessing.TorrentFile(nil), f.files...), nil
}

func (f *fakeTorrentClient) GetCategorySavePath(_ context.Context, _ string) (string, error) {
	f.getCatPathCalls++
	return "/enriched", nil
}

func (f *fakeTorrentClient) RenameFile(_ context.Context, _, _, _ string) error {
	f.renameCalls++
	return nil
}

func (f *fakeTorrentClient) SetCategory(_ context.Context, _, _ string) error {
	f.setCategoryCalls++
	return nil
}

type fakeHistoryStore struct {
	animeRecord *domain.Anime
	animeErr    error

	saveKinoCalls   int
	saveSerialCalls int
	getAnimeCalls   int
}

func (f *fakeHistoryStore) SaveKino(_ context.Context, _ *domain.Kino) error {
	f.saveKinoCalls++
	return nil
}

func (f *fakeHistoryStore) SaveSerial(_ context.Context, _ *domain.Serial) error {
	f.saveSerialCalls++
	return nil
}

func (f *fakeHistoryStore) GetAnimeByHash(_ context.Context, _ string) (*domain.Anime, error) {
	f.getAnimeCalls++
	if f.animeErr != nil {
		return nil, f.animeErr
	}
	return f.animeRecord, nil
}

type fakeAnimeProcessor struct {
	processResult domain.AnimeProcessResult
	processErr    error
	retryResult   domain.AnimeProcessResult
	retryErr      error

	processCalls int
	lastProcess  domain.AnimeProcessRequest
	retryCalls   int
	lastRetry    string
}

//nolint:gocritic // hugeParam: тестовый двойник реализует контракт AnimeProcessor
func (f *fakeAnimeProcessor) ProcessAnime(_ context.Context, req domain.AnimeProcessRequest) (domain.AnimeProcessResult, error) {
	f.processCalls++
	f.lastProcess = req
	if f.processErr != nil {
		return domain.AnimeProcessResult{}, f.processErr
	}
	return f.processResult, nil
}

func (f *fakeAnimeProcessor) RetryAnimeRemux(_ context.Context, hash string) (domain.AnimeProcessResult, error) {
	f.retryCalls++
	f.lastRetry = hash
	if f.retryErr != nil {
		return domain.AnimeProcessResult{}, f.retryErr
	}
	return f.retryResult, nil
}

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestSnapshot(hash string) domain.InputSnapshot {
	return domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
		{Path: "Show/Ep01.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/Subs/Ep01.ass", Size: 250, Kind: "subtitles"},
	}, "v1", "cfg1")
}

func newTestMoviePlan(snap *domain.InputSnapshot) domain.MovieRenamePlan {
	return domain.MovieRenamePlan{
		TorrentHash:    "h-movie-1",
		MainSourceFile: "Show/Ep01.mkv",
		TargetName:     "Movie (2024).mkv",
		Title:          "Movie",
		Year:           "2024",
		Mode:           domain.ModeAuto,
		Snapshot:       *snap,
		Changes: []domain.MovieRenameChange{
			{SourcePath: "Show/Ep01.mkv", TargetPath: "Show/Movie (2024).mkv"},
		},
	}
}

func newTestSeriesPlan(snap *domain.InputSnapshot) domain.SeriesRenamePlan {
	return domain.SeriesRenamePlan{
		TorrentHash: "h-series-1",
		Title:       "Show",
		Season:      "1",
		SeasonCode:  "S01",
		Mode:        domain.ModeAuto,
		Snapshot:    *snap,
		Changes: []domain.SeriesRenameChange{
			{
				EpisodeNumber: 1,
				SourcePath:    "Show/Ep01.mkv",
				TargetPath:    "Show/Season 01/Show - S01E01.mkv",
				TargetName:    "Show - S01E01.mkv",
			},
		},
	}
}

func newTestAnimePlan(hash string, snap *domain.InputSnapshot, strategy domain.AnimeStrategy) domain.AnimeEnrichmentPlan {
	return domain.AnimeEnrichmentPlan{
		TorrentHash:      hash,
		Title:            "Frieren",
		SeasonCode:       "S01",
		Mode:             domain.ModeAuto,
		DefaultStrategy:  domain.StrategyFlatRename,
		SelectedStrategy: strategy,
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "Show/Ep01.mkv",
				BaseTargetName:  "Frieren - S01E01",
				RemuxTargetName: "Frieren - S01E01.mkv",
				FlatVideoTarget: "Frieren - S01E01.mkv",
			},
		},
		Snapshot: *snap,
	}
}

func TestApplyMovie_PreflightValidationAndSnapshotBlocking(t *testing.T) {
	ctx := context.Background()
	const hash = "h-movie-1"

	t.Run("rejects invalid plan inputs before touching external clients", func(t *testing.T) {
		tc := &fakeTorrentClient{}
		hs := &fakeHistoryStore{}
		ap := &fakeAnimeProcessor{}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{MovieEnrichedCategory: "movies-ready"}, nil)

		_, err := svc.ApplyMovie(ctx, nil)
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{
			Plan: domain.MovieRenamePlan{TorrentHash: hash},
		})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{
			Plan: domain.MovieRenamePlan{
				TorrentHash: hash,
				Changes:     []domain.MovieRenameChange{{SourcePath: "a.mkv", TargetPath: ""}},
			},
		})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		require.Zero(t, tc.getDownloadCalls)
		require.Zero(t, tc.getFilesCalls)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("blocks when snapshot is missing or corrupted", func(t *testing.T) {
		tc := &fakeTorrentClient{}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movies-ready"}, nil)

		plan := newTestMoviePlan(&domain.InputSnapshot{})
		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyInvalidSnapshot)

		snap := newTestSnapshot(hash)
		snap.FilesFingerprint = "tampered"
		plan.Snapshot = snap
		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyInvalidSnapshot)

		require.Zero(t, tc.getDownloadCalls)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("blocks on download not found or qbittorrent unavailable without mutations", func(t *testing.T) {
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)

		tcNotFound := &fakeTorrentClient{downloadErr: domain.ErrApplyDownloadNotFound}
		hs := &fakeHistoryStore{}
		svcNotFound := applyprocessing.NewService(tcNotFound, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movies-ready"}, nil)
		_, err := svcNotFound.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.Zero(t, tcNotFound.renameCalls)
		require.Zero(t, tcNotFound.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)

		tcUnavail := &fakeTorrentClient{filesErr: domain.ErrApplyQBittorrentUnavailable}
		svcUnavail := applyprocessing.NewService(tcUnavail, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movies-ready"}, nil)
		_, err = svcUnavail.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		require.Zero(t, tcUnavail.renameCalls)
		require.Zero(t, tcUnavail.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("blocks on fingerprint mismatch for added, removed, or 1-byte changed file", func(t *testing.T) {
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)

		cases := []struct {
			name  string
			files []applyprocessing.TorrentFile
		}{
			{
				name: "size changed by 1 byte",
				files: []applyprocessing.TorrentFile{
					{Name: "Show/Ep01.mkv", Size: 1001},
					{Name: "Show/Subs/Ep01.ass", Size: 250},
				},
			},
			{
				name: "extra file added",
				files: []applyprocessing.TorrentFile{
					{Name: "Show/Ep01.mkv", Size: 1000},
					{Name: "Show/Subs/Ep01.ass", Size: 250},
					{Name: "Show/Bonus.mkv", Size: 500},
				},
			},
			{
				name: "file removed",
				files: []applyprocessing.TorrentFile{
					{Name: "Show/Ep01.mkv", Size: 1000},
				},
			},
		}

		for _, tcCase := range cases {
			t.Run(tcCase.name, func(t *testing.T) {
				tc := &fakeTorrentClient{
					download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
					files:    tcCase.files,
				}
				hs := &fakeHistoryStore{}
				svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movies-ready"}, nil)

				_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
				require.ErrorIs(t, err, domain.ErrApplySnapshotMismatch)
				require.Equal(t, 1, tc.getDownloadCalls)
				require.Equal(t, 1, tc.getFilesCalls)
				require.Zero(t, tc.renameCalls)
				require.Zero(t, tc.setCategoryCalls)
				require.Zero(t, hs.saveKinoCalls)
			})
		}
	})

	t.Run("passes snapshot check regardless of file order or slashes and checks target category", func(t *testing.T) {
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: `/Show\Subs\Ep01.ass`, Size: 250},
				{Name: `Show\Ep01.mkv`, Size: 1000},
			},
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyTargetCategoryNotSet)
		require.Equal(t, 1, tc.getDownloadCalls)
		require.Equal(t, 1, tc.getFilesCalls)
		require.Zero(t, tc.renameCalls)
	})
}

func TestApplySeries_PreflightValidationAndSnapshotBlocking(t *testing.T) {
	ctx := context.Background()
	const hash = "h-series-1"
	snap := newTestSnapshot(hash)
	plan := newTestSeriesPlan(&snap)

	t.Run("rejects invalid plan", func(t *testing.T) {
		tc := &fakeTorrentClient{}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, nil, applyprocessing.Options{SeriesEnrichedCategory: "series-ready"}, nil)

		_, err := svc.ApplySeries(ctx, nil)
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		_, err = svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: domain.SeriesRenamePlan{TorrentHash: hash}})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)
		require.Zero(t, tc.getDownloadCalls)
	})

	t.Run("blocks on snapshot mismatch, not found, and unavailable", func(t *testing.T) {
		hs := &fakeHistoryStore{}

		tcMismatch := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files:    []applyprocessing.TorrentFile{{Name: "Show/Ep01.mkv", Size: 999}},
		}
		svcMismatch := applyprocessing.NewService(tcMismatch, hs, nil, applyprocessing.Options{SeriesEnrichedCategory: "series-ready"}, nil)
		_, err := svcMismatch.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplySnapshotMismatch)
		require.Zero(t, tcMismatch.renameCalls)
		require.Zero(t, hs.saveSerialCalls)

		tcNotFound := &fakeTorrentClient{downloadErr: domain.ErrApplyDownloadNotFound}
		svcNotFound := applyprocessing.NewService(tcNotFound, hs, nil, applyprocessing.Options{SeriesEnrichedCategory: "series-ready"}, nil)
		_, err = svcNotFound.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)

		tcUnavail := &fakeTorrentClient{downloadErr: errors.New("dial tcp: connection refused")}
		svcUnavail := applyprocessing.NewService(tcUnavail, hs, nil, applyprocessing.Options{SeriesEnrichedCategory: "series-ready"}, nil)
		_, err = svcUnavail.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
	})

	t.Run("passes snapshot check when matching and validates target category", func(t *testing.T) {
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, nil, applyprocessing.Options{}, nil)
		_, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyTargetCategoryNotSet)
		require.Equal(t, 1, tc.getDownloadCalls)
		require.Equal(t, 1, tc.getFilesCalls)
	})
}

func TestApplyAnime_SnapshotCheckAndDelegation(t *testing.T) {
	ctx := context.Background()
	const hash = "h-anime-1"
	snap := newTestSnapshot(hash)

	t.Run("rejects invalid request and invalid strategy without calling processor", func(t *testing.T) {
		tc := &fakeTorrentClient{}
		ap := &fakeAnimeProcessor{}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)

		_, err := svc.ApplyAnime(ctx, nil)
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		_, err = svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{
			Plan:     domain.AnimeEnrichmentPlan{TorrentHash: hash},
			Strategy: domain.AnimeStrategy("unknown"),
		})
		require.ErrorIs(t, err, domain.ErrAnimeProcInvalidStrategy)
		require.Zero(t, tc.getDownloadCalls)
		require.Zero(t, ap.processCalls)
	})

	t.Run("blocks normal apply on invalid snapshot, not found, qbit error, and mismatch", func(t *testing.T) {
		plan := newTestAnimePlan(hash, &snap, domain.StrategyRemux)

		ap := &fakeAnimeProcessor{}
		tcMismatch := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1002},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		svc := applyprocessing.NewService(tcMismatch, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)

		_, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrApplySnapshotMismatch)
		require.Zero(t, ap.processCalls)
		require.Zero(t, tcMismatch.renameCalls)
		require.Zero(t, tcMismatch.setCategoryCalls)

		badPlan := plan
		badPlan.Snapshot = domain.InputSnapshot{}
		_, err = svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: badPlan, Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrApplyInvalidSnapshot)
		require.Zero(t, ap.processCalls)

		tcNotFound := &fakeTorrentClient{downloadErr: domain.ErrApplyDownloadNotFound}
		svcNotFound := applyprocessing.NewService(tcNotFound, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)
		_, err = svcNotFound.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrApplyDownloadNotFound)
		require.Zero(t, ap.processCalls)

		tcUnavail := &fakeTorrentClient{filesErr: domain.ErrApplyQBittorrentUnavailable}
		svcUnavail := applyprocessing.NewService(tcUnavail, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)
		_, err = svcUnavail.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		require.Zero(t, ap.processCalls)
	})

	t.Run("delegates strictly confirmed plan on fingerprint match for remux and flat_rename", func(t *testing.T) {
		plan := newTestAnimePlan(hash, &snap, domain.StrategyRemux)
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads", Category: "ani-raw"},
			files: []applyprocessing.TorrentFile{
				{Name: `Show\Subs\Ep01.ass`, Size: 250},
				{Name: `Show\Ep01.mkv`, Size: 1000},
			},
		}
		wantRes := domain.AnimeProcessResult{
			TorrentHash: hash,
			Title:       "Frieren",
			Strategy:    domain.StrategyRemux,
			State:       domain.AnimeProcessStateStarted,
		}
		ap := &fakeAnimeProcessor{processResult: wantRes}
		var logBuf lockedLogBuffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, ap, applyprocessing.Options{}, logger)

		res, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan})
		require.NoError(t, err)
		require.Equal(t, wantRes, res)
		require.Equal(t, 1, ap.processCalls)
		require.Equal(t, domain.StrategyRemux, ap.lastProcess.Strategy)
		require.False(t, ap.lastProcess.DryRun)
		require.Equal(t, plan, ap.lastProcess.Plan)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, tc.renameCalls)
		require.Contains(t, logBuf.String(), `"msg":"apply processing completed"`)
	})

	t.Run("dry run does not block on snapshot mismatch and logs blueprint json without mutations", func(t *testing.T) {
		plan := newTestAnimePlan(hash, &domain.InputSnapshot{}, domain.StrategyRemux)
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files:    []applyprocessing.TorrentFile{{Name: "changed.mkv", Size: 42}},
		}
		wantRes := domain.AnimeProcessResult{
			TorrentHash: hash,
			Title:       "Frieren",
			Strategy:    domain.StrategyRemux,
			State:       domain.AnimeProcessStateDryRun,
			DryRun:      true,
			Operations: []domain.AnimePlannedFileOp{
				{Kind: "episode", SourcePath: "Show/Ep01.mkv", TargetPath: "/library/Frieren/Season 01/Frieren - S01E01.mkv"},
			},
		}
		ap := &fakeAnimeProcessor{processResult: wantRes}
		hs := &fakeHistoryStore{}
		var logBuf lockedLogBuffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, logger)

		res, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, wantRes, res)
		require.Equal(t, 1, ap.processCalls)
		require.True(t, ap.lastProcess.DryRun)
		require.Zero(t, tc.getDownloadCalls)
		require.Zero(t, tc.getFilesCalls)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
		require.Zero(t, hs.saveSerialCalls)

		logOutput := logBuf.String()
		require.Contains(t, logOutput, `"msg":"apply processing blueprint"`)
		require.Contains(t, logOutput, `"blueprint_json"`)
		require.Contains(t, logOutput, `"operations_count":1`)
	})

	t.Run("propagates partial error from anime processor on flat_rename failure", func(t *testing.T) {
		plan := newTestAnimePlan(hash, &snap, domain.StrategyFlatRename)
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		partialErr := &domain.ApplyPartialError{
			ContentType:     domain.CategoryAnime,
			TorrentHash:     hash,
			FailedStage:     domain.ApplyStageSetCategory,
			FailedStepLabel: "set category ani-ready",
			Cause:           domain.ErrApplyQBittorrentUnavailable,
		}
		ap := &fakeAnimeProcessor{processErr: partialErr}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)

		_, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		var gotPartial *domain.ApplyPartialError
		require.ErrorAs(t, err, &gotPartial)
		require.Equal(t, domain.ApplyStageSetCategory, gotPartial.FailedStage)
		require.Equal(t, 1, ap.processCalls)
	})
}

func TestRetryAnimeRemux_IntegrityAndSnapshotCheck(t *testing.T) {
	ctx := context.Background()
	const hash = "h-retry-1"
	snap := newTestSnapshot(hash)
	validPlan := newTestAnimePlan(hash, &snap, domain.StrategyRemux)
	validPlanBytes, err := json.Marshal(validPlan)
	require.NoError(t, err)
	validDigest := domain.ComputePlanDigest(validPlanBytes)

	t.Run("rejects empty hash before history lookup", func(t *testing.T) {
		hs := &fakeHistoryStore{}
		ap := &fakeAnimeProcessor{}
		svc := applyprocessing.NewService(&fakeTorrentClient{}, hs, ap, applyprocessing.Options{}, nil)

		_, retryErr := svc.RetryAnimeRemux(ctx, "   ")
		require.ErrorIs(t, retryErr, domain.ErrApplyInvalidPlan)
		require.Zero(t, hs.getAnimeCalls)
		require.Zero(t, ap.retryCalls)
	})

	t.Run("returns no retry plan when record missing or PlanJSON empty or non-remux", func(t *testing.T) {
		ap := &fakeAnimeProcessor{}

		svcNoRows := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{animeErr: sql.ErrNoRows}, ap, applyprocessing.Options{}, nil)
		_, retryErr := svcNoRows.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		svcEmptyPlan := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{
			animeRecord: &domain.Anime{TorrentHash: hash, Strategy: string(domain.StrategyRemux), PlanJSON: "  "},
		}, ap, applyprocessing.Options{}, nil)
		_, retryErr = svcEmptyPlan.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		svcFlat := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyFlatRename),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}, ap, applyprocessing.Options{}, nil)
		_, retryErr = svcFlat.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		require.Zero(t, ap.retryCalls)
	})

	t.Run("blocks on corrupted or missing plan digest and malformed JSON", func(t *testing.T) {
		tc := &fakeTorrentClient{}
		ap := &fakeAnimeProcessor{}

		cases := []struct {
			name   string
			record *domain.Anime
		}{
			{
				name: "missing digest",
				record: &domain.Anime{
					TorrentHash: hash,
					Strategy:    string(domain.StrategyRemux),
					PlanJSON:    string(validPlanBytes),
					PlanDigest:  "",
				},
			},
			{
				name: "mismatched digest",
				record: &domain.Anime{
					TorrentHash: hash,
					Strategy:    string(domain.StrategyRemux),
					PlanJSON:    string(validPlanBytes),
					PlanDigest:  strings.Repeat("0", 64),
				},
			},
			{
				name: "invalid JSON with matching digest",
				record: &domain.Anime{
					TorrentHash: hash,
					Strategy:    string(domain.StrategyRemux),
					PlanJSON:    "{not-json",
					PlanDigest:  domain.ComputePlanDigest([]byte("{not-json")),
				},
			},
			{
				name: "plan torrent hash mismatch with matching digest",
				record: func() *domain.Anime {
					otherPlan := newTestAnimePlan("other-hash", &snap, domain.StrategyRemux)
					raw, marshalErr := json.Marshal(otherPlan)
					require.NoError(t, marshalErr)
					return &domain.Anime{
						TorrentHash: hash,
						Strategy:    string(domain.StrategyRemux),
						PlanJSON:    string(raw),
						PlanDigest:  domain.ComputePlanDigest(raw),
					}
				}(),
			},
		}

		for _, tcCase := range cases {
			t.Run(tcCase.name, func(t *testing.T) {
				svc := applyprocessing.NewService(tc, &fakeHistoryStore{animeRecord: tcCase.record}, ap, applyprocessing.Options{}, nil)
				_, retryErr := svc.RetryAnimeRemux(ctx, hash)
				require.ErrorIs(t, retryErr, domain.ErrApplyPlanCorrupted)
				require.Zero(t, tc.getDownloadCalls)
				require.Zero(t, ap.retryCalls)
			})
		}
	})

	t.Run("blocks when saved plan snapshot is invalid or torrent files changed", func(t *testing.T) {
		ap := &fakeAnimeProcessor{}

		noSnapPlan := validPlan
		noSnapPlan.Snapshot = domain.InputSnapshot{}
		noSnapBytes, marshalErr := json.Marshal(noSnapPlan)
		require.NoError(t, marshalErr)
		svcNoSnap := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(noSnapBytes),
				PlanDigest:  domain.ComputePlanDigest(noSnapBytes),
			},
		}, ap, applyprocessing.Options{}, nil)
		_, retryErr := svcNoSnap.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplyInvalidSnapshot)
		require.Zero(t, ap.retryCalls)

		hsValid := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}

		tcMismatch := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files:    []applyprocessing.TorrentFile{{Name: "Show/Ep01.mkv", Size: 1000}},
		}
		svcMismatch := applyprocessing.NewService(tcMismatch, hsValid, ap, applyprocessing.Options{}, nil)
		_, retryErr = svcMismatch.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplySnapshotMismatch)
		require.Zero(t, ap.retryCalls)

		tcNotFound := &fakeTorrentClient{downloadErr: domain.ErrApplyDownloadNotFound}
		svcNotFound := applyprocessing.NewService(tcNotFound, hsValid, ap, applyprocessing.Options{}, nil)
		_, retryErr = svcNotFound.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplyDownloadNotFound)
		require.Zero(t, ap.retryCalls)

		tcUnavail := &fakeTorrentClient{downloadErr: domain.ErrApplyQBittorrentUnavailable}
		svcUnavail := applyprocessing.NewService(tcUnavail, hsValid, ap, applyprocessing.Options{}, nil)
		_, retryErr = svcUnavail.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplyQBittorrentUnavailable)
		require.Zero(t, ap.retryCalls)
	})

	t.Run("delegates retry to AnimeProcessor when digest and snapshot match", func(t *testing.T) {
		hs := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/downloads"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		wantRes := domain.AnimeProcessResult{
			TorrentHash:         hash,
			Strategy:            domain.StrategyRemux,
			State:               domain.AnimeProcessStateStarted,
			ReusedEpisodesCount: 1,
			BuildEpisodesCount:  0,
		}
		ap := &fakeAnimeProcessor{retryResult: wantRes}
		svc := applyprocessing.NewService(tc, hs, ap, applyprocessing.Options{}, nil)

		res, retryErr := svc.RetryAnimeRemux(ctx, " "+hash+" ")
		require.NoError(t, retryErr)
		require.Equal(t, wantRes, res)
		require.Equal(t, 1, ap.retryCalls)
		require.Equal(t, hash, ap.lastRetry)
	})
}

func TestNewService_NilLoggerSafety(t *testing.T) {
	ctx := context.Background()
	const hash = "h-nil-log"
	plan := newTestAnimePlan(hash, &domain.InputSnapshot{}, domain.StrategyFlatRename)
	ap := &fakeAnimeProcessor{
		processResult: domain.AnimeProcessResult{
			TorrentHash: hash,
			State:       domain.AnimeProcessStateDryRun,
			DryRun:      true,
		},
	}
	svc := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{}, ap, applyprocessing.Options{}, nil)

	res, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, DryRun: true})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)

	_, err = svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{Plan: plan, DryRun: false})
	require.ErrorIs(t, err, domain.ErrApplyInvalidSnapshot)
}
