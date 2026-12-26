package revision

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zamazka/internal/domain"
	"zamazka/internal/infra/historyfs"
)

type fakeCleanup struct {
	captureFn func(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error)
	inspectFn func(ctx context.Context, scopes []domain.HistoryScope) error
	cleanupFn func(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error)

	captureCalls int
	inspectCalls int
	cleanupCalls int
	cleanScopes  []domain.HistoryScope
}

func (f *fakeCleanup) Capture(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	f.captureCalls++
	if f.captureFn != nil {
		return f.captureFn(ctx, scope)
	}
	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		items = append(items, domain.HistoryPathEvidence{
			Path:  scope.Paths[i].Path,
			Kind:  scope.Paths[i].Kind,
			State: domain.HistoryPathAbsent,
		})
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

func (f *fakeCleanup) InspectPathsAllowMismatch(ctx context.Context, scopes []domain.HistoryScope) error {
	f.inspectCalls++
	if f.inspectFn != nil {
		return f.inspectFn(ctx, scopes)
	}
	return nil
}

func (f *fakeCleanup) CleanupAllowMismatch(ctx context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	f.cleanupCalls++
	f.cleanScopes = append(f.cleanScopes, *scope)
	if f.cleanupFn != nil {
		return f.cleanupFn(ctx, scope)
	}
	return nil, nil
}

type hookRepo struct {
	stubRepo
	onGetOrphaned func(call int, key domain.HistoryKey) (*domain.CompletedEnrichment, error)
	getCalls      int
	removeErr     error
	removedKeys   []domain.HistoryKey
	removedRevs   []domain.HistoryRevision
}

func (r *hookRepo) GetOrphanedCompleted(ctx context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	r.mu.Lock()
	r.getCalls++
	call := r.getCalls
	fn := r.onGetOrphaned
	r.mu.Unlock()
	if fn != nil {
		return fn(call, key)
	}
	return r.stubRepo.GetOrphanedCompleted(ctx, key)
}

func (r *hookRepo) RemoveCompleted(_ context.Context, key domain.HistoryKey, rev domain.HistoryRevision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeCalls++
	if r.removeErr != nil {
		return r.removeErr
	}
	r.removedKeys = append(r.removedKeys, key)
	r.removedRevs = append(r.removedRevs, rev)
	return nil
}

type recordingGuard struct {
	calls  int
	hashes []string
	err    error
}

func (g *recordingGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.calls++
	g.hashes = append(g.hashes, hash)
	if g.err != nil {
		return nil, g.err
	}
	return func() {}, nil
}

type expectedOrphanClassification struct {
	key          domain.HistoryKey
	action       domain.OrphanAction
	remux        bool
	strategy     domain.AnimeStrategy
	baseDir      string
	presentCount int
	firstRel     string
	absentCount  int
}

func assertOrphanClassification(t *testing.T, got *domain.OrphanItem, want *expectedOrphanClassification) {
	t.Helper()
	if got.Action != want.action || got.IsRemuxWithContent != want.remux {
		t.Fatalf("%s: got action=%s remux=%v, want action=%s remux=%v",
			want.key, got.Action, got.IsRemuxWithContent, want.action, want.remux)
	}
	if want.strategy != "" && got.Strategy != want.strategy {
		t.Fatalf("%s: got strategy=%s, want %s", want.key, got.Strategy, want.strategy)
	}
	if want.baseDir != "" && got.BaseDir != want.baseDir {
		t.Fatalf("%s: got baseDir=%q, want %q", want.key, got.BaseDir, want.baseDir)
	}
	if len(got.PresentFiles) != want.presentCount || got.AbsentCount != want.absentCount {
		t.Fatalf("%s: got present=%d absent=%d, want present=%d absent=%d",
			want.key, len(got.PresentFiles), got.AbsentCount, want.presentCount, want.absentCount)
	}
	if want.firstRel != "" && got.PresentFiles[0].RelativePath != want.firstRel {
		t.Fatalf("%s: got rel=%q, want %q", want.key, got.PresentFiles[0].RelativePath, want.firstRel)
	}
	if got.InspectionWarning != "" {
		t.Fatalf("%s: unexpected warning %q", want.key, got.InspectionWarning)
	}
}

func TestListOrphansAndConfirmationClassifications(t *testing.T) {
	now := time.Date(2026, 12, 26, 20, 30, 0, 0, time.UTC)

	serialKey := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}
	kinoKey := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	animeFlatKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-flat-1"}
	animeRemuxKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-1"}
	animeRemuxFallbackKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-fb"}
	emptyKinoKey := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-empty"}
	emptyRemuxKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-empty"}

	serialNFO := "/downloads/show/tvshow.nfo"
	kinoPoster := "/downloads/movie/poster.jpg"
	kinoNFO := "/downloads/movie/movie.nfo"
	animeIgnore := "/downloads/anime-flat/.ignore"
	remuxMKV := "/media/anime/Show/Season 01/Show - S01E01.mkv"
	remuxFB := "/media/anime-fb/Other/Other - S01E01.mkv"

	repo := &stubRepo{
		orphanedItems: []domain.CompletedEnrichment{
			{
				Summary: domain.HistorySummary{
					Key:         serialKey,
					Revision:    "rev-s1",
					TorrentHash: "h-s1",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title: "My Show",
					},
				},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/show",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/show"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: serialNFO, Kind: domain.ArtifactNFOFile},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         kinoKey,
					Revision:    "rev-k1",
					TorrentHash: "h-k1",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title: "My Movie",
					},
				},
				Fact: domain.EnrichmentFact{
					Scopes: []domain.HistoryScope{{Root: "/downloads/movie"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: kinoPoster, Kind: domain.ArtifactPosterFile},
					{FilePath: kinoNFO, Kind: domain.ArtifactNFOFile},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         animeFlatKey,
					Revision:    "rev-af1",
					TorrentHash: "h-af1",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Flat Anime",
						Strategy: domain.StrategyFlatRename,
					},
				},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/anime-flat",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/anime-flat"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: animeIgnore, Kind: domain.ArtifactIgnoreFile},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         animeRemuxKey,
					Revision:    "rev-ar1",
					TorrentHash: "h-ar1",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Remux Anime",
						Strategy: domain.StrategyRemux,
					},
				},
				Fact: domain.EnrichmentFact{
					TargetPath: "/media/anime/Show",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/anime-src", MediaRoot: "/media/anime"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: remuxMKV, Kind: domain.ArtifactRemuxEpisode},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         animeRemuxFallbackKey,
					Revision:    "rev-ar-fb",
					TorrentHash: "h-ar-fb",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Remux Fallback",
						Strategy: domain.StrategyRemux,
					},
				},
				Fact: domain.EnrichmentFact{
					Scopes: []domain.HistoryScope{{Root: "/downloads/anime-src2", MediaRoot: "/media/anime-fb"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: remuxFB, Kind: domain.ArtifactRemuxEpisode},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         emptyKinoKey,
					Revision:    "rev-ke",
					TorrentHash: "h-ke",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title: "Empty Movie",
					},
				},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/empty",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/empty"}},
				},
				Artifacts: []domain.ExternalArtifact{
					{FilePath: "/downloads/empty/movie.nfo", Kind: domain.ArtifactNFOFile},
				},
			},
			{
				Summary: domain.HistorySummary{
					Key:         emptyRemuxKey,
					Revision:    "rev-are",
					TorrentHash: "h-are",
					CompletedAt: now,
					HistorySummaryData: domain.HistorySummaryData{
						Title:    "Empty Remux",
						Strategy: domain.StrategyRemux,
					},
				},
				Fact: domain.EnrichmentFact{
					TargetPath: "/media/anime/Gone",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/gone", MediaRoot: "/media/anime"}},
				},
			},
		},
	}
	repo.orphanedByKey = make(map[domain.HistoryKey]*domain.CompletedEnrichment, len(repo.orphanedItems))
	for i := range repo.orphanedItems {
		agg := repo.orphanedItems[i]
		repo.orphanedByKey[agg.Summary.Key] = &agg
	}

	presentPaths := map[string]bool{
		serialNFO:   true,
		kinoPoster:  true,
		animeIgnore: true,
		remuxMKV:    true,
		remuxFB:     true,
	}
	cleanup := &fakeCleanup{
		captureFn: func(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
			items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
			for i := range scope.Paths {
				p := scope.Paths[i]
				state := domain.HistoryPathAbsent
				if presentPaths[p.Path] {
					state = domain.HistoryPathPresent
				}
				items = append(items, domain.HistoryPathEvidence{
					Path:  p.Path,
					Kind:  p.Kind,
					State: state,
				})
			}
			return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
		},
	}
	svc := NewService(repo, &stubTorrents{}, cleanup, &stubGuard{}, 10, discardLogger())

	items, err := svc.ListOrphans(context.Background())
	if err != nil {
		t.Fatalf("ListOrphans() error: %v", err)
	}
	if len(items) != len(repo.orphanedItems) {
		t.Fatalf("len(items) = %d, want %d", len(items), len(repo.orphanedItems))
	}

	byKey := make(map[domain.HistoryKey]domain.OrphanItem, len(items))
	for i := range items {
		byKey[items[i].Key] = items[i]
	}

	expectations := []expectedOrphanClassification{
		{key: serialKey, action: domain.OrphanActionDeleteArtifacts, baseDir: "/downloads/show", presentCount: 1, firstRel: "tvshow.nfo"},
		{key: kinoKey, action: domain.OrphanActionDeleteArtifacts, baseDir: "/downloads/movie", presentCount: 1, firstRel: "poster.jpg", absentCount: 1},
		{key: animeFlatKey, action: domain.OrphanActionDeleteArtifacts, strategy: domain.StrategyFlatRename, baseDir: "/downloads/anime-flat", presentCount: 1, firstRel: ".ignore"},
		{key: animeRemuxKey, action: domain.OrphanActionDeleteRemux, remux: true, baseDir: "/media/anime/Show", presentCount: 1, firstRel: filepath.Join("Season 01", "Show - S01E01.mkv")},
		{key: animeRemuxFallbackKey, action: domain.OrphanActionDeleteRemux, remux: true, baseDir: "/media/anime-fb", presentCount: 1},
		{key: emptyKinoKey, action: domain.OrphanActionDeleteHistoryOnly, absentCount: 1},
		{key: emptyRemuxKey, action: domain.OrphanActionDeleteHistoryOnly},
	}
	for i := range expectations {
		want := &expectations[i]
		got := byKey[want.key]
		assertOrphanClassification(t, &got, want)
	}

	// Confirmation returns identical classification and performs no mutations.
	confirmItem, err := svc.Confirmation(context.Background(), animeRemuxKey)
	if err != nil {
		t.Fatalf("Confirmation() error: %v", err)
	}
	assertOrphanClassification(t, &confirmItem, &expectations[3])
	if cleanup.cleanupCalls != 0 || cleanup.inspectCalls != 0 || repo.removeCalls != 0 {
		t.Fatalf("read-only methods must not mutate: cleanup=%d inspect=%d remove=%d",
			cleanup.cleanupCalls, cleanup.inspectCalls, repo.removeCalls)
	}

	if _, err := svc.Confirmation(context.Background(), domain.HistoryKey{}); !errors.Is(err, domain.ErrOrphanInvalidRequest) {
		t.Fatalf("invalid key err = %v, want ErrOrphanInvalidRequest", err)
	}
	if _, err := svc.Confirmation(context.Background(), domain.HistoryKey{ContentType: domain.CategoryKino, ID: "missing"}); !errors.Is(err, domain.ErrOrphanNotFound) {
		t.Fatalf("missing key err = %v, want ErrOrphanNotFound", err)
	}
}

func TestListOrphansEmpty(t *testing.T) {
	svc := NewService(&stubRepo{}, &stubTorrents{}, &fakeCleanup{}, &stubGuard{}, 0, discardLogger())
	items, err := svc.ListOrphans(context.Background())
	if err != nil {
		t.Fatalf("ListOrphans() error: %v", err)
	}
	if items == nil || len(items) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", items)
	}
}

func TestInspectionWarningsPreventFalseHistoryOnlyClassification(t *testing.T) {
	cases := []struct {
		name       string
		agg        domain.CompletedEnrichment
		captureErr error
		state      domain.HistoryPathState
		wantAction domain.OrphanAction
		wantRemux  bool
	}{
		{
			name: "capture error preserves delete_artifacts",
			agg: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k1"}, Revision: "r1"},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/k1",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/k1"}},
				},
				Artifacts: []domain.ExternalArtifact{{FilePath: "/downloads/k1/movie.nfo", Kind: domain.ArtifactNFOFile}},
			},
			captureErr: errors.New("permission denied"),
			wantAction: domain.OrphanActionDeleteArtifacts,
		},
		{
			name: "access denied state preserves delete_remux",
			agg: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{
					Key:      domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"},
					Revision: "r2",
					HistorySummaryData: domain.HistorySummaryData{
						Strategy: domain.StrategyRemux,
					},
				},
				Fact: domain.EnrichmentFact{
					TargetPath: "/media/anime/A1",
					Scopes:     []domain.HistoryScope{{Root: "/dl/a1", MediaRoot: "/media/anime"}},
				},
				Artifacts: []domain.ExternalArtifact{{FilePath: "/media/anime/A1/ep1.mkv", Kind: domain.ArtifactRemuxEpisode}},
			},
			state:      domain.HistoryPathAccessDenied,
			wantAction: domain.OrphanActionDeleteRemux,
			wantRemux:  true,
		},
		{
			name: "outside_root state preserves delete_artifacts",
			agg: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s1"}, Revision: "r3"},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/s1",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/s1"}},
				},
				Artifacts: []domain.ExternalArtifact{{FilePath: "/downloads/s1/tvshow.nfo", Kind: domain.ArtifactNFOFile}},
			},
			state:      domain.HistoryPathOutsideRoot,
			wantAction: domain.OrphanActionDeleteArtifacts,
		},
		{
			name: "shared state preserves delete_artifacts",
			agg: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s2"}, Revision: "r4"},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/s2",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/s2"}},
				},
				Artifacts: []domain.ExternalArtifact{{FilePath: "/downloads/s2/poster.jpg", Kind: domain.ArtifactPosterFile}},
			},
			state:      domain.HistoryPathShared,
			wantAction: domain.OrphanActionDeleteArtifacts,
		},
		{
			name: "scope build error preserves delete_artifacts",
			agg: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{Key: domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k2"}, Revision: "r5"},
				Fact: domain.EnrichmentFact{
					SourcePath: "/downloads/k2",
					Scopes:     []domain.HistoryScope{{Root: "/downloads/k2"}},
				},
				Artifacts: []domain.ExternalArtifact{{FilePath: "/other/place/movie.nfo", Kind: domain.ArtifactNFOFile}},
			},
			wantAction: domain.OrphanActionDeleteArtifacts,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &stubRepo{orphanedItems: []domain.CompletedEnrichment{tc.agg}}
			cleanup := &fakeCleanup{
				captureFn: func(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
					if tc.captureErr != nil {
						return domain.HistoryPathEvidenceSet{}, tc.captureErr
					}
					items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
					for i := range scope.Paths {
						items = append(items, domain.HistoryPathEvidence{
							Path:   scope.Paths[i].Path,
							Kind:   scope.Paths[i].Kind,
							State:  tc.state,
							Detail: "blocked",
						})
					}
					return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
				},
			}
			svc := NewService(repo, &stubTorrents{}, cleanup, &stubGuard{}, 0, discardLogger())

			items, err := svc.ListOrphans(context.Background())
			if err != nil {
				t.Fatalf("ListOrphans() error: %v", err)
			}
			if len(items) != 1 {
				t.Fatalf("len(items) = %d, want 1", len(items))
			}
			got := items[0]
			if got.InspectionWarning == "" {
				t.Fatalf("expected non-empty InspectionWarning, got %+v", got)
			}
			if got.Action != tc.wantAction || got.IsRemuxWithContent != tc.wantRemux {
				t.Fatalf("got action=%s remux=%v, want action=%s remux=%v",
					got.Action, got.IsRemuxWithContent, tc.wantAction, tc.wantRemux)
			}
		})
	}
}

func TestExecuteDeleteArtifactsSuccess(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-1", TorrentHash: "hash-s1"},
		Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/s1"}}},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/dl/s1/tvshow.nfo", Kind: domain.ArtifactNFOFile},
		},
	}
	repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
	guard := &recordingGuard{}
	cleanup := &fakeCleanup{
		cleanupFn: func(_ context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
			return []domain.HistoryStep{{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: scope.Paths[0].Path}}, nil
		},
	}
	svc := NewService(repo, &stubTorrents{}, cleanup, guard, 0, discardLogger())

	outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
		Key: key, Revision: "rev-1", Action: domain.OrphanActionDeleteArtifacts,
	})
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if !outcome.HistoryRemoved || len(outcome.Warnings) != 0 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if cleanup.inspectCalls != 1 || cleanup.cleanupCalls != 1 || guard.calls != 1 {
		t.Fatalf("unexpected call counts: inspect=%d cleanup=%d guard=%d", cleanup.inspectCalls, cleanup.cleanupCalls, guard.calls)
	}
	if !slices.Equal(repo.removedKeys, []domain.HistoryKey{key}) {
		t.Fatalf("removedKeys = %v, want [%v]", repo.removedKeys, key)
	}
}

func TestExecuteDeleteRemuxSuccess(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{
			Key:         key,
			Revision:    "rev-r1",
			TorrentHash: "hash-r1",
			HistorySummaryData: domain.HistorySummaryData{
				Strategy: domain.StrategyRemux,
			},
		},
		Fact: domain.EnrichmentFact{
			TargetPath: "/media/anime/Show",
			Scopes:     []domain.HistoryScope{{Root: "/dl/src", MediaRoot: "/media/anime"}},
		},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/media/anime/Show/ep1.mkv", Kind: domain.ArtifactRemuxEpisode},
		},
	}
	repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
	cleanup := &fakeCleanup{}
	svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

	outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
		Key: key, Revision: "rev-r1", Action: domain.OrphanActionDeleteRemux,
	})
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if !outcome.HistoryRemoved {
		t.Fatalf("expected HistoryRemoved=true, got %+v", outcome)
	}
	if len(cleanup.cleanScopes) != 1 || cleanup.cleanScopes[0].Root != "/media/anime" {
		t.Fatalf("unexpected cleanup scopes: %+v", cleanup.cleanScopes)
	}
}

func TestExecuteDeleteHistoryOnlySuccess(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-empty"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-e1", TorrentHash: "hash-e1"},
		Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/k-empty"}}},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/dl/k-empty/movie.nfo", Kind: domain.ArtifactNFOFile},
		},
	}
	repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
	cleanup := &fakeCleanup{}
	svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

	outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
		Key: key, Revision: "rev-e1", Action: domain.OrphanActionDeleteHistoryOnly,
	})
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if !outcome.HistoryRemoved {
		t.Fatalf("expected HistoryRemoved=true, got %+v", outcome)
	}
	if cleanup.inspectCalls != 0 || cleanup.cleanupCalls != 0 {
		t.Fatalf("history-only must not touch disk: inspect=%d cleanup=%d", cleanup.inspectCalls, cleanup.cleanupCalls)
	}
	if !slices.Equal(repo.removedKeys, []domain.HistoryKey{key}) {
		t.Fatalf("removedKeys = %v, want [%v]", repo.removedKeys, key)
	}
}

func TestExecuteAlreadyAbsentFilesRemovesHistoryWithUniqueWarning(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-partial"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-p1", TorrentHash: "hash-p1"},
		Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/k1"}}},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/dl/k1/movie.nfo", Kind: domain.ArtifactNFOFile},
			{FilePath: "/dl/k1/poster.jpg", Kind: domain.ArtifactPosterFile},
		},
	}
	repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
	cleanup := &fakeCleanup{
		cleanupFn: func(_ context.Context, _ *domain.HistoryScope) ([]domain.HistoryStep, error) {
			return []domain.HistoryStep{
				{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepAlreadyAbsent, Target: "/dl/k1/movie.nfo"},
				{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepAlreadyAbsent, Target: "/dl/k1/poster.jpg"},
			}, nil
		},
	}
	svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

	outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
		Key: key, Revision: "rev-p1", Action: domain.OrphanActionDeleteArtifacts,
	})
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if !outcome.HistoryRemoved {
		t.Fatalf("expected HistoryRemoved=true, got %+v", outcome)
	}
	if !slices.Equal(outcome.Warnings, []string{warnCleanupAlreadyAbsent}) {
		t.Fatalf("Warnings = %v, want [%s]", outcome.Warnings, warnCleanupAlreadyAbsent)
	}
	if repo.removeCalls != 1 {
		t.Fatalf("removeCalls = %d, want 1", repo.removeCalls)
	}
}

func TestExecutePreservesHistoryOnFilesystemAndInspectErrors(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-fail"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-f1", TorrentHash: "hash-f1"},
		Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/s-fail"}}},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/dl/s-fail/tvshow.nfo", Kind: domain.ArtifactNFOFile},
			{FilePath: "/dl/s-fail/poster.jpg", Kind: domain.ArtifactPosterFile},
		},
	}

	t.Run("cleanup error returns problem paths and preserves history", func(t *testing.T) {
		repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
		cleanup := &fakeCleanup{
			cleanupFn: func(_ context.Context, _ *domain.HistoryScope) ([]domain.HistoryStep, error) {
				steps := []domain.HistoryStep{
					{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepDone, Target: "/dl/s-fail/tvshow.nfo"},
					{Kind: domain.HistoryStepFileCleanup, Outcome: domain.HistoryStepError, Target: "/dl/s-fail/poster.jpg"},
				}
				return steps, &domain.HistoryCleanupError{
					ProblemPaths: []string{"/dl/s-fail/poster.jpg"},
					Err:          errors.New("permission denied"),
				}
			},
		}
		svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

		outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-f1", Action: domain.OrphanActionDeleteArtifacts,
		})
		if !errors.Is(err, domain.ErrOrphanCleanupFailed) {
			t.Fatalf("err = %v, want ErrOrphanCleanupFailed", err)
		}
		if outcome.HistoryRemoved || repo.removeCalls != 0 {
			t.Fatalf("history must be preserved on cleanup failure: removed=%v calls=%d", outcome.HistoryRemoved, repo.removeCalls)
		}
		if !slices.Equal(outcome.ProblemPaths, []string{"/dl/s-fail/poster.jpg"}) {
			t.Fatalf("ProblemPaths = %v", outcome.ProblemPaths)
		}
		if len(outcome.Steps) != 2 {
			t.Fatalf("expected 2 preserved steps, got %+v", outcome.Steps)
		}
	})

	t.Run("inspect error aborts before cleanup and preserves history", func(t *testing.T) {
		repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}}}
		cleanup := &fakeCleanup{
			inspectFn: func(_ context.Context, _ []domain.HistoryScope) error {
				return domain.ErrHistoryScopeOutsideRoot
			},
		}
		svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

		outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-f1", Action: domain.OrphanActionDeleteArtifacts,
		})
		if !errors.Is(err, domain.ErrHistoryScopeOutsideRoot) {
			t.Fatalf("err = %v, want ErrHistoryScopeOutsideRoot", err)
		}
		if cleanup.cleanupCalls != 0 || repo.removeCalls != 0 || outcome.HistoryRemoved {
			t.Fatalf("expected no mutations: cleanup=%d remove=%d outcome=%+v", cleanup.cleanupCalls, repo.removeCalls, outcome)
		}
	})

	t.Run("db remove error keeps HistoryRemoved false", func(t *testing.T) {
		repo := &hookRepo{
			stubRepo:  stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg}},
			removeErr: errors.New("sqlite busy"),
		}
		svc := NewService(repo, &stubTorrents{}, &fakeCleanup{}, &recordingGuard{}, 0, discardLogger())

		outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-f1", Action: domain.OrphanActionDeleteArtifacts,
		})
		if err == nil {
			t.Fatal("expected error when RemoveCompleted fails")
		}
		if outcome.HistoryRemoved {
			t.Fatalf("HistoryRemoved must stay false when DB removal fails: %+v", outcome)
		}
		last := outcome.Steps[len(outcome.Steps)-1]
		if last.Kind != domain.HistoryStepHistoryDelete || last.Outcome != domain.HistoryStepError {
			t.Fatalf("unexpected last step: %+v", last)
		}
	})
}

func testOrphanBaseAgg(key domain.HistoryKey) domain.CompletedEnrichment {
	return domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-1", TorrentHash: "hash-1"},
		Fact:    domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/k1"}}},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: "/dl/k1/movie.nfo", Kind: domain.ArtifactNFOFile},
		},
	}
}

func TestExecuteValidationAndNotOrphaned(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	baseAgg := testOrphanBaseAgg(key)

	t.Run("invalid command fields", func(t *testing.T) {
		svc := NewService(&hookRepo{}, &stubTorrents{}, &fakeCleanup{}, &recordingGuard{}, 0, discardLogger())
		for _, cmd := range []domain.OrphanCleanupCommand{
			{Key: domain.HistoryKey{}, Revision: "rev-1", Action: domain.OrphanActionDeleteHistoryOnly},
			{Key: key, Revision: "", Action: domain.OrphanActionDeleteHistoryOnly},
			{Key: key, Revision: "rev-1", Action: domain.OrphanAction("invalid")},
		} {
			if _, err := svc.Execute(context.Background(), cmd); !errors.Is(err, domain.ErrOrphanInvalidRequest) {
				t.Fatalf("cmd=%+v: err = %v, want ErrOrphanInvalidRequest", cmd, err)
			}
		}
	})

	t.Run("not orphaned", func(t *testing.T) {
		repo := &hookRepo{stubRepo: stubRepo{getOrphanedErr: fmt.Errorf("%w: %s", domain.ErrOrphanNotOrphaned, key)}}
		guard := &recordingGuard{}
		svc := NewService(repo, &stubTorrents{}, &fakeCleanup{}, guard, 0, discardLogger())

		if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-1", Action: domain.OrphanActionDeleteHistoryOnly,
		}); !errors.Is(err, domain.ErrOrphanNotOrphaned) {
			t.Fatalf("err = %v, want ErrOrphanNotOrphaned", err)
		}
		if guard.calls != 0 || repo.removeCalls != 0 {
			t.Fatalf("expected no lock/remove: guard=%d remove=%d", guard.calls, repo.removeCalls)
		}
	})

	t.Run("revision changed before lock", func(t *testing.T) {
		repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &baseAgg}}}
		svc := NewService(repo, &stubTorrents{}, &fakeCleanup{}, &recordingGuard{}, 0, discardLogger())

		if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "stale", Action: domain.OrphanActionDeleteArtifacts,
		}); !errors.Is(err, domain.ErrOrphanRevisionConflict) {
			t.Fatalf("err = %v, want ErrOrphanRevisionConflict", err)
		}
	})
}

func TestExecuteTOCTOUAndActionMismatch(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	baseAgg := testOrphanBaseAgg(key)

	t.Run("revision or hash changed under lock", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			second domain.CompletedEnrichment
		}{
			{
				name: "revision changed",
				second: domain.CompletedEnrichment{
					Summary: domain.HistorySummary{Key: key, Revision: "rev-2", TorrentHash: "hash-1"},
				},
			},
			{
				name: "hash changed",
				second: domain.CompletedEnrichment{
					Summary: domain.HistorySummary{Key: key, Revision: "rev-1", TorrentHash: "hash-2"},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				first := baseAgg
				second := tc.second
				repo := &hookRepo{
					onGetOrphaned: func(call int, _ domain.HistoryKey) (*domain.CompletedEnrichment, error) {
						if call == 1 {
							return &first, nil
						}
						return &second, nil
					},
				}
				cleanup := &fakeCleanup{}
				svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

				if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
					Key: key, Revision: "rev-1", Action: domain.OrphanActionDeleteArtifacts,
				}); !errors.Is(err, domain.ErrOrphanRevisionConflict) {
					t.Fatalf("err = %v, want ErrOrphanRevisionConflict", err)
				}
				if cleanup.cleanupCalls != 0 || repo.removeCalls != 0 {
					t.Fatalf("TOCTOU conflict must prevent mutations: cleanup=%d remove=%d", cleanup.cleanupCalls, repo.removeCalls)
				}
			})
		}
	})

	t.Run("history-only rejected when files appear on disk", func(t *testing.T) {
		repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &baseAgg}}}
		cleanup := &fakeCleanup{
			captureFn: func(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
				return domain.HistoryPathEvidenceSet{
					Root: scope.Root,
					Items: []domain.HistoryPathEvidence{{
						Path: scope.Paths[0].Path, Kind: scope.Paths[0].Kind, State: domain.HistoryPathPresent,
					}},
				}, nil
			},
		}
		svc := NewService(repo, &stubTorrents{}, cleanup, &recordingGuard{}, 0, discardLogger())

		if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-1", Action: domain.OrphanActionDeleteHistoryOnly,
		}); !errors.Is(err, domain.ErrOrphanActionMismatch) {
			t.Fatalf("err = %v, want ErrOrphanActionMismatch", err)
		}
		if repo.removeCalls != 0 {
			t.Fatalf("must not remove history when files exist on disk")
		}
	})

	t.Run("wrong action for content strategy rejected", func(t *testing.T) {
		remuxKey := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux"}
		remuxAgg := domain.CompletedEnrichment{
			Summary: domain.HistorySummary{
				Key:         remuxKey,
				Revision:    "rev-r1",
				TorrentHash: "hash-r1",
				HistorySummaryData: domain.HistorySummaryData{
					Strategy: domain.StrategyRemux,
				},
			},
			Fact: domain.EnrichmentFact{Scopes: []domain.HistoryScope{{Root: "/dl/r1", MediaRoot: "/media/anime"}}},
		}
		repo := &hookRepo{stubRepo: stubRepo{orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{
			key:      &baseAgg,
			remuxKey: &remuxAgg,
		}}}
		svc := NewService(repo, &stubTorrents{}, &fakeCleanup{}, &recordingGuard{}, 0, discardLogger())

		if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: key, Revision: "rev-1", Action: domain.OrphanActionDeleteRemux,
		}); !errors.Is(err, domain.ErrOrphanActionMismatch) {
			t.Fatalf("delete_remux on kino err = %v, want ErrOrphanActionMismatch", err)
		}
		if _, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
			Key: remuxKey, Revision: "rev-r1", Action: domain.OrphanActionDeleteArtifacts,
		}); !errors.Is(err, domain.ErrOrphanActionMismatch) {
			t.Fatalf("delete_artifacts on remux err = %v, want ErrOrphanActionMismatch", err)
		}
	})
}

func TestExecuteWithRealHistoryFSLeavesSiblingMediaUntouched(t *testing.T) {
	dir := t.TempDir()
	nfoPath := filepath.Join(dir, "movie.nfo")
	mediaPath := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(nfoPath, []byte("<movie/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mediaPath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}

	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-real"}
	agg := domain.CompletedEnrichment{
		Summary: domain.HistorySummary{Key: key, Revision: "rev-real", TorrentHash: "hash-real"},
		Fact: domain.EnrichmentFact{
			SourcePath: dir,
			Scopes:     []domain.HistoryScope{{Root: dir}},
		},
		Artifacts: []domain.ExternalArtifact{
			{FilePath: nfoPath, Kind: domain.ArtifactNFOFile},
		},
	}
	repo := &hookRepo{stubRepo: stubRepo{
		orphanedItems: []domain.CompletedEnrichment{agg},
		orphanedByKey: map[domain.HistoryKey]*domain.CompletedEnrichment{key: &agg},
	}}
	svc := NewService(repo, &stubTorrents{}, historyfs.New(), &recordingGuard{}, 0, discardLogger())

	items, err := svc.ListOrphans(context.Background())
	if err != nil {
		t.Fatalf("ListOrphans() error: %v", err)
	}
	if len(items) != 1 || items[0].Action != domain.OrphanActionDeleteArtifacts {
		t.Fatalf("unexpected items: %+v", items)
	}

	outcome, err := svc.Execute(context.Background(), domain.OrphanCleanupCommand{
		Key: key, Revision: "rev-real", Action: domain.OrphanActionDeleteArtifacts,
	})
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if !outcome.HistoryRemoved {
		t.Fatalf("expected HistoryRemoved=true, got %+v", outcome)
	}
	if _, err := os.Stat(nfoPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected nfo deleted, stat err = %v", err)
	}
	if _, err := os.Stat(mediaPath); err != nil {
		t.Fatalf("expected sibling media file untouched, stat err = %v", err)
	}
}
