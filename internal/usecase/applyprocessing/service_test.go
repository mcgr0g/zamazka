package applyprocessing_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/usecase/applyprocessing"
)

type renameCall struct {
	hash    string
	oldPath string
	newPath string
}

type setCategoryCall struct {
	hash     string
	category string
}

type fakeTorrentClient struct {
	download            applyprocessing.TorrentDownload
	downloads           []applyprocessing.TorrentDownload
	downloadErr         error
	files               []applyprocessing.TorrentFile
	filesErr            error
	categorySavePaths   map[string]string
	categorySavePathErr error
	renameErrAtCall     int
	renameErr           error
	setCategoryErr      error

	getDownloadCalls int
	getFilesCalls    int
	renameCalls      int
	setCategoryCalls int
	getCatPathCalls  int

	renames     []renameCall
	categories  []setCategoryCall
	callOrder   []string
	downloadIdx int
}

func (f *fakeTorrentClient) GetDownload(_ context.Context, _ string) (applyprocessing.TorrentDownload, error) {
	f.getDownloadCalls++
	if f.downloadErr != nil {
		return applyprocessing.TorrentDownload{}, f.downloadErr
	}
	if len(f.downloads) > 0 {
		idx := f.downloadIdx
		if idx >= len(f.downloads) {
			idx = len(f.downloads) - 1
		}
		f.downloadIdx++
		return f.downloads[idx], nil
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

func (f *fakeTorrentClient) GetCategorySavePath(_ context.Context, category string) (string, error) {
	f.getCatPathCalls++
	f.callOrder = append(f.callOrder, "get_category_save_path")
	if f.categorySavePathErr != nil {
		return "", f.categorySavePathErr
	}
	if f.categorySavePaths != nil {
		return f.categorySavePaths[category], nil
	}
	return "/enriched", nil
}

func (f *fakeTorrentClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.renameCalls++
	f.callOrder = append(f.callOrder, "rename:"+oldPath)
	if f.renameErr != nil && (f.renameErrAtCall == 0 || f.renameCalls == f.renameErrAtCall) {
		return f.renameErr
	}
	f.renames = append(f.renames, renameCall{hash: hash, oldPath: oldPath, newPath: newPath})
	return nil
}

func (f *fakeTorrentClient) SetCategory(_ context.Context, hash, category string) error {
	f.setCategoryCalls++
	f.callOrder = append(f.callOrder, "set_category:"+category)
	if f.setCategoryErr != nil {
		return f.setCategoryErr
	}
	f.categories = append(f.categories, setCategoryCall{hash: hash, category: category})
	return nil
}

type fakeHistoryStore struct {
	animeRecord *domain.Anime
	animeErr    error

	saveKinoErr      error
	saveSerialErr    error
	savedKinos       []*domain.Kino
	savedSerials     []*domain.Serial
	savedKinoFacts   []*domain.EnrichmentFact
	savedSerialFacts []*domain.EnrichmentFact
	returnedKinoID   string
	returnedSerialID string

	saveKinoCalls      int
	saveSerialCalls    int
	replaceKinoCalls   int
	replaceSerialCalls int
	lastReplaceTarget  *domain.HistoryReplaceTarget
	supersededScopes   []domain.HistoryScope
	completedHashes    map[string]bool
	replaceErr         error
	getAnimeCalls      int
	getStageCalls      int

	stagedRemux    *domain.RemuxCompletion
	stagedRemuxErr error
}

func (f *fakeHistoryStore) IsCompletedHash(_ context.Context, hash string) (bool, error) {
	return f.completedHashes[hash], nil
}

func (f *fakeHistoryStore) ReplaceCompletedKinoHash(
	_ context.Context,
	target *domain.HistoryReplaceTarget,
	kino *domain.Kino,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	f.replaceKinoCalls++
	f.lastReplaceTarget = target
	if f.replaceErr != nil {
		return domain.HistoryKey{}, nil, f.replaceErr
	}
	if kino != nil {
		cp := *kino
		f.savedKinos = append(f.savedKinos, &cp)
	}
	if fact != nil {
		fcp := *fact
		f.savedKinoFacts = append(f.savedKinoFacts, &fcp)
	}
	return target.Key, append([]domain.HistoryScope(nil), f.supersededScopes...), nil
}

func (f *fakeHistoryStore) ReplaceCompletedSerialHash(
	_ context.Context,
	target *domain.HistoryReplaceTarget,
	serial *domain.Serial,
	fact *domain.EnrichmentFact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	f.replaceSerialCalls++
	f.lastReplaceTarget = target
	if f.replaceErr != nil {
		return domain.HistoryKey{}, nil, f.replaceErr
	}
	if serial != nil {
		cp := *serial
		f.savedSerials = append(f.savedSerials, &cp)
	}
	if fact != nil {
		fcp := *fact
		f.savedSerialFacts = append(f.savedSerialFacts, &fcp)
	}
	return target.Key, append([]domain.HistoryScope(nil), f.supersededScopes...), nil
}

func (f *fakeHistoryStore) SaveCompletedKino(_ context.Context, kino *domain.Kino, fact *domain.EnrichmentFact) (domain.HistoryKey, error) {
	f.saveKinoCalls++
	if f.saveKinoErr != nil {
		return domain.HistoryKey{}, f.saveKinoErr
	}
	id := ""
	if kino != nil {
		cp := *kino
		f.savedKinos = append(f.savedKinos, &cp)
		id = kino.ID
	}
	if fact != nil {
		fcp := *fact
		f.savedKinoFacts = append(f.savedKinoFacts, &fcp)
	}
	if f.returnedKinoID != "" {
		id = f.returnedKinoID
	}
	return domain.HistoryKey{ContentType: domain.CategoryKino, ID: id}, nil
}

func (f *fakeHistoryStore) SaveCompletedSerial(_ context.Context, serial *domain.Serial, fact *domain.EnrichmentFact) (domain.HistoryKey, error) {
	f.saveSerialCalls++
	if f.saveSerialErr != nil {
		return domain.HistoryKey{}, f.saveSerialErr
	}
	id := ""
	if serial != nil {
		cp := *serial
		f.savedSerials = append(f.savedSerials, &cp)
		id = serial.ID
	}
	if fact != nil {
		fcp := *fact
		f.savedSerialFacts = append(f.savedSerialFacts, &fcp)
	}
	if f.returnedSerialID != "" {
		id = f.returnedSerialID
	}
	return domain.HistoryKey{ContentType: domain.CategorySerial, ID: id}, nil
}

func (f *fakeHistoryStore) GetAnimeByHash(_ context.Context, _ string) (*domain.Anime, error) {
	f.getAnimeCalls++
	if f.animeErr != nil {
		return nil, f.animeErr
	}
	return f.animeRecord, nil
}

func (f *fakeHistoryStore) GetRemuxFinalization(_ context.Context, _ string) (*domain.RemuxCompletion, error) {
	f.getStageCalls++
	if f.stagedRemuxErr != nil {
		return nil, f.stagedRemuxErr
	}
	return f.stagedRemux, nil
}

type fakeAnimeProcessor struct {
	history *fakeHistoryStore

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
func (f *fakeAnimeProcessor) ProcessAnimeWithVerifier(
	ctx context.Context,
	req domain.AnimeProcessRequest,
	verify func(ctx context.Context) error,
) (domain.AnimeProcessResult, error) {
	if verify != nil {
		if err := verify(ctx); err != nil {
			return domain.AnimeProcessResult{}, err
		}
	}
	f.processCalls++
	f.lastProcess = req
	if f.processErr != nil {
		return domain.AnimeProcessResult{}, f.processErr
	}
	return f.processResult, nil
}

func (f *fakeAnimeProcessor) RetryAnimeRemuxWithVerifier(
	ctx context.Context,
	hash string,
	verifyPlan func(ctx context.Context, anime *domain.Anime) error,
) (domain.AnimeProcessResult, error) {
	if f.history != nil {
		staged, err := f.history.GetRemuxFinalization(ctx, hash)
		if err != nil {
			return domain.AnimeProcessResult{}, err
		}
		if staged != nil {
			f.retryCalls++
			f.lastRetry = hash
			if f.retryErr != nil {
				return domain.AnimeProcessResult{}, f.retryErr
			}
			if f.retryResult.State != domain.AnimeProcessStateRemuxStageReset {
				return f.retryResult, nil
			}
		}

		anime, err := f.history.GetAnimeByHash(ctx, hash)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, domain.ErrAnimeProcNoRetryPlan) {
				return domain.AnimeProcessResult{}, domain.ErrAnimeProcNoRetryPlan
			}
			return domain.AnimeProcessResult{}, err
		}
		if verifyPlan != nil {
			if verifyErr := verifyPlan(ctx, anime); verifyErr != nil {
				return domain.AnimeProcessResult{}, verifyErr
			}
		}
	} else if verifyPlan != nil {
		if verifyErr := verifyPlan(ctx, nil); verifyErr != nil {
			return domain.AnimeProcessResult{}, verifyErr
		}
	}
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
		hsNoRows := &fakeHistoryStore{animeErr: sql.ErrNoRows}
		svcNoRows := applyprocessing.NewService(&fakeTorrentClient{}, hsNoRows, &fakeAnimeProcessor{history: hsNoRows}, applyprocessing.Options{}, nil)
		_, retryErr := svcNoRows.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		hsEmptyPlan := &fakeHistoryStore{
			animeRecord: &domain.Anime{TorrentHash: hash, Strategy: string(domain.StrategyRemux), PlanJSON: "  "},
		}
		svcEmptyPlan := applyprocessing.NewService(&fakeTorrentClient{}, hsEmptyPlan, &fakeAnimeProcessor{history: hsEmptyPlan}, applyprocessing.Options{}, nil)
		_, retryErr = svcEmptyPlan.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		hsFlat := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyFlatRename),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		apFlat := &fakeAnimeProcessor{history: hsFlat}
		svcFlat := applyprocessing.NewService(&fakeTorrentClient{}, hsFlat, apFlat, applyprocessing.Options{}, nil)
		_, retryErr = svcFlat.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcNoRetryPlan)

		require.Zero(t, apFlat.retryCalls)
	})

	t.Run("blocks on corrupted or missing plan digest and malformed JSON", func(t *testing.T) {
		tc := &fakeTorrentClient{}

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
				hsCase := &fakeHistoryStore{animeRecord: tcCase.record}
				apCase := &fakeAnimeProcessor{history: hsCase}
				svc := applyprocessing.NewService(tc, hsCase, apCase, applyprocessing.Options{}, nil)
				_, retryErr := svc.RetryAnimeRemux(ctx, hash)
				require.ErrorIs(t, retryErr, domain.ErrApplyPlanCorrupted)
				require.Zero(t, tc.getDownloadCalls)
				require.Zero(t, apCase.retryCalls)
			})
		}
	})

	t.Run("blocks when saved plan snapshot is invalid or torrent files changed", func(t *testing.T) {
		noSnapPlan := validPlan
		noSnapPlan.Snapshot = domain.InputSnapshot{}
		noSnapBytes, marshalErr := json.Marshal(noSnapPlan)
		require.NoError(t, marshalErr)
		hsNoSnap := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(noSnapBytes),
				PlanDigest:  domain.ComputePlanDigest(noSnapBytes),
			},
		}
		apNoSnap := &fakeAnimeProcessor{history: hsNoSnap}
		svcNoSnap := applyprocessing.NewService(&fakeTorrentClient{}, hsNoSnap, apNoSnap, applyprocessing.Options{}, nil)
		_, retryErr := svcNoSnap.RetryAnimeRemux(ctx, hash)
		require.ErrorIs(t, retryErr, domain.ErrApplyInvalidSnapshot)
		require.Zero(t, apNoSnap.retryCalls)

		hsValid := &fakeHistoryStore{
			animeRecord: &domain.Anime{
				TorrentHash: hash,
				Strategy:    string(domain.StrategyRemux),
				PlanJSON:    string(validPlanBytes),
				PlanDigest:  validDigest,
			},
		}
		ap := &fakeAnimeProcessor{history: hsValid}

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
		ap := &fakeAnimeProcessor{history: hs, retryResult: wantRes}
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

func TestApplyMovie_SyncSuccessAndStrictPlan(t *testing.T) {
	ctx := context.Background()
	const hash = "h-movie-sync"
	snap := domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
		{Path: "Movie/Main.mkv", Size: 5000, Kind: "main"},
		{Path: "Movie/AlreadyGood.mkv", Size: 1000, Kind: "main"},
		{Path: "Movie/Trailer.mkv", Size: 500, Kind: "skip"},
	}, "v1", "cfg1")

	plan := domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: "Movie/Main.mkv",
		TargetName:     "Blade Runner (1982).mkv",
		Title:          "Blade Runner",
		Year:           "1982",
		Mode:           domain.ModeManual,
		MatchedPattern: `(?P<title>.+)\.(?P<year>\d{4})`,
		DetectedParts:  []string{"1982", "1080p"},
		Snapshot:       snap,
		Changes: []domain.MovieRenameChange{
			{SourcePath: "Movie/Main.mkv", TargetPath: "Movie/Blade Runner (1982).mkv"},
			{SourcePath: "Movie/AlreadyGood.mkv", TargetPath: "Movie/AlreadyGood.mkv"},
		},
		SkippedFiles: []string{"Movie/Trailer.mkv"},
	}
	wantPlanBytes, err := json.Marshal(plan)
	require.NoError(t, err)
	wantDigest := domain.ComputePlanDigest(wantPlanBytes)

	tc := &fakeTorrentClient{
		download: applyprocessing.TorrentDownload{
			Hash:     hash,
			Name:     "Blade.Runner.1982",
			Category: "movie-pending",
			SavePath: "/downloads/movie-pending",
			State:    "uploading",
			AutoTMM:  false,
		},
		files: []applyprocessing.TorrentFile{
			{Name: "Movie/Main.mkv", Size: 5000},
			{Name: "Movie/AlreadyGood.mkv", Size: 1000},
			{Name: "Movie/Trailer.mkv", Size: 500},
		},
		categorySavePaths: map[string]string{
			"movie-enriched": "/downloads/movie-enriched",
		},
	}
	hs := &fakeHistoryStore{}
	var logBuf lockedLogBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
		MoviePendingCategory:  "movie-pending",
		MovieEnrichedCategory: "movie-enriched",
	}, logger)

	res, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
	require.NoError(t, err)
	require.Equal(t, domain.CategoryKino, res.ContentType)
	require.Equal(t, hash, res.TorrentHash)
	require.Equal(t, "Blade Runner", res.Title)
	require.Equal(t, "1982", res.Subtitle)
	require.Equal(t, domain.ApplyStateCompleted, res.State)
	require.False(t, res.DryRun)
	require.Equal(t, "/downloads/movie-pending", res.SourcePath)
	require.Equal(t, "/downloads/movie-pending", res.TargetPath)
	require.Equal(t, "movie-pending", res.FromCategory)
	require.Equal(t, "movie-enriched", res.TargetCategory)
	require.Equal(t, []domain.ApplyOperation{
		{Kind: domain.ApplyOperationRename, SourcePath: "Movie/Main.mkv", TargetPath: "Movie/Blade Runner (1982).mkv"},
		{Kind: domain.ApplyOperationRename, SourcePath: "Movie/AlreadyGood.mkv", TargetPath: "Movie/AlreadyGood.mkv"},
		{Kind: domain.ApplyOperationCategory, SourcePath: "movie-pending", TargetPath: "movie-enriched"},
	}, res.Operations)

	// GetCategorySavePath must run before the first RenameFile; unchanged and skipped files are not renamed.
	require.Equal(t, []string{
		"get_category_save_path",
		"rename:Movie/Main.mkv",
		"set_category:movie-enriched",
	}, tc.callOrder)
	require.Equal(t, []renameCall{
		{hash: hash, oldPath: "Movie/Main.mkv", newPath: "Movie/Blade Runner (1982).mkv"},
	}, tc.renames)
	require.Equal(t, []setCategoryCall{
		{hash: hash, category: "movie-enriched"},
	}, tc.categories)

	require.Len(t, hs.savedKinos, 1)
	saved := hs.savedKinos[0]
	require.NotEmpty(t, saved.ID)
	require.Equal(t, saved.ID, res.HistoryID)
	require.Equal(t, hash, saved.TorrentHash)
	require.Equal(t, "Blade Runner", saved.Title)
	require.Equal(t, "1982", saved.Year)
	require.Equal(t, "Blade Runner", saved.DetectedBase)
	require.Equal(t, []string{"1982", "1080p"}, saved.DetectedParts)
	require.Equal(t, `(?P<title>.+)\.(?P<year>\d{4})`, saved.CustomPattern)
	require.Equal(t, "manual", saved.Mode)
	require.True(t, saved.Applied)
	require.Equal(t, "/downloads/movie-pending", saved.SavePath)
	require.Equal(t, string(wantPlanBytes), saved.PlanJSON)
	require.Equal(t, wantDigest, saved.PlanDigest)

	require.Len(t, hs.savedKinoFacts, 1)
	fact := hs.savedKinoFacts[0]
	require.Equal(t, domain.HistoryReportVersion, fact.ReportVersion)
	require.False(t, fact.Revision.Empty())
	require.False(t, fact.CompletedAt.IsZero())
	require.Equal(t, "movie-enriched", fact.Category)
	require.Equal(t, "/downloads/movie-pending", fact.SourcePath)
	require.Equal(t, "/downloads/movie-pending", fact.TargetPath)
	require.Equal(t, "Blade Runner", fact.Summary.Title)
	require.Equal(t, "1982", fact.Summary.Subtitle)
	require.Equal(t, "movie-enriched", fact.Summary.Category)
	require.Equal(t, "/downloads/movie-pending", fact.Summary.BasePath)
	require.Equal(t, []domain.HistoryRename{
		{SourceName: "Movie/Main.mkv", TargetName: "Movie/Blade Runner (1982).mkv"},
		{SourceName: "Movie/AlreadyGood.mkv", TargetName: "Movie/AlreadyGood.mkv"},
	}, fact.Renames)
	require.Len(t, fact.Steps, 2)
	require.Empty(t, fact.Files)

	require.Contains(t, logBuf.String(), `"msg":"apply processing completed"`)
}

func TestApplySeries_SyncSuccessAndAutoTMM(t *testing.T) {
	ctx := context.Background()
	const hash = "h-series-sync"
	snap := domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
		{Path: "Show/01.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/02.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/Show - S01E03.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/Extras/NCOP.mkv", Size: 300, Kind: "skip"},
	}, "v1", "cfg1")

	plan := domain.SeriesRenamePlan{
		TorrentHash:    hash,
		Title:          "Andor",
		Season:         "1",
		SeasonCode:     "S01",
		Mode:           domain.ModeAuto,
		MatchedPattern: `S(?P<s>\d+)E(?P<e>\d+)`,
		DetectedParts:  []string{"E01", "E02", "E03"},
		Snapshot:       snap,
		Changes: []domain.SeriesRenameChange{
			{EpisodeNumber: 1, SourcePath: "Show/01.mkv", TargetPath: "Show/Andor - S01E01.mkv", TargetName: "Andor - S01E01.mkv"},
			{EpisodeNumber: 2, SourcePath: "Show/02.mkv", TargetPath: "Show/Andor - S01E02.mkv", TargetName: "Andor - S01E02.mkv"},
			{EpisodeNumber: 3, SourcePath: "Show/Show - S01E03.mkv", TargetPath: "Show/Show - S01E03.mkv", TargetName: "Show - S01E03.mkv"},
		},
		SkippedFiles: []string{"Show/Extras/NCOP.mkv"},
	}
	wantPlanBytes, err := json.Marshal(plan)
	require.NoError(t, err)
	wantDigest := domain.ComputePlanDigest(wantPlanBytes)

	tc := &fakeTorrentClient{
		downloads: []applyprocessing.TorrentDownload{
			{Hash: hash, Name: "Andor.S01", Category: "series-pending", SavePath: "/dl/series-pending", State: "uploading", AutoTMM: true},
			{Hash: hash, Name: "Andor.S01", Category: "series-enriched", SavePath: "/dl/series-pending", State: "moving", AutoTMM: true},
			{Hash: hash, Name: "Andor.S01", Category: "series-enriched", SavePath: "/dl/series-enriched", State: "uploading", AutoTMM: true},
		},
		files: []applyprocessing.TorrentFile{
			{Name: "Show/01.mkv", Size: 1000},
			{Name: "Show/02.mkv", Size: 1000},
			{Name: "Show/Show - S01E03.mkv", Size: 1000},
			{Name: "Show/Extras/NCOP.mkv", Size: 300},
		},
		categorySavePaths: map[string]string{
			"series-enriched": "/dl/series-enriched",
		},
	}
	hs := &fakeHistoryStore{}
	svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
		SeriesPendingCategory:  "series-pending",
		SeriesEnrichedCategory: "series-enriched",
		MoveWaitTimeout:        200 * time.Millisecond,
		MovePollInterval:       2 * time.Millisecond,
	}, nil)

	res, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
	require.NoError(t, err)
	require.Equal(t, domain.CategorySerial, res.ContentType)
	require.Equal(t, "Andor", res.Title)
	require.Equal(t, "S01", res.Subtitle)
	require.Equal(t, domain.ApplyStateCompleted, res.State)
	require.Equal(t, "/dl/series-pending", res.SourcePath)
	require.Equal(t, "/dl/series-enriched", res.TargetPath)
	require.Equal(t, []domain.ApplyOperation{
		{Kind: domain.ApplyOperationRename, EpisodeCode: "E01", SourcePath: "Show/01.mkv", TargetPath: "Show/Andor - S01E01.mkv"},
		{Kind: domain.ApplyOperationRename, EpisodeCode: "E02", SourcePath: "Show/02.mkv", TargetPath: "Show/Andor - S01E02.mkv"},
		{Kind: domain.ApplyOperationRename, EpisodeCode: "E03", SourcePath: "Show/Show - S01E03.mkv", TargetPath: "Show/Show - S01E03.mkv"},
		{Kind: domain.ApplyOperationCategory, SourcePath: "series-pending", TargetPath: "series-enriched"},
	}, res.Operations)

	require.Equal(t, 2, tc.renameCalls)
	require.Equal(t, 1, tc.setCategoryCalls)
	require.Equal(t, 3, tc.getDownloadCalls)

	require.Len(t, hs.savedSerials, 1)
	saved := hs.savedSerials[0]
	require.NotEmpty(t, saved.ID)
	require.Equal(t, saved.ID, res.HistoryID)
	require.Equal(t, hash, saved.TorrentHash)
	require.Equal(t, "Andor", saved.Title)
	require.Equal(t, "Andor", saved.DetectedBase)
	require.Equal(t, []string{"E01", "E02", "E03"}, saved.DetectedParts)
	require.Equal(t, `S(?P<s>\d+)E(?P<e>\d+)`, saved.CustomPattern)
	require.Equal(t, "auto", saved.Mode)
	require.True(t, saved.Applied)
	require.Equal(t, "/dl/series-enriched", saved.SavePath)
	require.Equal(t, string(wantPlanBytes), saved.PlanJSON)
	require.Equal(t, wantDigest, saved.PlanDigest)

	require.Len(t, hs.savedSerialFacts, 1)
	fact := hs.savedSerialFacts[0]
	require.Equal(t, domain.HistoryReportVersion, fact.ReportVersion)
	require.False(t, fact.Revision.Empty())
	require.False(t, fact.CompletedAt.IsZero())
	require.Equal(t, "series-enriched", fact.Category)
	require.Equal(t, "/dl/series-pending", fact.SourcePath)
	require.Equal(t, "/dl/series-enriched", fact.TargetPath)
	require.Equal(t, "Andor", fact.Summary.Title)
	require.Equal(t, "S01", fact.Summary.Subtitle)
	require.Equal(t, "series-enriched", fact.Summary.Category)
	require.Equal(t, "/dl/series-enriched", fact.Summary.BasePath)
	require.Equal(t, 3, fact.Summary.EpisodeCount)
	require.Equal(t, "Andor - S01E01.mkv", fact.Summary.FirstTargetName)
	require.Equal(t, "Show - S01E03.mkv", fact.Summary.LastTargetName)
	require.Len(t, fact.Renames, 3)
	require.Len(t, fact.Steps, 3)
	require.Empty(t, fact.Files)
}

func TestApplyMovieAndSeries_DryRun(t *testing.T) {
	ctx := context.Background()

	t.Run("movie dry run builds exact operations and writes blueprint json without mutations", func(t *testing.T) {
		const hash = "h-movie-dry"
		plan := domain.MovieRenamePlan{
			TorrentHash:    hash,
			MainSourceFile: "Movie/Film.mkv",
			TargetName:     "Film (2020).mkv",
			Title:          "Film",
			Year:           "2020",
			Snapshot:       domain.InputSnapshot{}, // DryRun must not block on missing/mismatched snapshot
			Changes: []domain.MovieRenameChange{
				{SourcePath: "Movie/Film.mkv", TargetPath: "Movie/Film (2020).mkv"},
				{SourcePath: "Movie/Same.mkv", TargetPath: "Movie/Same.mkv"},
			},
			SkippedFiles: []string{"Movie/Sample.mkv"},
		}
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{
				Hash:     hash,
				Category: "movie-pending",
				SavePath: "/dl/pending",
				AutoTMM:  true,
			},
			files: []applyprocessing.TorrentFile{{Name: "changed.mkv", Size: 42}},
			categorySavePaths: map[string]string{
				"movie-enriched": "/dl/enriched",
			},
		}
		hs := &fakeHistoryStore{}
		var logBuf lockedLogBuffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-enriched",
		}, logger)

		res, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateDryRun, res.State)
		require.True(t, res.DryRun)
		require.Equal(t, "/dl/pending", res.SourcePath)
		require.Equal(t, "/dl/enriched", res.TargetPath)
		require.Equal(t, "movie-pending", res.FromCategory)
		require.Equal(t, "movie-enriched", res.TargetCategory)
		require.Equal(t, []domain.ApplyOperation{
			{Kind: domain.ApplyOperationRename, SourcePath: "Movie/Film.mkv", TargetPath: "Movie/Film (2020).mkv"},
			{Kind: domain.ApplyOperationRename, SourcePath: "Movie/Same.mkv", TargetPath: "Movie/Same.mkv"},
			{Kind: domain.ApplyOperationCategory, SourcePath: "movie-pending", TargetPath: "movie-enriched"},
		}, res.Operations)

		require.Zero(t, tc.getFilesCalls)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)

		logOutput := logBuf.String()
		require.Contains(t, logOutput, `"msg":"apply processing blueprint"`)
		require.Contains(t, logOutput, `"content_type":"kino"`)
		require.Contains(t, logOutput, `"hash":"h-movie-dry"`)
		require.Contains(t, logOutput, `"dry_run":true`)
		require.Contains(t, logOutput, `"operations_count":3`)
		require.Contains(t, logOutput, `"blueprint_json"`)
	})

	t.Run("series dry run degrades gracefully when download lookup fails and writes blueprint json", func(t *testing.T) {
		const hash = "h-series-dry"
		plan := domain.SeriesRenamePlan{
			TorrentHash: hash,
			Title:       "Dark",
			SeasonCode:  "S01",
			Changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Dark/01.mkv", TargetPath: "Dark/Dark - S01E01.mkv", TargetName: "Dark - S01E01.mkv"},
			},
		}
		tc := &fakeTorrentClient{downloadErr: domain.ErrApplyQBittorrentUnavailable}
		hs := &fakeHistoryStore{}
		var logBuf lockedLogBuffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-enriched",
		}, logger)

		res, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateDryRun, res.State)
		require.True(t, res.DryRun)
		require.Equal(t, "series-pending", res.FromCategory)
		require.Equal(t, "series-enriched", res.TargetCategory)
		require.Equal(t, []domain.ApplyOperation{
			{Kind: domain.ApplyOperationRename, EpisodeCode: "E01", SourcePath: "Dark/01.mkv", TargetPath: "Dark/Dark - S01E01.mkv"},
			{Kind: domain.ApplyOperationCategory, SourcePath: "series-pending", TargetPath: "series-enriched"},
		}, res.Operations)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveSerialCalls)
		require.Contains(t, logBuf.String(), `"msg":"apply processing blueprint"`)
		require.Contains(t, logBuf.String(), `"content_type":"serial"`)
	})
}

func TestApplySync_PartialFailuresAndHistorySaveError(t *testing.T) {
	ctx := context.Background()

	t.Run("stops before any rename if GetCategorySavePath fails", func(t *testing.T) {
		const hash = "h-catpath-err"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, SavePath: "/dl"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			categorySavePathErr: errors.New("qbit timeout"),
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movie-enriched"}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
		var partial *domain.ApplyPartialError
		require.False(t, errors.As(err, &partial))
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("reports executed and remaining steps when second rename fails", func(t *testing.T) {
		const hash = "h-rename-fail"
		snap := domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
			{Path: "S/01.mkv", Size: 100},
			{Path: "S/02.mkv", Size: 100},
			{Path: "S/03.mkv", Size: 100},
		}, "v1", "cfg1")
		plan := domain.SeriesRenamePlan{
			TorrentHash: hash,
			Title:       "Show",
			SeasonCode:  "S01",
			Snapshot:    snap,
			Changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "S/01.mkv", TargetPath: "S/Show - S01E01.mkv"},
				{EpisodeNumber: 2, SourcePath: "S/02.mkv", TargetPath: "S/Show - S01E02.mkv"},
				{EpisodeNumber: 3, SourcePath: "S/03.mkv", TargetPath: "S/Show - S01E03.mkv"},
			},
		}

		renameBoom := errors.New("file locked")
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "series-pending", SavePath: "/dl/pending"},
			files: []applyprocessing.TorrentFile{
				{Name: "S/01.mkv", Size: 100},
				{Name: "S/02.mkv", Size: 100},
				{Name: "S/03.mkv", Size: 100},
			},
			renameErrAtCall: 2,
			renameErr:       renameBoom,
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{SeriesEnrichedCategory: "series-enriched"}, nil)

		_, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, renameBoom)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.False(t, partial.ExternalSucceeded)
		require.Equal(t, domain.ApplyStageRename, partial.FailedStage)
		require.Equal(t, domain.CategorySerial, partial.ContentType)
		require.Len(t, partial.ExecutedSteps, 1)
		require.Equal(t, domain.ApplyStepKindRename, partial.ExecutedSteps[0].Kind)
		require.Equal(t, "S/01.mkv", partial.ExecutedSteps[0].SourcePath)
		require.Len(t, partial.RemainingSteps, 3)
		require.Equal(t, "S/02.mkv", partial.RemainingSteps[0].SourcePath)
		require.Equal(t, "S/03.mkv", partial.RemainingSteps[1].SourcePath)
		require.Equal(t, domain.ApplyStepKindCategory, partial.RemainingSteps[2].Kind)

		require.Equal(t, 2, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveSerialCalls)
	})

	t.Run("reports partial failure on SetCategory without saving history", func(t *testing.T) {
		const hash = "h-setcat-fail"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl/pending"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			setCategoryErr: domain.ErrApplyQBittorrentUnavailable,
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movie-enriched"}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.False(t, partial.ExternalSucceeded)
		require.Equal(t, domain.ApplyStageSetCategory, partial.FailedStage)
		require.Len(t, partial.ExecutedSteps, 1)
		require.Equal(t, domain.ApplyStepKindRename, partial.ExecutedSteps[0].Kind)
		require.Len(t, partial.RemainingSteps, 1)
		require.Equal(t, domain.ApplyStepKindCategory, partial.RemainingSteps[0].Kind)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("reports partial failure on AutoTMM move timeout without saving history", func(t *testing.T) {
		const hash = "h-move-timeout"
		snap := newTestSnapshot(hash)
		plan := newTestSeriesPlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			downloads: []applyprocessing.TorrentDownload{
				{Hash: hash, Category: "series-pending", SavePath: "/dl/pending", State: "uploading", AutoTMM: true},
				{Hash: hash, Category: "series-enriched", SavePath: "/dl/pending", State: "moving", AutoTMM: true},
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			categorySavePaths: map[string]string{
				"series-enriched": "/dl/enriched",
			},
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesEnrichedCategory: "series-enriched",
			MoveWaitTimeout:        25 * time.Millisecond,
			MovePollInterval:       5 * time.Millisecond,
		}, nil)

		_, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.False(t, partial.ExternalSucceeded)
		require.Equal(t, domain.ApplyStageWaitMove, partial.FailedStage)
		require.Len(t, partial.ExecutedSteps, 2)
		require.Equal(t, domain.ApplyStepKindRename, partial.ExecutedSteps[0].Kind)
		require.Equal(t, domain.ApplyStepKindCategory, partial.ExecutedSteps[1].Kind)
		require.Zero(t, hs.saveSerialCalls)
	})

	t.Run("distinguishes history save failure after external changes succeeded", func(t *testing.T) {
		const hash = "h-hist-fail"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		dbErr := errors.New("sqlite disk full")
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl/pending"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{saveKinoErr: dbErr}
		var logBuf lockedLogBuffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{MovieEnrichedCategory: "movie-enriched"}, logger)

		res, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyHistorySaveFailed)
		require.ErrorIs(t, err, dbErr)
		require.NotErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.Empty(t, res.State)
		require.Empty(t, res.HistoryID)
		require.Empty(t, hs.savedKinos)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.True(t, partial.ExternalSucceeded)
		require.Equal(t, domain.ApplyStageSaveHistory, partial.FailedStage)
		require.Len(t, partial.ExecutedSteps, 2)
		require.Equal(t, domain.ApplyStepKindRename, partial.ExecutedSteps[0].Kind)
		require.Equal(t, domain.ApplyStepKindCategory, partial.ExecutedSteps[1].Kind)
		require.Empty(t, partial.RemainingSteps)
		require.Contains(t, logBuf.String(), `"msg":"apply processing failed"`)
	})
}

func TestApplySync_ValidatesChangesAgainstSnapshotAndCollisions(t *testing.T) {
	ctx := context.Background()
	const hash = "h-series-validate"
	snap := domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
		{Path: "Show/ep01.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/ep02.mkv", Size: 1000, Kind: "main"},
		{Path: "Show/Show - S01E01.mkv", Size: 500, Kind: "unrecognized"},
	}, "v1", "cfg1")

	cases := []struct {
		name    string
		changes []domain.SeriesRenameChange
	}{
		{
			name: "source not in snapshot",
			changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/tampered.mkv", TargetPath: "Show/Show - S01E03.mkv"},
			},
		},
		{
			name: "target path traversal",
			changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/ep01.mkv", TargetPath: "../escape.mkv"},
			},
		},
		{
			name: "duplicate target path",
			changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/ep01.mkv", TargetPath: "Show/Show - S01E09.mkv"},
				{EpisodeNumber: 2, SourcePath: "Show/ep02.mkv", TargetPath: "Show/Show - S01E09.mkv"},
			},
		},
		{
			name: "collision with unrecognized file in snapshot",
			changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/ep01.mkv", TargetPath: "Show/Show - S01E01.mkv"},
			},
		},
		{
			name: "overlapping rename chain",
			changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/ep01.mkv", TargetPath: "Show/ep02.mkv"},
				{EpisodeNumber: 2, SourcePath: "Show/ep02.mkv", TargetPath: "Show/Show - S01E02.mkv"},
			},
		},
	}

	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			tc := &fakeTorrentClient{
				download: applyprocessing.TorrentDownload{Hash: hash, Category: "series-pending", SavePath: "/dl"},
				files: []applyprocessing.TorrentFile{
					{Name: "Show/ep01.mkv", Size: 1000},
					{Name: "Show/ep02.mkv", Size: 1000},
					{Name: "Show/Show - S01E01.mkv", Size: 500},
				},
			}
			hs := &fakeHistoryStore{}
			svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
				SeriesPendingCategory:  "series-pending",
				SeriesEnrichedCategory: "series-ready",
			}, nil)

			plan := domain.SeriesRenamePlan{
				TorrentHash: hash,
				Title:       "Show",
				Season:      "1",
				SeasonCode:  "S01",
				Mode:        domain.ModeAuto,
				Snapshot:    snap,
				Changes:     tcCase.changes,
			}

			_, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan})
			require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)
			require.Zero(t, tc.renameCalls, "must stop before first RenameFile")
			require.Zero(t, tc.setCategoryCalls)
			require.Zero(t, hs.saveSerialCalls)
		})
	}

	t.Run("ApplyMovie rejects source not in snapshot and target traversal", func(t *testing.T) {
		movieSnap := newTestSnapshot("h-movie-validate")
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: "h-movie-validate", Category: "movie-pending", SavePath: "/dl"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)

		badSrc := domain.MovieRenamePlan{
			TorrentHash: "h-movie-validate",
			Title:       "Movie",
			Snapshot:    movieSnap,
			Changes:     []domain.MovieRenameChange{{SourcePath: "Show/other.mkv", TargetPath: "Show/Movie.mkv"}},
		}
		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: badSrc})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		badDst := domain.MovieRenamePlan{
			TorrentHash: "h-movie-validate",
			Title:       "Movie",
			Snapshot:    movieSnap,
			Changes:     []domain.MovieRenameChange{{SourcePath: "Show/Ep01.mkv", TargetPath: "../escape.mkv"}},
		}
		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: badDst})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)

		// DryRun также обязан отклонять некорректный TargetPath.
		_, err = svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: badDst, DryRun: true})
		require.ErrorIs(t, err, domain.ErrApplyInvalidPlan)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, hs.saveKinoCalls)
	})
}

func TestApplySync_PreservesQBRejectedAndTimeoutErrors(t *testing.T) {
	ctx := context.Background()
	const hash = "h-err-classify"
	snap := newTestSnapshot(hash)
	plan := newTestMoviePlan(&snap)
	plan.TorrentHash = hash

	for _, tcCase := range []struct {
		name string
		err  error
	}{
		{name: "rejected", err: domain.ErrApplyQBittorrentRejected},
		{name: "timeout", err: domain.ErrApplyQBittorrentTimeout},
	} {
		t.Run(tcCase.name, func(t *testing.T) {
			tc := &fakeTorrentClient{
				download: applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl"},
				files: []applyprocessing.TorrentFile{
					{Name: "Show/Ep01.mkv", Size: 1000},
					{Name: "Show/Subs/Ep01.ass", Size: 250},
				},
				renameErr: tcCase.err,
			}
			hs := &fakeHistoryStore{}
			svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
				MoviePendingCategory:  "movie-pending",
				MovieEnrichedCategory: "movie-ready",
			}, nil)

			_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
			require.ErrorIs(t, err, tcCase.err)
			require.NotErrorIs(t, err, domain.ErrApplyQBittorrentUnavailable)
			require.Zero(t, hs.saveKinoCalls)
		})
	}
}

func TestApplySeries_EpisodeZeroGetsE00Code(t *testing.T) {
	ctx := context.Background()
	const hash = "h-series-e00"
	snap := domain.BuildInputSnapshot(hash, []domain.InputSnapshotFile{
		{Path: "Show/00.mkv", Size: 1000, Kind: "main"},
	}, "v1", "cfg1")
	plan := domain.SeriesRenamePlan{
		TorrentHash: hash,
		Title:       "Show",
		Season:      "1",
		SeasonCode:  "S01",
		Mode:        domain.ModeAuto,
		Snapshot:    snap,
		Changes: []domain.SeriesRenameChange{
			{EpisodeNumber: 0, SourcePath: "Show/00.mkv", TargetPath: "Show/Show - S01E00.mkv", TargetName: "Show - S01E00.mkv"},
		},
	}
	tc := &fakeTorrentClient{
		download: applyprocessing.TorrentDownload{Hash: hash, Category: "series-pending", SavePath: "/dl"},
		files:    []applyprocessing.TorrentFile{{Name: "Show/00.mkv", Size: 1000}},
	}
	svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, nil, applyprocessing.Options{
		SeriesPendingCategory:  "series-pending",
		SeriesEnrichedCategory: "series-ready",
	}, nil)

	res, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{Plan: plan, DryRun: true})
	require.NoError(t, err)
	require.NotEmpty(t, res.Operations)
	require.Equal(t, "E00", res.Operations[0].EpisodeCode)
}

func TestApplySync_T6CategoryMismatchDryRunWarningsAndWaitMove(t *testing.T) {
	ctx := context.Background()

	t.Run("R2 rejects download outside pendingCategory before mutations", func(t *testing.T) {
		const hash = "h-cat-mismatch"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "other-category", SavePath: "/dl"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyCategoryMismatch)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveKinoCalls)
	})

	t.Run("B3 DryRun adds warning when GetDownload or GetCategorySavePath fails", func(t *testing.T) {
		const hash = "h-dry-warn"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tcDL := &fakeTorrentClient{downloadErr: domain.ErrApplyQBittorrentUnavailable}
		svcDL := applyprocessing.NewService(tcDL, &fakeHistoryStore{}, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)
		resDL, err := svcDL.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateDryRun, resDL.State)
		require.NotEmpty(t, resDL.Warnings)

		tcCat := &fakeTorrentClient{
			download:            applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl", AutoTMM: true},
			categorySavePathErr: domain.ErrApplyTargetCategoryNotSet,
		}
		svcCat := applyprocessing.NewService(tcCat, &fakeHistoryStore{}, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)
		resCat, err := svcCat.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateDryRun, resCat.State)
		require.NotEmpty(t, resCat.Warnings)

		tcCatNoAuto := &fakeTorrentClient{
			download:            applyprocessing.TorrentDownload{Hash: hash, Category: "movie-pending", SavePath: "/dl", AutoTMM: false},
			categorySavePathErr: domain.ErrApplyTargetCategoryNotSet,
		}
		svcCatNoAuto := applyprocessing.NewService(tcCatNoAuto, &fakeHistoryStore{}, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)
		resCatNoAuto, err := svcCatNoAuto.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, DryRun: true})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateDryRun, resCatNoAuto.State)
		require.Equal(t, "/dl", resCatNoAuto.TargetPath)
		require.NotEmpty(t, resCatNoAuto.Warnings)
	})

	t.Run("D5 waitForTorrentMove accepts symlink target path", func(t *testing.T) {
		const hash = "h-wait-symlink"
		root := t.TempDir()
		pendingDir := filepath.Join(root, "pending")
		realReadyDir := filepath.Join(root, "ready-real")
		linkReadyDir := filepath.Join(root, "ready-link")
		require.NoError(t, os.MkdirAll(pendingDir, 0o750))
		require.NoError(t, os.MkdirAll(realReadyDir, 0o750))
		require.NoError(t, os.Symlink(realReadyDir, linkReadyDir))

		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			downloads: []applyprocessing.TorrentDownload{
				{
					Hash:     hash,
					Category: "movie-pending",
					SavePath: pendingDir,
					State:    "stalledUP",
					AutoTMM:  true,
				},
				{
					Hash:     hash,
					Category: "movie-ready",
					SavePath: realReadyDir,
					State:    "stalledUP",
					AutoTMM:  true,
				},
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			categorySavePaths: map[string]string{"movie-ready": linkReadyDir},
		}
		hs := &fakeHistoryStore{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
			MoveWaitTimeout:       200 * time.Millisecond,
			MovePollInterval:      5 * time.Millisecond,
		}, nil)

		res, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateCompleted, res.State)
		require.Equal(t, realReadyDir, res.TargetPath)
		require.Equal(t, 1, hs.saveKinoCalls)
	})

	t.Run("D5 waitForTorrentMove populates RemainingSteps with history step on timeout", func(t *testing.T) {
		const hash = "h-wait-rem"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{
				Hash:     hash,
				Category: "movie-pending",
				SavePath: "/dl/pending",
				State:    "moving",
				AutoTMM:  true,
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			categorySavePaths: map[string]string{"movie-ready": "/dl/ready"},
		}
		svc := applyprocessing.NewService(tc, &fakeHistoryStore{}, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
			MoveWaitTimeout:       20 * time.Millisecond,
			MovePollInterval:      5 * time.Millisecond,
		}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.ApplyStageWaitMove, partial.FailedStage)
		require.Len(t, partial.RemainingSteps, 1)
		require.Equal(t, domain.ApplyStepKindHistory, partial.RemainingSteps[0].Kind)
	})
}

type fakeScopeCleaner struct {
	scopes []domain.HistoryScope
	err    error
}

func (c *fakeScopeCleaner) Cleanup(_ context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	if scope != nil {
		c.scopes = append(c.scopes, *scope)
	}
	return nil, c.err
}

type recordingGuard struct {
	locks []string
}

func (g *recordingGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.locks = append(g.locks, hash)
	return func() {}, nil
}

func TestApplyRedownloadInPlaceAndReplacement(t *testing.T) {
	ctx := t.Context()

	t.Run("in-place target category skips SetCategory, replaces serial hash and cleans superseded scopes", func(t *testing.T) {
		const (
			newHash = "z-new-hash"
			oldHash = "a-old-hash"
		)
		snap := newTestSnapshot(newHash)
		plan := domain.SeriesRenamePlan{
			TorrentHash: newHash,
			Title:       "Severance",
			SeasonCode:  "S01",
			Mode:        domain.ModeAuto,
			Snapshot:    snap,
			Changes: []domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show/Ep01.mkv", TargetPath: "Show/Severance - S01E01.mkv"},
			},
		}
		target := &domain.HistoryReplaceTarget{
			Key:              domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-existing"},
			OldHash:          oldHash,
			ExpectedRevision: "rev-1",
		}
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{
				Hash:     newHash,
				Category: "series-ready",
				SavePath: "/media/series",
				State:    "stoppedUP",
				AutoTMM:  true,
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{
			supersededScopes: []domain.HistoryScope{{Root: "/media/series", PrivateDirs: []string{"/media/series/OldShow"}}},
		}
		guard := &recordingGuard{}
		cleaner := &fakeScopeCleaner{}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-ready",
		}, nil)
		svc.SetMutationGuard(guard)
		svc.SetScopeCleaner(cleaner)

		res, err := svc.ApplySeries(ctx, &domain.SeriesApplyRequest{
			Plan:           plan,
			ReplaceHistory: target,
		})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateCompleted, res.State)
		require.Equal(t, "s-existing", res.HistoryID)
		require.Equal(t, []string{oldHash, newHash}, guard.locks)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, tc.getCatPathCalls)
		require.Equal(t, 0, hs.saveSerialCalls)
		require.Equal(t, 1, hs.replaceSerialCalls)
		require.Equal(t, target, hs.lastReplaceTarget)
		require.Len(t, cleaner.scopes, 1)
		require.Empty(t, res.Warnings)
		for _, op := range res.Operations {
			require.NotEqual(t, domain.ApplyOperationCategory, op.Kind)
		}
		// Persisted plan_json clears transient replace_history.
		require.NotContains(t, hs.savedSerials[0].PlanJSON, "replace_history")
	})

	t.Run("rejects completed hash in target category", func(t *testing.T) {
		const hash = "done-hash"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash

		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{
				Hash:     hash,
				Category: "movie-ready",
				SavePath: "/media/movies",
				State:    "stoppedUP",
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{completedHashes: map[string]bool{hash: true}}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)

		_, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyCategoryMismatch)
	})

	t.Run("scope cleaner error emits non-fatal warning on kino hash replacement", func(t *testing.T) {
		const hash = "new-k"
		snap := newTestSnapshot(hash)
		plan := newTestMoviePlan(&snap)
		plan.TorrentHash = hash
		target := &domain.HistoryReplaceTarget{
			Key:              domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-existing"},
			OldHash:          "old-k",
			ExpectedRevision: "rev-k",
		}
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{
				Hash:     hash,
				Category: "movie-ready",
				SavePath: "/media/movies",
				State:    "stoppedUP",
			},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
		}
		hs := &fakeHistoryStore{
			supersededScopes: []domain.HistoryScope{{Root: "/media/movies"}},
		}
		cleaner := &fakeScopeCleaner{err: errors.New("permission denied")}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			MoviePendingCategory:  "movie-pending",
			MovieEnrichedCategory: "movie-ready",
		}, nil)
		svc.SetScopeCleaner(cleaner)

		res, err := svc.ApplyMovie(ctx, &domain.MovieApplyRequest{Plan: plan, ReplaceHistory: target})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateCompleted, res.State)
		require.Equal(t, 1, hs.replaceKinoCalls)
		require.Len(t, res.Warnings, 1)
		require.Contains(t, res.Warnings[0], "permission denied")
	})

	t.Run("ApplyAnime forwards ReplaceHistory to anime processor", func(t *testing.T) {
		const hash = "new-a"
		snap := newTestSnapshot(hash)
		target := &domain.HistoryReplaceTarget{
			Key:              domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-existing"},
			OldHash:          "old-a",
			ExpectedRevision: "rev-a",
		}
		anime := &fakeAnimeProcessor{}
		svc := applyprocessing.NewService(&fakeTorrentClient{}, &fakeHistoryStore{}, anime, applyprocessing.Options{}, nil)

		_, err := svc.ApplyAnime(ctx, &domain.AnimeApplyRequest{
			Plan: domain.AnimeEnrichmentPlan{
				TorrentHash:      hash,
				SelectedStrategy: domain.StrategyFlatRename,
				Snapshot:         snap,
			},
			DryRun:         true,
			ReplaceHistory: target,
		})
		require.NoError(t, err)
		require.Equal(t, 1, anime.processCalls)
		require.Equal(t, target, anime.lastProcess.ReplaceHistory)
		require.Equal(t, target, anime.lastProcess.Plan.ReplaceHistory)
	})
}

type hookTorrentClient struct {
	*fakeTorrentClient
	onRename func(ctx context.Context, call int) error
}

func (h *hookTorrentClient) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if h.onRename != nil {
		if err := h.onRename(ctx, h.renameCalls+1); err != nil {
			h.renameCalls++
			return err
		}
	}
	return h.fakeTorrentClient.RenameFile(ctx, hash, oldPath, newPath)
}

func TestService_ApplySyncDetachedFromRequestContext(t *testing.T) {
	const hash = "h-detach"

	newFixture := func() (domain.SeriesRenamePlan, *fakeTorrentClient, *fakeHistoryStore) {
		snap := newTestSnapshot(hash)
		plan := newTestSeriesPlan(&snap)
		plan.TorrentHash = hash
		plan.Changes = append(plan.Changes, domain.SeriesRenameChange{
			EpisodeNumber: 1,
			SourcePath:    "Show/Subs/Ep01.ass",
			TargetPath:    "Show/Season 01/Show - S01E01.ass",
			TargetName:    "Show - S01E01.ass",
		})
		tc := &fakeTorrentClient{
			download: applyprocessing.TorrentDownload{Hash: hash, Category: "series-pending", SavePath: "/dl/pending"},
			files: []applyprocessing.TorrentFile{
				{Name: "Show/Ep01.mkv", Size: 1000},
				{Name: "Show/Subs/Ep01.ass", Size: 250},
			},
			categorySavePaths: map[string]string{"series-enriched": "/dl/pending"},
		}
		return plan, tc, &fakeHistoryStore{}
	}

	t.Run("canceling request context mid-rename still finishes all steps and saves history", func(t *testing.T) {
		plan, baseTC, hs := newFixture()
		reqCtx, cancelReq := context.WithCancel(t.Context())
		defer cancelReq()

		tc := &hookTorrentClient{
			fakeTorrentClient: baseTC,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelReq()
				}
				return ctx.Err()
			},
		}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-enriched",
		}, nil)
		svc.SetLifecycleContext(t.Context())

		res, err := svc.ApplySeries(reqCtx, &domain.SeriesApplyRequest{Plan: plan})
		require.NoError(t, err)
		require.Equal(t, domain.ApplyStateCompleted, res.State)
		require.Len(t, baseTC.renames, 2)
		require.Len(t, baseTC.categories, 1)
		require.Equal(t, 1, hs.saveSerialCalls)
	})

	t.Run("canceled request context before mutation aborts with zero renames", func(t *testing.T) {
		plan, tc, hs := newFixture()
		reqCtx, cancelReq := context.WithCancel(t.Context())
		cancelReq()

		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-enriched",
		}, nil)

		_, err := svc.ApplySeries(reqCtx, &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, context.Canceled)
		require.Zero(t, tc.renameCalls)
		require.Zero(t, tc.setCategoryCalls)
		require.Zero(t, hs.saveSerialCalls)
	})

	t.Run("canceling lifecycle context stops remaining mutations", func(t *testing.T) {
		plan, baseTC, hs := newFixture()
		lifeCtx, cancelLife := context.WithCancel(t.Context())
		defer cancelLife()

		tc := &hookTorrentClient{
			fakeTorrentClient: baseTC,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelLife()
					return nil
				}
				return ctx.Err()
			},
		}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-enriched",
		}, nil)
		svc.SetLifecycleContext(lifeCtx)

		_, err := svc.ApplySeries(t.Context(), &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, context.Canceled)
		require.Len(t, baseTC.renames, 1)
		require.Zero(t, baseTC.setCategoryCalls)
		require.Zero(t, hs.saveSerialCalls)
	})

	t.Run("mutation timeout bounds blocking rename", func(t *testing.T) {
		plan, baseTC, hs := newFixture()
		tc := &hookTorrentClient{
			fakeTorrentClient: baseTC,
			onRename: func(ctx context.Context, _ int) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
		svc := applyprocessing.NewService(tc, hs, nil, applyprocessing.Options{
			SeriesPendingCategory:  "series-pending",
			SeriesEnrichedCategory: "series-enriched",
			MutationTimeout:        20 * time.Millisecond,
		}, nil)
		svc.SetLifecycleContext(t.Context())

		_, err := svc.ApplySeries(t.Context(), &domain.SeriesApplyRequest{Plan: plan})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Zero(t, hs.saveSerialCalls)
	})
}
