package processinghistory

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

// fakeRepo — тестовый репозиторий истории с подсчётом вызовов удаления.
type fakeRepo struct {
	mu        sync.Mutex
	lists     map[domain.DownloadCategory][]domain.HistorySummary
	completed map[string]*domain.CompletedEnrichment
	getErr    map[string]error
	removeErr map[string]error

	removed []domain.HistoryCommand
}

func (f *fakeRepo) ListCompleted(_ context.Context, kind domain.DownloadCategory) ([]domain.HistorySummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items, ok := f.lists[kind]
	if !ok {
		return nil, fmt.Errorf("unsupported content type %q", kind)
	}
	return items, nil
}

func (f *fakeRepo) GetCompleted(_ context.Context, key domain.HistoryKey) (*domain.CompletedEnrichment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.getErr[key.String()]; ok {
		return nil, err
	}
	agg, ok := f.completed[key.String()]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrHistoryNotFound, key)
	}
	return agg, nil
}

func (f *fakeRepo) RemoveCompleted(_ context.Context, key domain.HistoryKey, revision domain.HistoryRevision) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, domain.HistoryCommand{Key: key, Revision: revision})
	if err, ok := f.removeErr[key.String()]; ok {
		return err
	}
	return nil
}

// fakeTorrents — тестовые операции qBittorrent с подсчётом вызовов.
type fakeTorrents struct {
	views      map[string]domain.HistoryTorrentView
	inspectErr map[string]error
	deleteErr  map[string]error
	tagErr     map[string]error

	inspectCalls []string
	deleteCalls  []string
	tagCalls     [][2]string
}

func (f *fakeTorrents) Inspect(_ context.Context, hash string) (domain.HistoryTorrentView, error) {
	f.inspectCalls = append(f.inspectCalls, hash)
	if err, ok := f.inspectErr[hash]; ok {
		return domain.HistoryTorrentView{}, err
	}
	view, ok := f.views[hash]
	if !ok {
		return domain.HistoryTorrentView{Hash: hash, Present: false}, nil
	}
	return view, nil
}

func (f *fakeTorrents) DeleteWithFiles(_ context.Context, hash string) error {
	f.deleteCalls = append(f.deleteCalls, hash)
	if err, ok := f.deleteErr[hash]; ok {
		return err
	}
	return nil
}

func (f *fakeTorrents) RemoveTag(_ context.Context, hash, tag string) error {
	f.tagCalls = append(f.tagCalls, [2]string{hash, tag})
	if err, ok := f.tagErr[tag]; ok {
		return err
	}
	return nil
}

// fakeCleanup — тестовый адаптер очистки, фиксирующий переданные области
// и возвращающий шаги по корню области.
type fakeCleanup struct {
	inspectErr  error
	cleanupErr  error
	stepsByRoot map[string][]domain.HistoryStep

	inspectCalls int
	cleanupCalls int
	scopes       []domain.HistoryScope
}

func (f *fakeCleanup) InspectPathsAllowMismatch(_ context.Context, _ []domain.HistoryScope) error {
	f.inspectCalls++
	return f.inspectErr
}

func (f *fakeCleanup) CleanupAllowMismatch(_ context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	f.cleanupCalls++
	if scope != nil {
		f.scopes = append(f.scopes, *scope)
	}
	return f.stepsByRoot[scope.Root], f.cleanupErr
}

// fakeGuard — тестовая блокировка мутаций по хешу.
type fakeGuard struct {
	lockErr  error
	locked   []string
	released int
}

func (g *fakeGuard) Lock(_ context.Context, hash string) (func(), error) {
	if g.lockErr != nil {
		return nil, g.lockErr
	}
	g.locked = append(g.locked, hash)
	return func() { g.released++ }, nil
}

type serviceFixture struct {
	repo     *fakeRepo
	torrents *fakeTorrents
	cleanup  *fakeCleanup
	guard    *fakeGuard
	service  *Service
}

func newFixture(completed map[string]*domain.CompletedEnrichment) *serviceFixture {
	repo := &fakeRepo{
		lists: map[domain.DownloadCategory][]domain.HistorySummary{
			domain.CategorySerial: {
				{HistorySummaryData: domain.HistorySummaryData{Title: "Serial"}, Key: domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s1"}, Revision: "rev-s1"},
			},
			domain.CategoryKino: {
				{HistorySummaryData: domain.HistorySummaryData{Title: "Kino"}, Key: domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k1"}, Revision: "rev-k1"},
			},
			domain.CategoryAnime: {
				{HistorySummaryData: domain.HistorySummaryData{Title: "Flat", Strategy: domain.StrategyFlatRename}, Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"}, Revision: "rev-a1"},
				{HistorySummaryData: domain.HistorySummaryData{Title: "Remux", Strategy: domain.StrategyRemux}, Key: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"}, Revision: "rev-a2"},
			},
		},
		completed: completed,
		getErr:    map[string]error{},
		removeErr: map[string]error{},
	}
	torrents := &fakeTorrents{views: map[string]domain.HistoryTorrentView{}, inspectErr: map[string]error{}, deleteErr: map[string]error{}, tagErr: map[string]error{}}
	cleanup := &fakeCleanup{stepsByRoot: map[string][]domain.HistoryStep{}}
	guard := &fakeGuard{}
	svc, err := NewService(repo, torrents, cleanup, guard, nil)
	if err != nil {
		panic(err)
	}
	return &serviceFixture{repo: repo, torrents: torrents, cleanup: cleanup, guard: guard, service: svc}
}

func completedAt() time.Time {
	return time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
}

// remuxEnrichment — завершённая переупаковка: результаты в медиатеке, .ignore в каталоге загрузки.
func remuxEnrichment() *domain.CompletedEnrichment {
	fact := domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      "rev-a2",
		CompletedAt:   completedAt(),
		Category:      "ani-raw",
		Tag:           "zamazano",
		TagOutcome:    domain.RemuxTagAssigned,
		Steps:         []string{"renamed episodes", "remuxed 2 episodes"},
		SourcePath:    "/dl/anime/frieren",
		TargetPath:    "/media/anime/frieren",
		Summary: domain.HistorySummaryData{
			Title:           "Sousou no Frieren",
			Strategy:        domain.StrategyRemux,
			Category:        "ani-raw",
			RemuxTag:        "zamazano",
			TagAssigned:     true,
			BasePath:        "/media/anime/frieren",
			EpisodeCount:    2,
			FirstTargetName: "S01E01.mkv",
			LastTargetName:  "S01E02.mkv",
			HasPoster:       true,
		},
		Renames: []domain.HistoryRename{{SourceName: "ep01.mkv", TargetName: "S01E01.mkv"}},
		Files: []domain.HistoryFactFile{
			{
				Kind:       domain.ArtifactRemuxEpisode,
				Path:       "/media/anime/frieren/S01E01.mkv",
				SourcePath: "/dl/anime/frieren/ep01.mkv",
				Identity:   domain.FileIdentity{Size: 100, ModTimeUnixNano: 111},
			},
			{
				Kind:     domain.ArtifactIgnoreFile,
				Path:     "/dl/anime/frieren/.ignore",
				Identity: domain.FileIdentity{Size: 1, ModTimeUnixNano: 222},
			},
		},
		Scopes: []domain.HistoryScope{
			{Root: "/dl/anime/frieren", PrivateDirs: []string{"/dl/anime/frieren"}},
			{Root: "/media/anime/frieren", MediaRoot: "/media/anime/frieren"},
		},
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"}
	summary := domain.HistorySummary{
		HistorySummaryData: fact.Summary,
		Key:                key,
		TorrentHash:        "hash-a2",
		Revision:           fact.Revision,
		CompletedAt:        fact.CompletedAt,
	}
	return &domain.CompletedEnrichment{
		Summary: summary,
		Fact:    fact,
		Artifacts: []domain.ExternalArtifact{
			{
				ContentType: domain.CategoryAnime,
				TorrentHash: "hash-a2",
				Kind:        domain.ArtifactRemuxEpisode,
				FilePath:    "/media/anime/frieren/S01E01.mkv",
				SourcePath:  "/dl/anime/frieren/ep01.mkv",
				Identity:    domain.FileIdentity{Size: 100, ModTimeUnixNano: 111},
			},
			{
				ContentType: domain.CategoryAnime,
				TorrentHash: "hash-a2",
				Kind:        domain.ArtifactIgnoreFile,
				FilePath:    "/dl/anime/frieren/.ignore",
				Identity:    domain.FileIdentity{Size: 1, ModTimeUnixNano: 222},
			},
		},
	}
}

// flatRenameEnrichment — завершённый flat-rename без результатов переупаковки.
func flatRenameEnrichment() *domain.CompletedEnrichment {
	fact := domain.EnrichmentFact{
		ReportVersion: domain.HistoryReportVersion,
		Revision:      "rev-a1",
		CompletedAt:   completedAt(),
		Category:      "ani-raw",
		SourcePath:    "/dl/anime/flat",
		TargetPath:    "/dl/anime/flat",
		Summary: domain.HistorySummaryData{
			Title:        "Flat",
			Strategy:     domain.StrategyFlatRename,
			Category:     "ani-raw",
			BasePath:     "/dl/anime/flat",
			EpisodeCount: 1,
			HasNFO:       true,
		},
		Files: []domain.HistoryFactFile{
			{Kind: domain.ArtifactIgnoreFile, Path: "/dl/anime/flat/.ignore", Identity: domain.FileIdentity{Size: 1, ModTimeUnixNano: 333}},
			{Kind: domain.ArtifactNFOFile, Path: "/dl/anime/flat/tvshow.nfo", Identity: domain.FileIdentity{Size: 50, ModTimeUnixNano: 444}},
		},
		Scopes: []domain.HistoryScope{{Root: "/dl/anime/flat", PrivateDirs: []string{"/dl/anime/flat"}}},
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a1"}
	summary := domain.HistorySummary{
		HistorySummaryData: fact.Summary,
		Key:                key,
		TorrentHash:        "hash-a1",
		Revision:           fact.Revision,
		CompletedAt:        fact.CompletedAt,
	}
	return &domain.CompletedEnrichment{
		Summary: summary,
		Fact:    fact,
		Artifacts: []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "hash-a1", Kind: domain.ArtifactIgnoreFile, FilePath: "/dl/anime/flat/.ignore", Identity: domain.FileIdentity{Size: 1, ModTimeUnixNano: 333}},
			{ContentType: domain.CategoryAnime, TorrentHash: "hash-a1", Kind: domain.ArtifactNFOFile, FilePath: "/dl/anime/flat/tvshow.nfo", Identity: domain.FileIdentity{Size: 50, ModTimeUnixNano: 444}},
		},
	}
}

func TestListSeparatesContentKinds(t *testing.T) {
	f := newFixture(nil)

	serials, err := f.service.List(context.Background(), domain.CategorySerial)
	require.NoError(t, err)
	require.Len(t, serials, 1)
	require.Equal(t, domain.CategorySerial, serials[0].Key.ContentType)
	require.Equal(t, "s1", serials[0].Key.ID)

	kino, err := f.service.List(context.Background(), domain.CategoryKino)
	require.NoError(t, err)
	require.Len(t, kino, 1)

	anime, err := f.service.List(context.Background(), domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, anime, 2)
	require.Equal(t, domain.StrategyFlatRename, anime[0].Strategy)
	require.Equal(t, domain.StrategyRemux, anime[1].Strategy)

	_, err = f.service.List(context.Background(), domain.DownloadCategory("other"))
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)
}

func TestDetailReturnsRequestedEntry(t *testing.T) {
	f := newFixture(map[string]*domain.CompletedEnrichment{"anime/a2": remuxEnrichment()})

	summary, err := f.service.Detail(context.Background(), domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"})
	require.NoError(t, err)
	require.Equal(t, "a2", summary.Key.ID)
	require.Equal(t, "hash-a2", summary.TorrentHash)
	require.Equal(t, domain.HistoryRevision("rev-a2"), summary.Revision)
}

func TestDetailNotFoundAndInvalidKey(t *testing.T) {
	f := newFixture(nil)

	_, err := f.service.Detail(context.Background(), domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "missing"})
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)

	_, err = f.service.Detail(context.Background(), domain.HistoryKey{ContentType: "phone", ID: "a2"})
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)

	_, err = f.service.Detail(context.Background(), domain.HistoryKey{ContentType: domain.CategoryAnime})
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)
}

func TestReportBuildsVersionedReportWithoutSecrets(t *testing.T) {
	f := newFixture(map[string]*domain.CompletedEnrichment{"anime/a2": remuxEnrichment()})

	report, err := f.service.Report(context.Background(), domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"})
	require.NoError(t, err)
	require.Equal(t, domain.HistoryReportVersion, report.Version)
	require.NoError(t, report.Validate())
	require.Equal(t, "anime/a2", report.Key.String())
	require.Equal(t, "hash-a2", report.TorrentHash)
	require.Equal(t, domain.StrategyRemux, report.Strategy)
	require.Equal(t, "zamazano", report.Tag)
	require.Equal(t, domain.RemuxTagAssigned, report.TagOutcome)
	require.Len(t, report.Renames, 1)
	require.Len(t, report.Files, 2)
	require.Equal(t, "/media/anime/frieren/S01E01.mkv", report.Files[0].Path)
	require.Equal(t, "/dl/anime/frieren/ep01.mkv", report.Files[0].SourcePath)
	require.Equal(t, int64(100), report.Files[0].Size)
	require.Len(t, report.Sources, 1)
	require.Equal(t, "/dl/anime/frieren/ep01.mkv", report.Sources[0].Path)
	require.Equal(t, completedAt(), report.CompletedAt)

	// Отчёт сериализуется без посторонних полей: ни плана, ни учётных данных подключения.
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	for _, forbidden := range []string{"plan", "plan_json", "password", "username", "cookie", "address", "credentials"} {
		require.NotContains(t, fields, forbidden)
	}
	require.Contains(t, fields, "files")
	require.Contains(t, fields, "renames")
	require.Contains(t, fields, "steps")
}

func TestReportRejectsCorruptedFact(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "bad"}
	corrupted := &domain.CompletedEnrichment{}
	f := newFixture(map[string]*domain.CompletedEnrichment{key.String(): corrupted})

	_, err := f.service.Report(context.Background(), key)
	require.ErrorIs(t, err, domain.ErrHistoryReportCorrupted)
}

func TestReportRejectsUnsupportedAndZeroVersion(t *testing.T) {
	cases := []struct {
		name    string
		version int
	}{
		{name: "zero", version: 0},
		{name: "unknown", version: 99},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agg := remuxEnrichment()
			agg.Fact.ReportVersion = tc.version
			key := agg.Summary.Key
			f := newFixture(map[string]*domain.CompletedEnrichment{key.String(): agg})

			_, err := f.service.Report(context.Background(), key)
			require.ErrorIs(t, err, domain.ErrHistoryReportVersionUnsupported)
			require.NotErrorIs(t, err, domain.ErrHistoryReportCorrupted)
		})
	}
}

func TestReportIncludesArtifactsOnlyEntriesWithoutDuplicates(t *testing.T) {
	agg := remuxEnrichment()
	// В Fact.Files оставляем только .ignore, а основной MKV есть только в agg.Artifacts.
	agg.Fact.Files = []domain.HistoryFactFile{
		{
			Kind:     domain.ArtifactIgnoreFile,
			Path:     "/dl/anime/frieren/.ignore",
			Identity: domain.FileIdentity{Size: 1, ModTimeUnixNano: 222},
		},
		{
			Kind:       domain.ArtifactPosterFile,
			Path:       "/media/anime/frieren/poster.jpg",
			SourcePath: "/dl/anime/frieren/cover.jpg",
			Identity:   domain.FileIdentity{Size: 55, ModTimeUnixNano: 333},
		},
	}
	f := newFixture(map[string]*domain.CompletedEnrichment{agg.Summary.Key.String(): agg})

	report, err := f.service.Report(context.Background(), agg.Summary.Key)
	require.NoError(t, err)
	require.Len(t, report.Files, 3)

	paths := make([]string, 0, len(report.Files))
	for i := range report.Files {
		paths = append(paths, report.Files[i].Path)
	}
	require.Contains(t, paths, "/media/anime/frieren/S01E01.mkv")
	require.Contains(t, paths, "/dl/anime/frieren/.ignore")
	require.Contains(t, paths, "/media/anime/frieren/poster.jpg")

	sourcePaths := make([]string, 0, len(report.Sources))
	for i := range report.Sources {
		sourcePaths = append(sourcePaths, report.Sources[i].Path)
	}
	require.Len(t, report.Sources, 2)
	require.Contains(t, sourcePaths, "/dl/anime/frieren/ep01.mkv")
	require.Contains(t, sourcePaths, "/dl/anime/frieren/cover.jpg")
}

func TestConfirmationProvidesRevisionAndSummary(t *testing.T) {
	f := newFixture(map[string]*domain.CompletedEnrichment{"anime/a2": remuxEnrichment()})

	confirm, err := f.service.Confirmation(
		context.Background(),
		domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"},
		domain.HistoryActionDeleteRemuxFiles,
	)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryRevision("rev-a2"), confirm.Revision)
	require.Equal(t, domain.HistoryActionDeleteRemuxFiles, confirm.Action)
	require.Equal(t, "a2", confirm.Summary.Key.ID)
	require.Equal(t, domain.StrategyRemux, confirm.Summary.Strategy)
}

func TestConfirmationRejectsInvalidActionAndKey(t *testing.T) {
	f := newFixture(map[string]*domain.CompletedEnrichment{"anime/a2": remuxEnrichment()})

	_, err := f.service.Confirmation(
		context.Background(),
		domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a2"},
		domain.HistoryAction("purge"),
	)
	require.ErrorIs(t, err, domain.ErrHistoryActionNotAllowed)

	_, err = f.service.Confirmation(
		context.Background(),
		domain.HistoryKey{ContentType: "phone", ID: "a2"},
		domain.HistoryActionForget,
	)
	require.ErrorIs(t, err, domain.ErrHistoryInvalidRequest)
}

func TestConfirmationRejectsRemuxOnlyForNonRemuxEntries(t *testing.T) {
	f := newFixture(map[string]*domain.CompletedEnrichment{
		"anime/a1": flatRenameEnrichment(),
		"kino/k1": {
			Summary: domain.HistorySummary{
				HistorySummaryData: domain.HistorySummaryData{Title: "Kino"},
				Key:                domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k1"},
				TorrentHash:        "hash-k1",
				Revision:           "rev-k1",
			},
			Fact: domain.EnrichmentFact{Revision: "rev-k1"},
		},
	})

	for _, key := range []domain.HistoryKey{
		{ContentType: domain.CategoryAnime, ID: "a1"},
		{ContentType: domain.CategoryKino, ID: "k1"},
	} {
		_, err := f.service.Confirmation(context.Background(), key, domain.HistoryActionDeleteRemuxFiles)
		require.ErrorIs(t, err, domain.ErrHistoryActionNotAllowed)
	}
}

func TestConfirmationNotFound(t *testing.T) {
	f := newFixture(nil)

	_, err := f.service.Confirmation(
		context.Background(),
		domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "missing"},
		domain.HistoryActionForget,
	)
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)
}

func TestDetailRejectsNilAggregateFromRepository(t *testing.T) {
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "nil-agg"}
	f := newFixture(map[string]*domain.CompletedEnrichment{key.String(): nil})

	_, err := f.service.Detail(context.Background(), key)
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)
}
