package redownload

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

const (
	testSeriesPending  = "sonarr"
	testSeriesEnriched = "series"
	testMoviePending   = "radarr"
	testMovieEnriched  = "movie"
	testAnimePending   = "ani-raw"
	testAnimeEnriched  = "ani-ready"
)

type fakeTorrentReader struct {
	mu          sync.Mutex
	downloads   []TorrentDownload
	filesByHash map[string][]domain.InputSnapshotFile
	filesCalls  map[string]int
	savePaths   map[string]string
	listErr     error
	filesErr    error
	catErr      error
}

func (f *fakeTorrentReader) GetAllDownloads(context.Context) ([]TorrentDownload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]TorrentDownload, len(f.downloads))
	copy(out, f.downloads)
	return out, nil
}

func (f *fakeTorrentReader) GetFiles(_ context.Context, hash string) ([]domain.InputSnapshotFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := strings.ToLower(strings.TrimSpace(hash))
	if f.filesCalls == nil {
		f.filesCalls = make(map[string]int)
	}
	f.filesCalls[norm]++
	if f.filesErr != nil {
		return nil, f.filesErr
	}
	src := f.filesByHash[norm]
	out := make([]domain.InputSnapshotFile, len(src))
	copy(out, src)
	return out, nil
}

func (f *fakeTorrentReader) getFilesCalls(hash string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.filesCalls[strings.ToLower(strings.TrimSpace(hash))]
}

func (f *fakeTorrentReader) totalFilesCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, n := range f.filesCalls {
		total += n
	}
	return total
}

func (f *fakeTorrentReader) GetCategorySavePath(_ context.Context, cat string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.catErr != nil {
		return "", f.catErr
	}
	return f.savePaths[cat], nil
}

type fakeHistoryStore struct {
	mu         sync.Mutex
	candidates map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate
	completed  map[string]struct{}
}

func (f *fakeHistoryStore) ListCompletedForRedownload(_ context.Context, contentType domain.DownloadCategory) ([]domain.RedownloadHistoryCandidate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	src := f.candidates[contentType]
	out := make([]domain.RedownloadHistoryCandidate, len(src))
	copy(out, src)
	return out, nil
}

func (f *fakeHistoryStore) ListCompletedHashes(context.Context) (map[string]struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]struct{}, len(f.completed))
	for h := range f.completed {
		out[h] = struct{}{}
	}
	return out, nil
}

func (f *fakeHistoryStore) IsCompletedHash(_ context.Context, hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.completed[strings.ToLower(strings.TrimSpace(hash))]
	return ok, nil
}

type fakePlanApplier struct {
	mu            sync.Mutex
	movieCalls    []*domain.MovieApplyRequest
	seriesCalls   []*domain.SeriesApplyRequest
	animeCalls    []*domain.AnimeApplyRequest
	applyErr      error
	failNextCount int
}

func (f *fakePlanApplier) ApplyMovie(_ context.Context, req *domain.MovieApplyRequest) (domain.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *req
	f.movieCalls = append(f.movieCalls, &cp)
	if err := f.nextErrLocked(); err != nil {
		return domain.ApplyResult{}, err
	}
	return domain.ApplyResult{
		ContentType: domain.CategoryKino,
		TorrentHash: req.Plan.TorrentHash,
		DryRun:      req.DryRun,
		HistoryID:   req.ReplaceHistory.Key.ID,
	}, nil
}

func (f *fakePlanApplier) ApplySeries(_ context.Context, req *domain.SeriesApplyRequest) (domain.ApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *req
	f.seriesCalls = append(f.seriesCalls, &cp)
	if err := f.nextErrLocked(); err != nil {
		return domain.ApplyResult{}, err
	}
	return domain.ApplyResult{
		ContentType: domain.CategorySerial,
		TorrentHash: req.Plan.TorrentHash,
		DryRun:      req.DryRun,
		HistoryID:   req.ReplaceHistory.Key.ID,
	}, nil
}

func (f *fakePlanApplier) ApplyAnime(_ context.Context, req *domain.AnimeApplyRequest) (domain.AnimeProcessResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *req
	f.animeCalls = append(f.animeCalls, &cp)
	if err := f.nextErrLocked(); err != nil {
		return domain.AnimeProcessResult{}, err
	}
	return domain.AnimeProcessResult{
		TorrentHash: req.Plan.TorrentHash,
		Strategy:    req.Strategy,
		DryRun:      req.DryRun,
		HistoryID:   req.ReplaceHistory.Key.ID,
	}, nil
}

func (f *fakePlanApplier) nextErrLocked() error {
	if f.failNextCount > 0 {
		f.failNextCount--
		return errors.New("injected apply failure")
	}
	return f.applyErr
}

func (f *fakePlanApplier) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.movieCalls) + len(f.seriesCalls) + len(f.animeCalls)
}

func testCategories() Categories {
	return Categories{
		SeriesPending:  testSeriesPending,
		SeriesEnriched: testSeriesEnriched,
		MoviePending:   testMoviePending,
		MovieEnriched:  testMovieEnriched,
		AnimePending:   testAnimePending,
		AnimeEnriched:  testAnimeEnriched,
	}
}

func newTestService(
	torrents TorrentReader,
	history HistoryStore,
	applier PlanApplier,
	strategy domain.RedownloadStrategy,
	scanMin int,
) *Service {
	return NewService(torrents, history, applier, nil, testParsers(), &Options{
		Strategy:        strategy,
		ScanIntervalMin: scanMin,
		Categories:      testCategories(),
		ParserVersion:   "p1",
		ConfigVersion:   "c1",
	}, nil)
}

func seriesCandidate(id, oldHash, title string) domain.RedownloadHistoryCandidate {
	files := []domain.InputSnapshotFile{
		{Path: title + "/Show.S01E01.mkv", Size: 1000},
		{Path: title + "/Show.S01E02.mkv", Size: 2000},
	}
	return domain.RedownloadHistoryCandidate{
		Key:         domain.HistoryKey{ContentType: domain.CategorySerial, ID: id},
		TorrentHash: oldHash,
		Revision:    "rev-1",
		Orphaned:    true,
		Title:       title,
		SavePath:    "/dl/series",
		Snapshot:    domain.BuildInputSnapshot(oldHash, files, "p1", "c1"),
		Fact:        domain.EnrichmentFact{Summary: domain.HistorySummaryData{Title: title, Subtitle: "S01"}},
	}
}

func TestServiceEvaluateSectionAndIsTargetRedownload(t *testing.T) {
	cand1 := seriesCandidate("s1", "old-1", "Severance")
	cand2 := seriesCandidate("s2", "old-2", "Andor")

	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "new-pending", Name: "Severance", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "stoppedUP", Progress: 1, AddedOn: 100},
			{Hash: "new-target-1", Name: "Andor", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stalledUP", Progress: 1, AddedOn: 200},
			{Hash: "done-kino", Name: "Movie", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stalledUP", Progress: 1, AddedOn: 300},
			{Hash: "manual-target", Name: "Manual", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stalledUP", Progress: 1, AddedOn: 250},
			{Hash: "incomplete-target", Name: "Downloading", Category: testSeriesEnriched, SavePath: "/dl/series", State: "downloading", Progress: 0.5, AddedOn: 400},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"new-pending":       {{Path: "Severance/Show.S01E01.mkv", Size: 1500}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
			"new-target-1":      {{Path: "Andor/Show.S01E01.mkv", Size: 1000}, {Path: "Andor/Show.S01E02.mkv", Size: 2000}, {Path: "Andor/Show.S01E03.mkv", Size: 3000}},
			"manual-target":     {{Path: "ManualShow/Ep01.mkv", Size: 9999}},
			"incomplete-target": {{Path: "Andor/Show.S01E01.mkv", Size: 1000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand1, cand2},
		},
		completed: map[string]struct{}{
			"done-kino": {},
		},
	}

	svc := newTestService(torrents, history, &fakePlanApplier{}, domain.RedownloadManual, 5)
	pendingArg := []TorrentDownload{
		{Hash: "new-pending", Name: "Severance", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "downloading", Progress: 0.2},
	}

	res, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, pendingArg)
	require.NoError(t, err)
	require.Contains(t, res.Badges, "new-pending")
	require.Equal(t, domain.RedownloadStatusReady, res.Badges["new-pending"].Status)
	require.Equal(t, "s1", res.Badges["new-pending"].HistoryKey.ID)

	require.Len(t, res.TargetItems, 1)
	require.Equal(t, "new-target-1", res.TargetItems[0].Hash)
	require.Equal(t, testSeriesEnriched, res.TargetItems[0].Category)
	require.Equal(t, "s2", res.TargetItems[0].Badge.HistoryKey.ID)

	isTarget, err := svc.IsTargetRedownload(t.Context(), domain.CategorySerial, "new-target-1")
	require.NoError(t, err)
	require.True(t, isTarget)

	for _, tc := range []string{"done-kino", "manual-target", "incomplete-target", "new-pending", "missing"} {
		ok, chkErr := svc.IsTargetRedownload(t.Context(), domain.CategorySerial, tc)
		require.NoError(t, chkErr, tc)
		require.False(t, ok, tc)
	}

	torrents.listErr = domain.ErrRedownloadQBUnavailable
	_, err = svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.ErrorIs(t, err, domain.ErrRedownloadQBUnavailable)
}

func TestServiceEvaluateSectionSortsTargetItemsDeterministically(t *testing.T) {
	candA := seriesCandidate("s1", "old-1", "Alpha")
	candB := seriesCandidate("s2", "old-2", "Beta")
	candC := seriesCandidate("s3", "old-3", "Gamma")

	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "h-b", Name: "Beta", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1, AddedOn: 10},
			{Hash: "h-a", Name: "Alpha", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1, AddedOn: 10},
			{Hash: "h-c", Name: "Gamma", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1, AddedOn: 20},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"h-a": {{Path: "Alpha/Show.S01E01.mkv", Size: 1001}, {Path: "Alpha/Show.S01E02.mkv", Size: 2000}},
			"h-b": {{Path: "Beta/Show.S01E01.mkv", Size: 1001}, {Path: "Beta/Show.S01E02.mkv", Size: 2000}},
			"h-c": {{Path: "Gamma/Show.S01E01.mkv", Size: 1001}, {Path: "Gamma/Show.S01E02.mkv", Size: 2000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {candA, candB, candC},
		},
		completed: map[string]struct{}{},
	}

	svc := newTestService(torrents, history, &fakePlanApplier{}, domain.RedownloadManual, 5)
	res, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Len(t, res.TargetItems, 3)
	require.Equal(t, "h-c", res.TargetItems[0].Hash)
	require.Equal(t, "h-a", res.TargetItems[1].Hash)
	require.Equal(t, "h-b", res.TargetItems[2].Hash)
}

func TestServiceInspectSafeguards(t *testing.T) {
	cand := seriesCandidate("s1", "old-1", "Severance")
	mediaDir := filepath.FromSlash("/media/ani-ready")
	animeCand := domain.RedownloadHistoryCandidate{
		Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"},
		TorrentHash: "old-a",
		Revision:    "rev-a",
		Title:       "Frieren",
		Season:      1,
		Strategy:    domain.StrategyRemux,
		VoiceGroups: []string{"StudioBand"},
		Snapshot: domain.BuildInputSnapshot("old-a", []domain.InputSnapshotFile{
			{Path: "Frieren/Frieren - 01.mkv", Size: 1000},
			{Path: "Frieren/RUS Sound/StudioBand/Frieren - 01.mka", Size: 100},
		}, "p1", "c1"),
	}

	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "old-1", Name: "Severance old", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1},
			{Hash: "new-live", Name: "Severance new", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "stoppedUP", Progress: 1},
			{Hash: "new-inc", Name: "Incomplete", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "checkingUP", Progress: 1},
			{Hash: "new-overlap", Name: "Frieren", Category: testAnimeEnriched, SavePath: mediaDir, State: "stoppedUP", Progress: 1},
			{Hash: "manual-t", Name: "Manual", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"new-live":    {{Path: "Severance/Show.S01E01.mkv", Size: 1111}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
			"new-overlap": {{Path: "Frieren/Frieren - 01.mkv", Size: 1100}, {Path: "Frieren/RUS Sound/StudioBand/Frieren - 01.mka", Size: 100}},
			"manual-t":    {{Path: "Manual/Ep01.mkv", Size: 10}},
		},
		savePaths: map[string]string{testAnimeEnriched: mediaDir},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand},
			domain.CategoryAnime:  {animeCand},
		},
		completed: map[string]struct{}{"done-h": {}},
	}

	for _, strategy := range []domain.RedownloadStrategy{domain.RedownloadManual, domain.RedownloadAuto} {
		svc := newTestService(torrents, history, &fakePlanApplier{}, strategy, 5)
		eval, err := svc.Inspect(t.Context(), domain.CategorySerial, "new-live")
		require.NoError(t, err)
		require.Equal(t, domain.RedownloadStatusBlocked, eval.Status)
		require.Equal(t, domain.BlockLiveOldTorrent, eval.BlockReason)
		require.True(t, eval.OldTorrentLive)
		require.Equal(t, testSeriesEnriched, eval.OldTorrentCat)
	}

	svc := newTestService(torrents, history, &fakePlanApplier{}, domain.RedownloadManual, 5)
	incEval, err := svc.Inspect(t.Context(), domain.CategorySerial, "new-inc")
	require.NoError(t, err)
	require.Equal(t, domain.RedownloadStatusNotReady, incEval.Status)
	require.Equal(t, domain.BlockNotComplete, incEval.BlockReason)

	ovEval, err := svc.Inspect(t.Context(), domain.CategoryAnime, "new-overlap")
	require.NoError(t, err)
	require.Equal(t, domain.RedownloadStatusBlocked, ovEval.Status)
	require.Equal(t, domain.BlockRemuxTargetOverlap, ovEval.BlockReason)

	_, err = svc.Inspect(t.Context(), domain.CategorySerial, "manual-t")
	require.ErrorIs(t, err, domain.ErrRedownloadNotFound)
	_, err = svc.Inspect(t.Context(), domain.CategorySerial, "done-h")
	require.ErrorIs(t, err, domain.ErrRedownloadNotFound)
}

func TestServiceApplyValidationAndDryRun(t *testing.T) {
	cand := seriesCandidate("s1", "old-1", "Severance")
	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "new-s", Name: "Severance", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"new-s": {{Path: "Severance/Show.S01E01.mkv", Size: 1500}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand},
		},
		completed: map[string]struct{}{},
	}
	applier := &fakePlanApplier{}
	svc := newTestService(torrents, history, applier, domain.RedownloadManual, 5)

	eval, err := svc.Inspect(t.Context(), domain.CategorySerial, "new-s")
	require.NoError(t, err)
	require.Equal(t, domain.RedownloadStatusReady, eval.Status)

	badPlan, err := json.Marshal(domain.SeriesRenamePlan{
		Snapshot: domain.InputSnapshot{FilesFingerprint: "stale"},
	})
	require.NoError(t, err)
	_, err = svc.Apply(t.Context(), &domain.RedownloadApplyRequest{
		ContentType: domain.CategorySerial,
		TorrentHash: "new-s",
		PlanJSON:    string(badPlan),
	})
	require.ErrorIs(t, err, domain.ErrRedownloadSnapshotMismatch)

	_, err = svc.Apply(t.Context(), &domain.RedownloadApplyRequest{
		ContentType:      domain.CategorySerial,
		TorrentHash:      "new-s",
		ExpectedRevision: "wrong-rev",
	})
	require.ErrorIs(t, err, domain.ErrRedownloadRevisionConflict)

	dryOutcome, err := svc.Apply(t.Context(), &domain.RedownloadApplyRequest{
		ContentType:      domain.CategorySerial,
		TorrentHash:      "new-s",
		OldID:            "s1",
		OldHash:          "old-1",
		ExpectedRevision: "rev-1",
		DryRun:           true,
	})
	require.NoError(t, err)
	require.NotNil(t, dryOutcome.ApplyResult)
	require.True(t, dryOutcome.ApplyResult.DryRun)
	require.NotEmpty(t, dryOutcome.PlanJSON)

	svc.markFailedAuto("new-s", eval.FilesFingerprint)
	_, err = svc.Apply(t.Context(), &domain.RedownloadApplyRequest{
		ContentType:      domain.CategorySerial,
		TorrentHash:      "new-s",
		OldID:            "s1",
		OldHash:          "old-1",
		ExpectedRevision: "rev-1",
		PlanJSON:         dryOutcome.PlanJSON,
	})
	require.NoError(t, err)
	require.False(t, svc.isFailedAuto("new-s", eval.FilesFingerprint))
	require.Equal(t, 2, applier.totalCalls())
}

func TestServiceScanAutoAndAntiLoop(t *testing.T) {
	cand1 := seriesCandidate("s1", "old-1", "Severance")
	cand2 := seriesCandidate("s2", "old-2", "Andor")

	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "new-1", Name: "Severance", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "stoppedUP", Progress: 1},
			{Hash: "new-2", Name: "Andor", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1},
			{Hash: "old-2", Name: "Andor old", Category: testSeriesEnriched, SavePath: "/dl/series", State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"new-1": {{Path: "Severance/Show.S01E01.mkv", Size: 1500}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
			"new-2": {{Path: "Andor/Show.S01E01.mkv", Size: 1500}, {Path: "Andor/Show.S01E02.mkv", Size: 2000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand1, cand2},
		},
		completed: map[string]struct{}{},
	}
	applier := &fakePlanApplier{failNextCount: 1}

	manualSvc := newTestService(torrents, history, applier, domain.RedownloadManual, 5)
	manualSum, err := manualSvc.ScanAuto(t.Context())
	require.NoError(t, err)
	require.Zero(t, manualSum.Checked)
	require.Zero(t, applier.totalCalls())

	autoSvc := newTestService(torrents, history, applier, domain.RedownloadAuto, 5)

	// First scan: new-1 fails and is recorded; new-2 is blocked by live old-2.
	sum1, err := autoSvc.ScanAuto(t.Context())
	require.NoError(t, err)
	require.Equal(t, 3, sum1.Checked)
	require.Equal(t, 1, sum1.Errors)
	require.Equal(t, 1, sum1.Blocked)
	require.Equal(t, 0, sum1.Applied)

	// Second scan with same fingerprint skips failed new-1.
	sum2, err := autoSvc.ScanAuto(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, sum2.SkippedFailed)
	require.Equal(t, 1, applier.totalCalls())

	// Changing files fingerprint clears skip and retries new-1 successfully.
	torrents.mu.Lock()
	torrents.filesByHash["new-1"] = []domain.InputSnapshotFile{
		{Path: "Severance/Show.S01E01.mkv", Size: 1600},
		{Path: "Severance/Show.S01E02.mkv", Size: 2000},
	}
	torrents.mu.Unlock()
	sum3, err := autoSvc.ScanAuto(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, sum3.Applied)
	require.Equal(t, 2, applier.totalCalls())

	// qBittorrent error aborts cleanly without mutating.
	torrents.mu.Lock()
	torrents.listErr = domain.ErrRedownloadQBUnavailable
	torrents.mu.Unlock()
	_, err = autoSvc.ScanAuto(t.Context())
	require.ErrorIs(t, err, domain.ErrRedownloadQBUnavailable)
	require.Equal(t, 2, applier.totalCalls())
}

func TestServiceBackgroundLifecycleAndRace(t *testing.T) {
	cand := seriesCandidate("s1", "old-1", "Severance")
	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "new-1", Name: "Severance", Category: testSeriesPending, SavePath: "/dl/sonarr", State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"new-1": {{Path: "Severance/Show.S01E01.mkv", Size: 1500}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand},
		},
		completed: map[string]struct{}{},
	}
	applier := &fakePlanApplier{}

	manualSvc := newTestService(torrents, history, applier, domain.RedownloadManual, 5)
	manualSvc.StartBackground(t.Context())
	manualSvc.Wait()
	require.Zero(t, applier.totalCalls())

	disabledSvc := newTestService(torrents, history, applier, domain.RedownloadAuto, 0)
	disabledSvc.StartBackground(t.Context())
	disabledSvc.Wait()
	require.Zero(t, applier.totalCalls())

	autoSvc := newTestService(torrents, history, applier, domain.RedownloadAuto, 5)
	autoSvc.tickInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	autoSvc.StartBackground(ctx)
	autoSvc.StartBackground(ctx) // idempotent

	require.Eventually(t, func() bool {
		return applier.totalCalls() >= 1
	}, time.Second, 5*time.Millisecond)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = autoSvc.ScanAuto(ctx)
	}()
	go func() {
		defer wg.Done()
		_, _ = autoSvc.Apply(ctx, &domain.RedownloadApplyRequest{
			ContentType: domain.CategorySerial,
			TorrentHash: "new-1",
		})
	}()
	wg.Wait()

	cancel()
	autoSvc.Wait()
}

func newCacheTestFixture() (*fakeTorrentReader, *fakeHistoryStore) {
	cand1 := seriesCandidate("s1", "old-1", "Severance")
	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "old-other-1", Name: "Unrelated1", Category: testSeriesEnriched, SavePath: "/dl/series", Size: 1000, NumFiles: 1, State: "stoppedUP", Progress: 1},
			{Hash: "old-other-2", Name: "Unrelated2", Category: testSeriesEnriched, SavePath: "/dl/series", Size: 2000, NumFiles: 2, State: "stoppedUP", Progress: 1},
			{Hash: "old-other-3", Name: "Andor", Category: testSeriesEnriched, SavePath: "/dl/series", Size: 8300, NumFiles: 2, State: "stoppedUP", Progress: 1},
			{Hash: "match-target", Name: "SeveranceTarget", Category: testSeriesEnriched, SavePath: "/dl/series", Size: 3500, NumFiles: 2, State: "stoppedUP", Progress: 1},
			{Hash: "match-pending", Name: "SeverancePending", Category: testSeriesPending, SavePath: "/dl/sonarr", Size: 3600, NumFiles: 2, State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"old-other-1":   {{Path: "Unrelated1/ep01.mkv", Size: 1000}},
			"old-other-2":   {{Path: "Unrelated2/ep01.mkv", Size: 1000}, {Path: "Unrelated2/ep02.mkv", Size: 1000}},
			"old-other-3":   {{Path: "Andor/Andor.S01E01.mkv", Size: 4100}, {Path: "Andor/Andor.S01E02.mkv", Size: 4200}},
			"match-target":  {{Path: "Severance/Show.S01E01.mkv", Size: 1500}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
			"match-pending": {{Path: "Severance/Show.S01E01.mkv", Size: 1600}, {Path: "Severance/Show.S01E02.mkv", Size: 2000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {cand1},
		},
		completed: map[string]struct{}{},
	}
	return torrents, history
}

func TestServiceEvaluateSectionCachesGetFilesAndNoMatch(t *testing.T) {
	torrents, history := newCacheTestFixture()
	svc := newTestService(torrents, history, &fakePlanApplier{}, domain.RedownloadManual, 5)

	// Pass 1: fetches GetFiles once per complete torrent.
	res1, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, 5, torrents.totalFilesCalls())
	require.Len(t, res1.TargetItems, 1)
	require.Contains(t, res1.Badges, "match-pending")

	// Pass 2: identical state hits files cache and no-match cache with zero extra GetFiles calls.
	res2, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, 5, torrents.totalFilesCalls())
	require.Len(t, res2.TargetItems, 1)
	require.Contains(t, res2.Badges, "match-pending")

	// Pass 3: new history candidate changes candidatesDigest, invalidating no-match without re-fetching GetFiles.
	andorFiles := []domain.InputSnapshotFile{
		{Path: "Andor/Andor.S01E01.mkv", Size: 4100},
		{Path: "Andor/Andor.S01E02.mkv", Size: 4200},
	}
	history.mu.Lock()
	history.candidates[domain.CategorySerial] = append(history.candidates[domain.CategorySerial], domain.RedownloadHistoryCandidate{
		Key:         domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s2"},
		TorrentHash: "old-2",
		Revision:    "rev-1",
		Orphaned:    true,
		Title:       "Andor",
		SavePath:    "/dl/series",
		Snapshot:    domain.BuildInputSnapshot("old-2", andorFiles, "p1", "c1"),
		Fact:        domain.EnrichmentFact{Summary: domain.HistorySummaryData{Title: "Andor", Subtitle: "S01"}},
	})
	history.mu.Unlock()
	res3, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, 5, torrents.totalFilesCalls())
	require.Len(t, res3.TargetItems, 2)

	// Pass 4: changing metadata for one torrent refreshes only that hash.
	torrents.mu.Lock()
	torrents.downloads[0].Size = 1001
	torrents.mu.Unlock()
	_, err = svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, 6, torrents.totalFilesCalls())
	require.Equal(t, 2, torrents.getFilesCalls("old-other-1"))

	// Pass 5: removing a torrent prunes it from both caches.
	torrents.mu.Lock()
	torrents.downloads = torrents.downloads[1:]
	torrents.mu.Unlock()
	_, err = svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	svc.cache.mu.Lock()
	_, inFiles := svc.cache.files["old-other-1"]
	_, inNoMatch := svc.cache.noMatch[noMatchCacheKey{hash: "old-other-1", contentType: domain.CategorySerial}]
	svc.cache.mu.Unlock()
	require.False(t, inFiles)
	require.False(t, inNoMatch)
}

func TestServiceFilesCacheTTLAndLiveBypass(t *testing.T) {
	torrents, history := newCacheTestFixture()
	applier := &fakePlanApplier{}
	svc := NewService(torrents, history, applier, nil, testParsers(), &Options{
		Strategy:      domain.RedownloadManual,
		FilesCacheTTL: 25 * time.Millisecond,
		Categories:    testCategories(),
		ParserVersion: "p1",
		ConfigVersion: "c1",
	}, nil)

	_, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, 5, torrents.totalFilesCalls())

	// Warm cache: Inspect and IsTargetRedownload must always call live GetFiles.
	_, err = svc.Inspect(t.Context(), domain.CategorySerial, "match-target")
	require.NoError(t, err)
	require.Equal(t, 2, torrents.getFilesCalls("match-target"))

	isTarget, err := svc.IsTargetRedownload(t.Context(), domain.CategorySerial, "match-target")
	require.NoError(t, err)
	require.True(t, isTarget)
	require.Equal(t, 3, torrents.getFilesCalls("match-target"))

	// Non-dry-run Apply invalidates the hash in cache.
	_, err = svc.Apply(t.Context(), &domain.RedownloadApplyRequest{
		ContentType: domain.CategorySerial,
		TorrentHash: "match-pending",
	})
	require.NoError(t, err)
	svc.cache.mu.Lock()
	_, stillCached := svc.cache.files["match-pending"]
	svc.cache.mu.Unlock()
	require.False(t, stillCached)

	// After TTL expires, EvaluateSection refreshes all active hashes.
	time.Sleep(35 * time.Millisecond)
	before := torrents.totalFilesCalls()
	_, err = svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Equal(t, before+5, torrents.totalFilesCalls())
}

func TestServiceEvaluateSectionSkipsGetFilesWhenCandidatesHaveNoSnapshot(t *testing.T) {
	torrents := &fakeTorrentReader{
		downloads: []TorrentDownload{
			{Hash: "t1", Name: "Show", Category: testSeriesEnriched, SavePath: "/dl/series", Size: 1000, NumFiles: 1, State: "stoppedUP", Progress: 1},
		},
		filesByHash: map[string][]domain.InputSnapshotFile{
			"t1": {{Path: "Show/ep01.mkv", Size: 1000}},
		},
	}
	history := &fakeHistoryStore{
		candidates: map[domain.DownloadCategory][]domain.RedownloadHistoryCandidate{
			domain.CategorySerial: {{Key: domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-empty"}, TorrentHash: "old-empty"}},
		},
		completed: map[string]struct{}{},
	}
	svc := newTestService(torrents, history, &fakePlanApplier{}, domain.RedownloadManual, 5)

	res, err := svc.EvaluateSection(t.Context(), domain.CategorySerial, nil)
	require.NoError(t, err)
	require.Empty(t, res.Badges)
	require.Empty(t, res.TargetItems)
	require.Zero(t, torrents.totalFilesCalls())
}
