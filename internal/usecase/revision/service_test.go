package revision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zamazka/internal/domain"
)

type stubRepo struct {
	mu             sync.Mutex
	targets        []domain.RevisionTarget
	listErr        error
	applyErr       error
	listCalls      int
	applyCalls     int
	lastMark       []domain.HistoryKey
	lastRestore    []domain.HistoryKey
	removeCalls    int
	onList         func()
	onApply        func()
	orphanedItems  []domain.CompletedEnrichment
	orphanedByKey  map[domain.HistoryKey]*domain.CompletedEnrichment
	getOrphanedErr error
}

func (r *stubRepo) ListCompletedForRevision(_ context.Context) ([]domain.RevisionTarget, error) {
	if r.onList != nil {
		r.onList()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listCalls++
	if r.listErr != nil {
		return nil, r.listErr
	}
	out := make([]domain.RevisionTarget, len(r.targets))
	copy(out, r.targets)
	return out, nil
}

func (r *stubRepo) ApplyOrphanStatusDiff(_ context.Context, markOrphan, restoreActive []domain.HistoryKey) error {
	if r.onApply != nil {
		r.onApply()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyCalls++
	if r.applyErr != nil {
		return r.applyErr
	}
	r.lastMark = append([]domain.HistoryKey(nil), markOrphan...)
	r.lastRestore = append([]domain.HistoryKey(nil), restoreActive...)
	markSet := make(map[domain.HistoryKey]struct{}, len(markOrphan))
	for _, k := range markOrphan {
		markSet[k] = struct{}{}
	}
	restoreSet := make(map[domain.HistoryKey]struct{}, len(restoreActive))
	for _, k := range restoreActive {
		restoreSet[k] = struct{}{}
	}
	for i := range r.targets {
		if _, ok := markSet[r.targets[i].Key]; ok {
			r.targets[i].Orphaned = true
		}
		if _, ok := restoreSet[r.targets[i].Key]; ok {
			r.targets[i].Orphaned = false
		}
	}
	return nil
}

func (r *stubRepo) ListOrphanedCompleted(_ context.Context) ([]domain.CompletedEnrichment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.orphanedItems, nil
}

func (r *stubRepo) GetOrphanedCompleted(_ context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getOrphanedErr != nil {
		return nil, r.getOrphanedErr
	}
	return r.orphanedByKey[key], nil
}

func (r *stubRepo) RemoveCompleted(_ context.Context, _ domain.HistoryKey, _ domain.HistoryRevision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeCalls++
	return nil
}

type stubTorrents struct {
	mu      sync.Mutex
	hashes  map[string]struct{}
	err     error
	calls   int
	onList  func(ctx context.Context)
	started chan struct{}
}

func (t *stubTorrents) ListAllTorrentHashes(ctx context.Context) (map[string]struct{}, error) {
	if t.started != nil {
		select {
		case t.started <- struct{}{}:
		default:
		}
	}
	if t.onList != nil {
		t.onList(ctx)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	if t.err != nil {
		return nil, t.err
	}
	out := make(map[string]struct{}, len(t.hashes))
	for h := range t.hashes {
		out[h] = struct{}{}
	}
	return out, nil
}

type stubCleanup struct {
	cleanupCalls int
}

func (*stubCleanup) Capture(_ context.Context, _ *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	return domain.HistoryPathEvidenceSet{}, nil
}

func (*stubCleanup) InspectPathsAllowMismatch(_ context.Context, _ []domain.HistoryScope) error {
	return nil
}

func (c *stubCleanup) CleanupAllowMismatch(_ context.Context, _ *domain.HistoryScope) ([]domain.HistoryStep, error) {
	c.cleanupCalls++
	return nil, nil
}

type stubGuard struct{}

func (*stubGuard) Lock(_ context.Context, _ string) (func(), error) {
	return func() {}, nil
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestScanMarksMissingHashesAcrossContentTypesWithoutDeleting(t *testing.T) {
	serialKey := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}
	kinoKey := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	animeFlatKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-flat-1"}
	animeRemuxKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-1"}
	aliveKey := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-alive"}

	repo := &stubRepo{
		targets: []domain.RevisionTarget{
			{Key: serialKey, TorrentHash: "  AAAA1111 ", Orphaned: false},
			{Key: kinoKey, TorrentHash: "bbbb2222", Orphaned: false},
			{Key: animeFlatKey, TorrentHash: "CCCC3333", Orphaned: false},
			{Key: animeRemuxKey, TorrentHash: "dddd4444", Orphaned: false},
			{Key: aliveKey, TorrentHash: "EEEE5555", Orphaned: false},
		},
	}
	torrents := &stubTorrents{
		hashes: map[string]struct{}{
			"eeee5555": {},
		},
	}
	cleanup := &stubCleanup{}
	svc := NewService(repo, torrents, cleanup, &stubGuard{}, 15, discardLogger())
	fixedNow := time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	summary, err := svc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan() unexpected error: %v", err)
	}
	wantSummary := domain.OrphanScanSummary{
		ScannedAt:         fixedNow,
		CheckedCount:      5,
		MarkedOrphanCount: 4,
		RestoredCount:     0,
	}
	if summary != wantSummary {
		t.Fatalf("summary = %+v, want %+v", summary, wantSummary)
	}
	wantMarked := []domain.HistoryKey{serialKey, kinoKey, animeFlatKey, animeRemuxKey}
	if !slices.Equal(repo.lastMark, wantMarked) {
		t.Fatalf("lastMark = %v, want %v", repo.lastMark, wantMarked)
	}
	if len(repo.lastRestore) != 0 {
		t.Fatalf("restore keys = %v, want empty", repo.lastRestore)
	}
	if repo.removeCalls != 0 || cleanup.cleanupCalls != 0 {
		t.Fatalf("Scan must not delete history or files: remove=%d cleanup=%d", repo.removeCalls, cleanup.cleanupCalls)
	}

	wantStatus := domain.OrphanScanStatus{
		BackgroundEnabled: true,
		IntervalMinutes:   15,
		HasLastScan:       true,
		LastScan:          wantSummary,
	}
	if got := svc.ScanStatus(); got != wantStatus {
		t.Fatalf("ScanStatus() = %+v, want %+v", got, wantStatus)
	}
}

func TestScanRestoresReappearedHashAndSkipsEmptyDiffWrite(t *testing.T) {
	reappearedKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-2"}
	stillOrphanKey := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-2"}

	repo := &stubRepo{
		targets: []domain.RevisionTarget{
			{Key: reappearedKey, TorrentHash: " ABC123 ", Orphaned: true},
			{Key: stillOrphanKey, TorrentHash: "def456", Orphaned: true},
		},
	}
	torrents := &stubTorrents{
		hashes: map[string]struct{}{
			"abc123": {},
		},
	}
	svc := NewService(repo, torrents, &stubCleanup{}, &stubGuard{}, 10, discardLogger())

	summary, err := svc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan() unexpected error: %v", err)
	}
	if summary.CheckedCount != 2 || summary.MarkedOrphanCount != 0 || summary.RestoredCount != 1 {
		t.Fatalf("summary = %+v, want checked=2 marked=0 restored=1", summary)
	}
	if len(repo.lastRestore) != 1 || repo.lastRestore[0] != reappearedKey {
		t.Fatalf("lastRestore = %v, want [%v]", repo.lastRestore, reappearedKey)
	}
	if repo.applyCalls != 1 {
		t.Fatalf("applyCalls = %d, want 1", repo.applyCalls)
	}

	summary2, err := svc.Scan(context.Background())
	if err != nil {
		t.Fatalf("second Scan() unexpected error: %v", err)
	}
	if summary2.MarkedOrphanCount != 0 || summary2.RestoredCount != 0 {
		t.Fatalf("second summary = %+v, want no diff", summary2)
	}
	if repo.applyCalls != 1 {
		t.Fatalf("applyCalls after no-op scan = %d, want 1", repo.applyCalls)
	}
}

func TestScanAbortsWithoutTouchingRepoOnQBittorrentErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "qb unavailable",
			err:  fmt.Errorf("%w: connection refused", domain.ErrOrphanScanQBUnavailable),
		},
		{
			name: "qb auth failed",
			err:  fmt.Errorf("%w: invalid credentials", domain.ErrOrphanScanQBAuthFailed),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &stubRepo{
				targets: []domain.RevisionTarget{
					{Key: domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}, TorrentHash: "abc", Orphaned: false},
				},
			}
			torrents := &stubTorrents{err: tc.err}
			svc := NewService(repo, torrents, &stubCleanup{}, &stubGuard{}, 5, discardLogger())

			summary, err := svc.Scan(context.Background())
			if !errors.Is(err, tc.err) {
				t.Fatalf("Scan() err = %v, want %v", err, tc.err)
			}
			if summary != (domain.OrphanScanSummary{}) {
				t.Fatalf("expected zero summary on error, got %+v", summary)
			}
			if repo.listCalls != 0 || repo.applyCalls != 0 {
				t.Fatalf("repo must not be called on qBit error: list=%d apply=%d", repo.listCalls, repo.applyCalls)
			}
			status := svc.ScanStatus()
			if status.LastError != tc.err.Error() {
				t.Fatalf("status.LastError = %q, want %q", status.LastError, tc.err.Error())
			}
			if status.HasLastScan {
				t.Fatalf("HasLastScan must remain false when no scan succeeded")
			}
		})
	}
}

func TestConcurrentScansAreSerialized(t *testing.T) {
	var active atomic.Int32
	var maxActive atomic.Int32

	torrents := &stubTorrents{
		hashes: map[string]struct{}{"h1": {}},
		onList: func(_ context.Context) {
			cur := active.Add(1)
			defer active.Add(-1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
		},
	}
	repo := &stubRepo{
		targets: []domain.RevisionTarget{
			{Key: domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}, TorrentHash: "h1", Orphaned: false},
		},
	}
	svc := NewService(repo, torrents, &stubCleanup{}, &stubGuard{}, 10, discardLogger())

	const workers = 6
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			if _, err := svc.Scan(context.Background()); err != nil {
				t.Errorf("Scan() error: %v", err)
			}
		}()
	}
	wg.Wait()

	if maxActive.Load() != 1 {
		t.Fatalf("max concurrent ListAllTorrentHashes calls = %d, want 1", maxActive.Load())
	}
	if torrents.calls != workers {
		t.Fatalf("torrents.calls = %d, want %d", torrents.calls, workers)
	}
}

func TestStartBackgroundDisabledWhenIntervalZeroOrNegative(t *testing.T) {
	for _, interval := range []int{0, -5} {
		repo := &stubRepo{}
		torrents := &stubTorrents{hashes: map[string]struct{}{}}
		svc := NewService(repo, torrents, &stubCleanup{}, &stubGuard{}, interval, discardLogger())

		ctx, cancel := context.WithCancel(context.Background())
		svc.StartBackground(ctx)
		time.Sleep(25 * time.Millisecond)
		cancel()
		svc.Wait()

		status := svc.ScanStatus()
		if status.BackgroundEnabled || status.IntervalMinutes != 0 {
			t.Fatalf("interval=%d: unexpected status %+v", interval, status)
		}
		if torrents.calls != 0 || repo.listCalls != 0 {
			t.Fatalf("interval=%d: expected no scans, got torrents=%d repo=%d", interval, torrents.calls, repo.listCalls)
		}
	}
}

func TestStartBackgroundRunsImmediateInitialScanAndStopsCleanly(t *testing.T) {
	started := make(chan struct{}, 1)
	torrents := &stubTorrents{
		hashes:  map[string]struct{}{},
		started: started,
	}
	repo := &stubRepo{
		targets: []domain.RevisionTarget{
			{Key: domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}, TorrentHash: "missing", Orphaned: false},
		},
	}
	svc := NewService(repo, torrents, &stubCleanup{}, &stubGuard{}, 60, discardLogger())

	ctx, cancel := context.WithCancel(context.Background())
	svc.StartBackground(ctx)
	// Calling StartBackground twice must be a safe no-op.
	svc.StartBackground(ctx)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		svc.Wait()
		t.Fatal("timed out waiting for immediate initial background scan")
	}

	// Wait until status reflects the completed initial scan.
	deadline := time.Now().Add(2 * time.Second)
	for !svc.ScanStatus().HasLastScan && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	status := svc.ScanStatus()
	if !status.HasLastScan || status.LastScan.MarkedOrphanCount != 1 {
		cancel()
		svc.Wait()
		t.Fatalf("unexpected initial scan status: %+v", status)
	}

	cancel()
	done := make(chan struct{})
	go func() {
		svc.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("background scanner did not stop cleanly after context cancel")
	}
}

func TestNewServiceDefaultsLoggerWhenNil(t *testing.T) {
	svc := NewService(&stubRepo{}, &stubTorrents{hashes: map[string]struct{}{}}, &stubCleanup{}, &stubGuard{}, 0, nil)
	if svc.logger == nil {
		t.Fatal("expected non-nil default logger")
	}
	if _, err := svc.Scan(context.Background()); err != nil {
		t.Fatalf("Scan() unexpected error: %v", err)
	}
}
