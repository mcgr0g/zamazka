package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	"zamazka/internal/app/qbadapter"
	"zamazka/internal/domain"
	"zamazka/internal/infra/db"
	"zamazka/internal/infra/historyfs"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/mediaparse"
	"zamazka/internal/syncguard"
	"zamazka/internal/usecase/animeprocessing"
	"zamazka/internal/usecase/applyprocessing"
	"zamazka/internal/usecase/downloads"
	"zamazka/internal/usecase/redownload"
	"zamazka/internal/web"
)

const (
	rdE2EAppVersion        = "v9.8.7-redownload-browser"
	rdE2ESeriesPending     = "sonarr"
	rdE2ESeriesEnriched    = "series"
	rdE2EMoviePending      = "radarr"
	rdE2EMovieEnriched     = "movie"
	rdE2EAnimePending      = "ani-raw"
	rdE2EAnimeEnriched     = "ani-ready"
	rdE2ERemuxTag          = "zamazano"
	rdE2EStateUploading    = "uploading"
	rdE2ESerialPattern     = "%t.S%sE%e.%*"
	rdE2EContentTypeJSON   = "application/json"
	rdE2ETorrentsFilesPath = "/api/v2/torrents/files"
	rdE2EDeletePath        = e2eBasePath + "/downloads/delete"
	rdE2EDownloadsPath     = e2eBasePath + "/downloads"
	rdE2EParserVersion     = "redownload/v1"
	rdE2EConfigVersion     = "test-config/v1"
	rdE2EBufSize           = 2048

	rdBrowserSeriesPending  = "e2e-series-pending"
	rdBrowserSeriesEnriched = "e2e-series-enriched"
	rdBrowserOldID          = "rd-browser-serial-1"
	rdBrowserOldHash        = "rd-browser-old-hash"
	rdBrowserNewHash        = "rd-browser-new-hash"
	rdBrowserRegularHash    = "rd-browser-regular-hash"
	rdBrowserManualHash     = "rd-browser-manual-target"
	rdBrowserSeriesTitle    = "Severance"
	rdBrowserManualFile     = "Manual.Only.S01E01.mkv"
)

var rdE2EEBMLHeader = []byte{0x1A, 0x45, 0xDF, 0xA3}

type rdE2EQBStub struct {
	mu          sync.Mutex
	downloads   []qbtypes.Download
	filesByHash map[string][]qbtypes.File
	categories  map[string]qbtypes.Category

	renameCalls      []string
	setCategoryCalls []string
	deleteCalls      []string
	tagCalls         []string
}

func newRDE2EQBStub(categories map[string]qbtypes.Category) *rdE2EQBStub {
	return &rdE2EQBStub{
		filesByHash: make(map[string][]qbtypes.File),
		categories:  categories,
	}
}

func (*rdE2EQBStub) Login(context.Context) error { return nil }

func (s *rdE2EQBStub) GetDownloads(_ context.Context, category string) ([]qbtypes.Download, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cat := strings.TrimSpace(category)
	out := make([]qbtypes.Download, 0, len(s.downloads))
	for i := range s.downloads {
		if cat == "" || s.downloads[i].Category == cat {
			out = append(out, s.downloads[i])
		}
	}
	return out, nil
}

func (s *rdE2EQBStub) GetDownloadsByHashes(_ context.Context, hashes []string) ([]qbtypes.Download, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wanted := make(map[string]struct{}, len(hashes))
	for _, h := range hashes {
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			wanted[trimmed] = struct{}{}
		}
	}
	out := make([]qbtypes.Download, 0, len(wanted))
	for i := range s.downloads {
		if _, ok := wanted[s.downloads[i].Hash]; ok {
			out = append(out, s.downloads[i])
		}
	}
	return out, nil
}

func (s *rdE2EQBStub) GetFiles(_ context.Context, hash string) ([]qbtypes.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, ok := s.filesByHash[strings.TrimSpace(hash)]
	if !ok {
		return nil, &qbtypes.APIStatusError{Operation: "get files", StatusCode: http.StatusNotFound, Body: "not found"}
	}
	return append([]qbtypes.File(nil), files...), nil
}

func (*rdE2EQBStub) GetProperties(context.Context, string) (*qbtypes.Properties, error) {
	return &qbtypes.Properties{}, nil
}

func (s *rdE2EQBStub) GetCategories(context.Context) (map[string]qbtypes.Category, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]qbtypes.Category, len(s.categories))
	for k, v := range s.categories {
		out[k] = v
	}
	return out, nil
}

func (s *rdE2EQBStub) Delete(_ context.Context, hash string, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteCalls = append(s.deleteCalls, hash)
	filtered := make([]qbtypes.Download, 0, len(s.downloads))
	for i := range s.downloads {
		if s.downloads[i].Hash != hash {
			filtered = append(filtered, s.downloads[i])
		}
	}
	s.downloads = filtered
	delete(s.filesByHash, hash)
	return nil
}

func (s *rdE2EQBStub) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renameCalls = append(s.renameCalls, hash+":"+oldPath+"->"+newPath)
	files := s.filesByHash[hash]
	for i := range files {
		if files[i].Name == oldPath {
			files[i].Name = newPath
		}
	}
	s.filesByHash[hash] = files
	return nil
}

func (s *rdE2EQBStub) SetCategory(_ context.Context, hash, category string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setCategoryCalls = append(s.setCategoryCalls, hash+"->"+category)
	catPath := s.categories[category].SavePath
	for i := range s.downloads {
		if s.downloads[i].Hash == hash {
			s.downloads[i].Category = category
			if catPath != "" {
				s.downloads[i].SavePath = catPath
			}
		}
	}
	return nil
}

func (*rdE2EQBStub) CreateTags(context.Context, []string) error { return nil }

func splitRDE2ETags(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (s *rdE2EQBStub) AddTags(_ context.Context, hash string, tags []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tagCalls = append(s.tagCalls, hash+":"+strings.Join(tags, ","))
	for i := range s.downloads {
		if s.downloads[i].Hash == hash {
			existing := splitRDE2ETags(s.downloads[i].Tags)
			existing = append(existing, tags...)
			s.downloads[i].Tags = strings.Join(existing, ", ")
		}
	}
	return nil
}

func (*rdE2EQBStub) RemoveTags(context.Context, string, []string) error { return nil }

func (s *rdE2EQBStub) snapshotCalls() (renames, setCats, deletes, tags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.renameCalls...),
		append([]string(nil), s.setCategoryCalls...),
		append([]string(nil), s.deleteCalls...),
		append([]string(nil), s.tagCalls...)
}

type rdE2ERemuxRunner struct {
	mu           sync.Mutex
	builtTargets []string
}

func (*rdE2ERemuxRunner) CheckAvailable() error { return nil }

//nolint:gocritic // hugeParam: тестовый двойник реализует контракт animeprocessing.RemuxRunner
func (r *rdE2ERemuxRunner) RemuxEpisode(_ context.Context, in animeprocessing.RemuxEpisodeInput) (animeprocessing.RemuxEpisodeOutput, error) {
	r.mu.Lock()
	r.builtTargets = append(r.builtTargets, in.TargetName)
	r.mu.Unlock()

	finalPath := filepath.Join(in.TargetDir, in.TargetName)
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o750); err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	data := makeRDE2EMKVBytes("rebuilt:" + in.TargetName)
	if err := os.WriteFile(finalPath, data, 0o600); err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	return animeprocessing.RemuxEpisodeOutput{FinalPath: finalPath, FileSize: int64(len(data))}, nil
}

func (r *rdE2ERemuxRunner) targets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.builtTargets...)
}

type rdE2EDiskChecker struct{}

func (rdE2EDiskChecker) CheckTargetSpace(context.Context, string, uint64, uint64) error {
	return nil
}

type rdE2EHarness struct {
	store          *db.Store
	repo           *db.Repository
	qb             *rdE2EQBStub
	remuxRunner    *rdE2ERemuxRunner
	animeProcSvc   *animeprocessing.Service
	applySvc       *applyprocessing.Service
	downloadsSvc   *downloads.Service
	redownloadSvc  *redownload.Service
	seriesPending  string
	seriesEnriched string
	moviePending   string
	movieEnriched  string
	animePending   string
	animeEnriched  string
}

func newRDE2EHarness(t *testing.T, strategy domain.RedownloadStrategy, dirs map[string]string) *rdE2EHarness {
	t.Helper()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(t.TempDir(), discardLogger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	repo := db.NewRepository(store, discardLogger)

	cats := map[string]qbtypes.Category{
		rdE2ESeriesPending:  {Name: rdE2ESeriesPending, SavePath: dirs[rdE2ESeriesPending]},
		rdE2ESeriesEnriched: {Name: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched]},
		rdE2EMoviePending:   {Name: rdE2EMoviePending, SavePath: dirs[rdE2EMoviePending]},
		rdE2EMovieEnriched:  {Name: rdE2EMovieEnriched, SavePath: dirs[rdE2EMovieEnriched]},
		rdE2EAnimePending:   {Name: rdE2EAnimePending, SavePath: dirs[rdE2EAnimePending]},
		rdE2EAnimeEnriched:  {Name: rdE2EAnimeEnriched, SavePath: dirs[rdE2EAnimeEnriched]},
	}
	qb := newRDE2EQBStub(cats)
	guard := syncguard.New()
	cleaner := historyfs.New()
	mkvChecker := remuxer.NewMKVChecker()
	runner := &rdE2ERemuxRunner{}

	ext := mediaparse.MediaExtensions{
		Video:     []string{"mkv", "mp4"},
		Audio:     []string{"mka"},
		Subtitles: []string{"ass", "srt"},
	}
	movieParser := mediaparse.NewMovieParser([]mediaparse.ParseStrategy{
		{Name: "movie-year", FilePattern: "%t (%y)"},
	}, ext)
	seriesParser := mediaparse.NewSeriesParser([]mediaparse.ParseStrategy{
		{Name: "serial-dots", FilePattern: rdE2ESerialPattern},
	}, ext)
	animeParser := mediaparse.NewAnimeParser([]mediaparse.ParseStrategy{
		{Name: "anime-dash", FilePattern: "%t - %e %*"},
	}, ext, mediaparse.DefaultAnimeExtrasRules())

	animeProcSvc := animeprocessing.NewService(
		t.Context(),
		qbadapter.NewAnimeProcessing(qb),
		repo,
		runner,
		mkvChecker,
		rdE2EDiskChecker{},
		animeprocessing.Options{
			PendingCategory:  rdE2EAnimePending,
			EnrichedCategory: rdE2EAnimeEnriched,
			DefaultStrategy:  domain.StrategyFlatRename,
			RemuxTag:         rdE2ERemuxTag,
		},
		discardLogger,
	)
	animeProcSvc.SetScopeCapturer(cleaner)
	animeProcSvc.SetScopeCleaner(cleaner)
	animeProcSvc.SetRemuxStageChecker(qbadapter.NewRemuxStageChecker(cleaner, mkvChecker))
	animeProcSvc.SetMutationGuard(guard)
	t.Cleanup(animeProcSvc.Wait)

	applySvc := applyprocessing.NewService(
		qbadapter.NewApply(qb),
		repo,
		animeProcSvc,
		applyprocessing.Options{
			MoviePendingCategory:   rdE2EMoviePending,
			MovieEnrichedCategory:  rdE2EMovieEnriched,
			SeriesPendingCategory:  rdE2ESeriesPending,
			SeriesEnrichedCategory: rdE2ESeriesEnriched,
			MoveWaitTimeout:        time.Second,
			MovePollInterval:       5 * time.Millisecond,
		},
		discardLogger,
	)
	applySvc.SetMutationGuard(guard)
	applySvc.SetScopeCleaner(cleaner)

	downloadsSvc := downloads.NewService(
		qbadapter.NewDownloads(qb),
		repo,
		downloads.Options{
			Categories: downloads.Categories{
				SeriesPending:  rdE2ESeriesPending,
				SeriesEnriched: rdE2ESeriesEnriched,
				MoviePending:   rdE2EMoviePending,
				MovieEnriched:  rdE2EMovieEnriched,
				AnimePending:   rdE2EAnimePending,
				AnimeEnriched:  rdE2EAnimeEnriched,
			},
			RemuxTag: rdE2ERemuxTag,
		},
	)
	downloadsSvc.SetMutationGuard(guard)
	downloadsSvc.SetScopeCleaner(cleaner)

	redownloadSvc := redownload.NewService(
		qbadapter.NewRedownload(qb),
		repo,
		qbadapter.NewApplyRedownload(applySvc),
		mkvChecker,
		redownload.Parsers{
			Movie:  movieParser,
			Series: seriesParser,
			Anime:  animeParser,
		},
		&redownload.Options{
			Strategy:        strategy,
			ScanIntervalMin: 5,
			Categories: redownload.Categories{
				SeriesPending:  rdE2ESeriesPending,
				SeriesEnriched: rdE2ESeriesEnriched,
				MoviePending:   rdE2EMoviePending,
				MovieEnriched:  rdE2EMovieEnriched,
				AnimePending:   rdE2EAnimePending,
				AnimeEnriched:  rdE2EAnimeEnriched,
			},
			RemuxTag:      rdE2ERemuxTag,
			ParserVersion: rdE2EParserVersion,
			ConfigVersion: rdE2EConfigVersion,
		},
		discardLogger,
	)
	downloadsSvc.SetTargetRedownloadChecker(redownloadSvc.IsTargetRedownload)

	return &rdE2EHarness{
		store:          store,
		repo:           repo,
		qb:             qb,
		remuxRunner:    runner,
		animeProcSvc:   animeProcSvc,
		applySvc:       applySvc,
		downloadsSvc:   downloadsSvc,
		redownloadSvc:  redownloadSvc,
		seriesPending:  rdE2ESeriesPending,
		seriesEnriched: rdE2ESeriesEnriched,
		moviePending:   rdE2EMoviePending,
		movieEnriched:  rdE2EMovieEnriched,
		animePending:   rdE2EAnimePending,
		animeEnriched:  rdE2EAnimeEnriched,
	}
}

func makeRDE2EMKVBytes(marker string) []byte {
	buf := make([]byte, rdE2EBufSize)
	copy(buf, rdE2EEBMLHeader)
	copy(buf[len(rdE2EEBMLHeader):], marker)
	return buf
}

func makeRDE2EDirs(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		rdE2ESeriesPending:  t.TempDir(),
		rdE2ESeriesEnriched: t.TempDir(),
		rdE2EMoviePending:   t.TempDir(),
		rdE2EMovieEnriched:  t.TempDir(),
		rdE2EAnimePending:   t.TempDir(),
		rdE2EAnimeEnriched:  t.TempDir(),
	}
}

func seedRDE2ESerial(
	t *testing.T,
	repo *db.Repository,
	id, hash, title, sourcePath, savePath string,
	orphaned bool,
	snapFiles []domain.InputSnapshotFile,
	factFiles []domain.HistoryFactFile,
	scopes []domain.HistoryScope,
) domain.HistoryKey {
	t.Helper()
	snap := domain.BuildInputSnapshot(hash, snapFiles, rdE2EParserVersion, rdE2EConfigVersion)
	planBytes, err := json.Marshal(domain.SeriesRenamePlan{
		TorrentHash:    hash,
		Title:          title,
		Season:         "1",
		SeasonCode:     "S01",
		Mode:           domain.ModeManual,
		MatchedPattern: rdE2ESerialPattern,
		Snapshot:       snap,
	})
	require.NoError(t, err)

	fact := &domain.EnrichmentFact{
		CompletedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
		Category:    rdE2ESeriesEnriched,
		Steps:       []string{"rename files"},
		SourcePath:  sourcePath,
		Summary: domain.HistorySummaryData{
			Title:    title,
			Subtitle: "S01",
			BasePath: savePath,
			HasNFO:   len(factFiles) > 0,
		},
		Files:  factFiles,
		Scopes: scopes,
	}
	key, err := repo.SaveCompletedSerial(t.Context(), &domain.Serial{
		ID:            id,
		TorrentHash:   hash,
		Title:         title,
		CustomPattern: rdE2ESerialPattern,
		Mode:          "manual",
		Applied:       true,
		Orphaned:      orphaned,
		SavePath:      savePath,
		PlanJSON:      string(planBytes),
		PlanDigest:    domain.ComputePlanDigest(planBytes),
	}, fact)
	require.NoError(t, err)
	return key
}

func seedRDE2EMovie(
	t *testing.T,
	repo *db.Repository,
	id, hash, title, year, sourcePath, savePath string,
	snapFiles []domain.InputSnapshotFile,
) domain.HistoryKey {
	t.Helper()
	snap := domain.BuildInputSnapshot(hash, snapFiles, rdE2EParserVersion, rdE2EConfigVersion)
	planBytes, err := json.Marshal(domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: snapFiles[0].Path,
		Title:          title,
		Year:           year,
		Mode:           domain.ModeManual,
		MatchedPattern: "%t (%y)",
		Snapshot:       snap,
	})
	require.NoError(t, err)

	key, err := repo.SaveCompletedKino(t.Context(), &domain.Kino{
		ID:            id,
		TorrentHash:   hash,
		Title:         title,
		Year:          year,
		CustomPattern: "%t (%y)",
		Mode:          "manual",
		Applied:       true,
		SavePath:      savePath,
		PlanJSON:      string(planBytes),
		PlanDigest:    domain.ComputePlanDigest(planBytes),
	}, &domain.EnrichmentFact{
		CompletedAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC),
		Category:    rdE2EMovieEnriched,
		Steps:       []string{"rename files"},
		SourcePath:  sourcePath,
		Summary:     domain.HistorySummaryData{Title: title, Subtitle: year, BasePath: savePath},
	})
	require.NoError(t, err)
	return key
}

func TestRedownloadIntegrationSerialOrphanAndNonOrphanUpdate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		orphaned bool
	}{
		{name: "orphaned_true_resets_orphan_and_updates_same_id", orphaned: true},
		{name: "orphaned_false_updates_without_orphan_scanner", orphaned: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := makeRDE2EDirs(t)
			h := newRDE2EHarness(t, domain.RedownloadManual, dirs)
			ctx := t.Context()

			seedRDE2ESerial(t, h.repo, "rd-serial-1", "old-s-hash-1", "Severance",
				dirs[rdE2ESeriesPending], dirs[rdE2ESeriesEnriched], tc.orphaned,
				[]domain.InputSnapshotFile{
					{Path: "Severance.S01E01.1080p.mkv", Size: 1000},
					{Path: "Severance.S01E02.1080p.mkv", Size: 1000},
				}, nil, nil)

			h.qb.downloads = []qbtypes.Download{{
				Hash: "new-s-hash-2", Name: "Severance S01", Category: rdE2ESeriesPending,
				SavePath: dirs[rdE2ESeriesPending], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 3, Size: 3000,
			}}
			h.qb.filesByHash["new-s-hash-2"] = []qbtypes.File{
				{Name: "Severance.S01E01.1080p.mkv", Size: 1000},
				{Name: "Severance.S01E02.1080p.mkv", Size: 1000},
				{Name: "Severance.S01E03.1080p.mkv", Size: 1000},
			}

			eval, err := h.redownloadSvc.Inspect(ctx, domain.CategorySerial, "new-s-hash-2")
			require.NoError(t, err)
			require.Equal(t, domain.RedownloadStatusReady, eval.Status)

			outcome, err := h.redownloadSvc.Apply(ctx, &domain.RedownloadApplyRequest{
				ContentType:      domain.CategorySerial,
				TorrentHash:      "new-s-hash-2",
				OldID:            "rd-serial-1",
				OldHash:          "old-s-hash-1",
				ExpectedRevision: eval.Candidate.Revision,
			})
			require.NoError(t, err)
			require.NotNil(t, outcome.ApplyResult)

			renames, setCats, _, _ := h.qb.snapshotCalls()
			require.Len(t, renames, 3)
			require.Equal(t, []string{"new-s-hash-2->" + rdE2ESeriesEnriched}, setCats)

			completed, err := h.repo.ListCompleted(ctx, domain.CategorySerial)
			require.NoError(t, err)
			require.Len(t, completed, 1)
			require.Equal(t, "rd-serial-1", completed[0].Key.ID)
			require.Equal(t, "new-s-hash-2", completed[0].TorrentHash)

			row, err := h.repo.GetSerialByHash(ctx, "new-s-hash-2")
			require.NoError(t, err)
			require.False(t, row.Orphaned)
		})
	}
}

func TestRedownloadIntegrationTargetCategoryInPlaceAndStaleArtifacts(t *testing.T) {
	dirs := makeRDE2EDirs(t)
	h := newRDE2EHarness(t, domain.RedownloadManual, dirs)
	ctx := t.Context()

	seriesDir := dirs[rdE2ESeriesEnriched]
	oldFolder := filepath.Join(seriesDir, "Show [1-8]")
	newFolder := filepath.Join(seriesDir, "Show [1-9]")
	require.NoError(t, os.MkdirAll(oldFolder, 0o750))
	require.NoError(t, os.MkdirAll(newFolder, 0o750))

	nfoPath := filepath.Join(oldFolder, "tvshow.nfo")
	posterPath := filepath.Join(oldFolder, "poster.jpg")
	keepMediaPath := filepath.Join(oldFolder, "keep.mkv")
	require.NoError(t, os.WriteFile(nfoPath, []byte("<tvshow/>"), 0o600))
	require.NoError(t, os.WriteFile(posterPath, []byte("poster-bytes"), 0o600))
	require.NoError(t, os.WriteFile(keepMediaPath, []byte("keep-media-payload"), 0o600))

	captureScope := domain.HistoryScope{
		Root: seriesDir,
		Paths: []domain.HistoryPath{
			{Path: nfoPath, Kind: domain.ArtifactNFOFile},
			{Path: posterPath, Kind: domain.ArtifactPosterFile},
		},
		PrivateDirs: []string{oldFolder},
	}
	evidence, err := historyfs.New().Capture(ctx, &captureScope)
	require.NoError(t, err)
	require.Len(t, evidence.Items, 2)

	factFiles := []domain.HistoryFactFile{
		{Kind: domain.ArtifactNFOFile, Path: nfoPath, Identity: evidence.Items[0].Identity},
		{Kind: domain.ArtifactPosterFile, Path: posterPath, Identity: evidence.Items[1].Identity},
	}
	factScopes := []domain.HistoryScope{{
		Root: seriesDir,
		Paths: []domain.HistoryPath{
			{Path: nfoPath, Kind: domain.ArtifactNFOFile, Identity: evidence.Items[0].Identity},
			{Path: posterPath, Kind: domain.ArtifactPosterFile, Identity: evidence.Items[1].Identity},
		},
		PrivateDirs: []string{oldFolder},
	}}

	seedRDE2ESerial(t, h.repo, "rd-target-s1", "old-target-h", "Show",
		seriesDir, seriesDir, false,
		[]domain.InputSnapshotFile{
			{Path: "Show [1-8]/Show.S01E01.mkv", Size: 1000},
			{Path: "Show [1-8]/Show.S01E02.mkv", Size: 1000},
		}, factFiles, factScopes)

	h.qb.downloads = []qbtypes.Download{{
		Hash: "new-target-h", Name: "Show [1-9]", Category: rdE2ESeriesEnriched,
		SavePath: seriesDir, ContentPath: newFolder, Progress: 1.0, State: rdE2EStateUploading, NumFiles: 3, Size: 3000,
	}}
	h.qb.filesByHash["new-target-h"] = []qbtypes.File{
		{Name: "Show [1-9]/Show.S01E01.mkv", Size: 1000},
		{Name: "Show [1-9]/Show.S01E02.mkv", Size: 1000},
		{Name: "Show [1-9]/Show.S01E03.mkv", Size: 1000},
	}

	eval, err := h.redownloadSvc.Inspect(ctx, domain.CategorySerial, "new-target-h")
	require.NoError(t, err)
	require.Equal(t, domain.RedownloadStatusReady, eval.Status)

	_, err = h.redownloadSvc.Apply(ctx, &domain.RedownloadApplyRequest{
		ContentType:      domain.CategorySerial,
		TorrentHash:      "new-target-h",
		OldID:            "rd-target-s1",
		OldHash:          "old-target-h",
		ExpectedRevision: eval.Candidate.Revision,
	})
	require.NoError(t, err)

	renames, setCats, _, _ := h.qb.snapshotCalls()
	require.Empty(t, setCats)
	require.Len(t, renames, 3)

	completed, err := h.repo.ListCompleted(ctx, domain.CategorySerial)
	require.NoError(t, err)
	require.Len(t, completed, 1)
	require.Equal(t, "rd-target-s1", completed[0].Key.ID)
	require.Equal(t, "new-target-h", completed[0].TorrentHash)

	_, err = os.Stat(nfoPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(posterPath)
	require.ErrorIs(t, err, os.ErrNotExist)

	//nolint:gosec // G304: тестовый медиафайл внутри t.TempDir()
	gotMedia, err := os.ReadFile(keepMediaPath)
	require.NoError(t, err)
	require.Equal(t, "keep-media-payload", string(gotMedia))

	arts, err := h.repo.ListExternalArtifacts(ctx, domain.CategorySerial, "new-target-h")
	require.NoError(t, err)
	require.Empty(t, arts)
}

func TestRedownloadIntegrationAnimeRemuxIncrementalAndTargetOverlap(t *testing.T) {
	t.Run("incremental_reuse_skips_unchanged_rebuilds_size_changed_and_new", func(t *testing.T) {
		dirs := makeRDE2EDirs(t)
		h := newRDE2EHarness(t, domain.RedownloadManual, dirs)
		ctx := t.Context()

		rawDir := dirs[rdE2EAnimePending]
		readyDir := dirs[rdE2EAnimeEnriched]
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		require.NoError(t, os.MkdirAll(targetDir, 0o750))

		ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		ep2Target := filepath.Join(targetDir, "Frieren - S01E02.mkv")
		ep1Original := makeRDE2EMKVBytes("episode-1-intact-original")
		ep2Original := makeRDE2EMKVBytes("episode-2-old-original")
		require.NoError(t, os.WriteFile(ep1Target, ep1Original, 0o600))
		require.NoError(t, os.WriteFile(ep2Target, ep2Original, 0o600))

		captureScope := domain.HistoryScope{
			Root: readyDir,
			Paths: []domain.HistoryPath{
				{Path: ep1Target, Kind: domain.ArtifactRemuxEpisode},
				{Path: ep2Target, Kind: domain.ArtifactRemuxEpisode},
			},
			PrivateDirs: []string{targetDir},
		}
		evidence, err := historyfs.New().Capture(ctx, &captureScope)
		require.NoError(t, err)
		require.Len(t, evidence.Items, 2)

		seedRDE2ERemuxAnime(t, h.repo, rawDir, readyDir, targetDir, ep1Target, ep2Target, evidence.Items)
		writeRDE2EAnimeSources(t, rawDir)

		h.qb.downloads = []qbtypes.Download{{
			Hash: "new-anime-hash", Name: "Frieren [1-3]", Category: rdE2EAnimePending,
			SavePath: rawDir, ContentPath: filepath.Join(rawDir, "Frieren [1-3]"),
			Progress: 1.0, State: rdE2EStateUploading, NumFiles: 6, Size: 3500,
		}}
		h.qb.filesByHash["new-anime-hash"] = []qbtypes.File{
			{Name: "Frieren [1-3]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
			{Name: "Frieren [1-3]/Frieren - 02 [1080p].mkv", Size: 1200},
			{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
			{Name: "Frieren [1-3]/Frieren - 03 [1080p].mkv", Size: 1000},
			{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 03 [1080p].mka", Size: 100},
		}

		eval, err := h.redownloadSvc.Inspect(ctx, domain.CategoryAnime, "new-anime-hash")
		require.NoError(t, err)
		require.Equal(t, domain.RedownloadStatusReady, eval.Status)
		require.Equal(t, 1, eval.RemuxReuseCount)
		require.Equal(t, 2, eval.RemuxBuildCount)
		require.Equal(t, 1, eval.RemuxSizeChanged)
		require.Equal(t, 1, eval.RemuxNewEpisodes)

		_, err = h.redownloadSvc.Apply(ctx, &domain.RedownloadApplyRequest{
			ContentType:      domain.CategoryAnime,
			TorrentHash:      "new-anime-hash",
			OldID:            "a-remux-orig",
			OldHash:          "old-anime-hash",
			ExpectedRevision: eval.Candidate.Revision,
		})
		require.NoError(t, err)
		h.animeProcSvc.Wait()

		require.Equal(t, []string{"Frieren - S01E02.mkv", "Frieren - S01E03.mkv"}, h.remuxRunner.targets())
		//nolint:gosec // G304: тестовый файл MKV внутри t.TempDir()
		gotEP1, err := os.ReadFile(ep1Target)
		require.NoError(t, err)
		require.Equal(t, ep1Original, gotEP1)

		completed, err := h.repo.ListCompleted(ctx, domain.CategoryAnime)
		require.NoError(t, err)
		require.Len(t, completed, 1)
		require.Equal(t, "a-remux-orig", completed[0].Key.ID)
		require.Equal(t, "new-anime-hash", completed[0].TorrentHash)

		updatedRow, err := h.repo.GetAnimeByHash(ctx, "new-anime-hash")
		require.NoError(t, err)
		require.False(t, updatedRow.Orphaned)

		_, _, _, tags := h.qb.snapshotCalls()
		require.Contains(t, tags, "new-anime-hash:"+rdE2ERemuxTag)

		var epRows int
		require.NoError(t, h.store.QueryRowContext(ctx, `SELECT COUNT(*) FROM anime_remux_episodes`).Scan(&epRows))
		require.Zero(t, epRows)
	})

	t.Run("blocks_when_source_overlaps_target_category_dir", func(t *testing.T) {
		dirs := makeRDE2EDirs(t)
		h := newRDE2EHarness(t, domain.RedownloadManual, dirs)
		ctx := t.Context()

		rawDir := dirs[rdE2EAnimePending]
		readyDir := dirs[rdE2EAnimeEnriched]
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		seedRDE2ERemuxAnime(t, h.repo, rawDir, readyDir, targetDir,
			filepath.Join(targetDir, "Frieren - S01E01.mkv"),
			filepath.Join(targetDir, "Frieren - S01E02.mkv"),
			[]domain.HistoryPathEvidence{
				{Identity: domain.FileIdentity{Size: rdE2EBufSize, ModTimeUnixNano: 1}},
				{Identity: domain.FileIdentity{Size: rdE2EBufSize, ModTimeUnixNano: 2}},
			})

		h.qb.downloads = []qbtypes.Download{{
			Hash: "overlap-anime-hash", Name: "Frieren [1-3]", Category: rdE2EAnimeEnriched,
			SavePath: readyDir, ContentPath: filepath.Join(readyDir, "Frieren [1-3]"),
			Progress: 1.0, State: rdE2EStateUploading, NumFiles: 4, Size: 2200,
		}}
		h.qb.filesByHash["overlap-anime-hash"] = []qbtypes.File{
			{Name: "Frieren [1-3]/Frieren - 01 [1080p].mkv", Size: 1000},
			{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
			{Name: "Frieren [1-3]/Frieren - 02 [1080p].mkv", Size: 1000},
			{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
		}

		eval, err := h.redownloadSvc.Inspect(ctx, domain.CategoryAnime, "overlap-anime-hash")
		require.NoError(t, err)
		require.Equal(t, domain.RedownloadStatusBlocked, eval.Status)
		require.Equal(t, domain.BlockRemuxTargetOverlap, eval.BlockReason)

		_, err = h.redownloadSvc.Apply(ctx, &domain.RedownloadApplyRequest{
			ContentType: domain.CategoryAnime,
			TorrentHash: "overlap-anime-hash",
		})
		require.ErrorIs(t, err, domain.ErrRedownloadBlocked)
		require.Empty(t, h.remuxRunner.targets())
	})
}

func TestRedownloadIntegrationAnimeRemuxAfterPostActionsRename(t *testing.T) {
	dirs := makeRDE2EDirs(t)
	h := newRDE2EHarness(t, domain.RedownloadManual, dirs)
	ctx := t.Context()

	rawDir := dirs[rdE2EAnimePending]
	readyDir := dirs[rdE2EAnimeEnriched]
	renamedDir := filepath.Join(readyDir, "Sousou no Frieren", "Season 02")
	require.NoError(t, os.MkdirAll(renamedDir, 0o750))

	ep1Target := filepath.Join(renamedDir, "Sousou no Frieren - S02E01.mkv")
	ep2Target := filepath.Join(renamedDir, "Sousou no Frieren - S02E02.mkv")
	ep1Original := makeRDE2EMKVBytes("episode-1-renamed-intact")
	ep2Original := makeRDE2EMKVBytes("episode-2-renamed-old")
	require.NoError(t, os.WriteFile(ep1Target, ep1Original, 0o600))
	require.NoError(t, os.WriteFile(ep2Target, ep2Original, 0o600))

	captureScope := domain.HistoryScope{
		Root: readyDir,
		Paths: []domain.HistoryPath{
			{Path: ep1Target, Kind: domain.ArtifactRemuxEpisode},
			{Path: ep2Target, Kind: domain.ArtifactRemuxEpisode},
		},
		PrivateDirs: []string{renamedDir},
	}
	evidence, err := historyfs.New().Capture(ctx, &captureScope)
	require.NoError(t, err)
	require.Len(t, evidence.Items, 2)

	seedRDE2ERemuxAnimePostRenamed(t, h.repo, rawDir, readyDir, renamedDir, ep1Target, ep2Target, evidence.Items)
	writeRDE2EAnimeSources(t, rawDir)

	h.qb.downloads = []qbtypes.Download{{
		Hash: "new-anime-hash", Name: "Frieren [1-3]", Category: rdE2EAnimePending,
		SavePath: rawDir, ContentPath: filepath.Join(rawDir, "Frieren [1-3]"),
		Progress: 1.0, State: rdE2EStateUploading, NumFiles: 6, Size: 3500,
	}}
	h.qb.filesByHash["new-anime-hash"] = []qbtypes.File{
		{Name: "Frieren [1-3]/Frieren - 01 [1080p].mkv", Size: 1000},
		{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
		{Name: "Frieren [1-3]/Frieren - 02 [1080p].mkv", Size: 1200},
		{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
		{Name: "Frieren [1-3]/Frieren - 03 [1080p].mkv", Size: 1000},
		{Name: "Frieren [1-3]/RUS Sound/StudioBand/Frieren - 03 [1080p].mka", Size: 100},
	}

	eval, err := h.redownloadSvc.Inspect(ctx, domain.CategoryAnime, "new-anime-hash")
	require.NoError(t, err)
	require.Equal(t, domain.RedownloadStatusReady, eval.Status)
	require.Equal(t, 1, eval.RemuxReuseCount)
	require.Equal(t, 2, eval.RemuxBuildCount)
	require.Equal(t, 1, eval.RemuxSizeChanged)
	require.Equal(t, 1, eval.RemuxNewEpisodes)

	_, err = h.redownloadSvc.Apply(ctx, &domain.RedownloadApplyRequest{
		ContentType:      domain.CategoryAnime,
		TorrentHash:      "new-anime-hash",
		OldID:            "a-remux-orig",
		OldHash:          "old-anime-hash",
		ExpectedRevision: eval.Candidate.Revision,
	})
	require.NoError(t, err)
	h.animeProcSvc.Wait()

	require.Equal(t, []string{"Sousou no Frieren - S02E02.mkv", "Sousou no Frieren - S02E03.mkv"}, h.remuxRunner.targets())
	//nolint:gosec // G304: тестовый файл MKV внутри t.TempDir()
	gotEP1, err := os.ReadFile(ep1Target)
	require.NoError(t, err)
	require.Equal(t, ep1Original, gotEP1)

	completed, err := h.repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, completed, 1)
	require.Equal(t, "a-remux-orig", completed[0].Key.ID)
	require.Equal(t, "new-anime-hash", completed[0].TorrentHash)

	var epRows int
	require.NoError(t, h.store.QueryRowContext(ctx, `SELECT COUNT(*) FROM anime_remux_episodes`).Scan(&epRows))
	require.Zero(t, epRows)
}

func seedRDE2ERemuxAnimePostRenamed(
	t *testing.T,
	repo *db.Repository,
	rawDir, readyDir, renamedDir, ep1Target, ep2Target string,
	evidence []domain.HistoryPathEvidence,
) {
	t.Helper()
	const (
		ep1Src = "Frieren [1-2]/Frieren - 01 [1080p].mkv"
		ep2Src = "Frieren [1-2]/Frieren - 02 [1080p].mkv"
	)
	oldSnap := domain.BuildInputSnapshot("old-anime-hash", []domain.InputSnapshotFile{
		{Path: ep1Src, Size: 1000},
		{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
		{Path: ep2Src, Size: 1000},
		{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
	}, rdE2EParserVersion, rdE2EConfigVersion)
	oldPlan := domain.AnimeEnrichmentPlan{
		TorrentHash:            "old-anime-hash",
		Title:                  "Frieren",
		SeasonCode:             "S01",
		Mode:                   domain.ModeManual,
		DefaultStrategy:        domain.StrategyRemux,
		SelectedStrategy:       domain.StrategyRemux,
		MatchedPattern:         "%t - %e %*",
		SelectedVoiceGroups:    []string{"StudioBand"},
		SelectedSubtitleGroups: []string{},
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: ep1Src,
				BaseTargetName: "Frieren - S01E01", RemuxTargetName: "Frieren - S01E01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka"},
				},
			},
			{
				EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: ep2Src,
				BaseTargetName: "Frieren - S01E02", RemuxTargetName: "Frieren - S01E02.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka"},
				},
			},
		},
		Snapshot: oldSnap,
	}
	planBytes, err := json.Marshal(oldPlan)
	require.NoError(t, err)

	row := &domain.Anime{
		ID:               "a-remux-orig",
		TorrentHash:      "old-anime-hash",
		Title:            "Sousou no Frieren",
		Season:           2,
		Strategy:         string(domain.StrategyRemux),
		Mode:             "manual",
		ProcessingStatus: string(domain.StatusCompleted),
		Applied:          true,
		Orphaned:         true,
		SavePath:         rawDir,
		TargetPath:       renamedDir,
		VoiceGroups:      []string{"StudioBand"},
		PlanJSON:         string(planBytes),
		PlanDigest:       domain.ComputePlanDigest(planBytes),
	}
	fact := &domain.EnrichmentFact{
		CompletedAt: time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC),
		Category:    rdE2EAnimeEnriched,
		Steps:       []string{"remux episodes", "post-action rename"},
		SourcePath:  rawDir,
		TargetPath:  renamedDir,
		Summary:     domain.HistorySummaryData{Title: "Sousou no Frieren", Subtitle: "S02", BasePath: renamedDir, EpisodeCount: 2},
		Files: []domain.HistoryFactFile{
			{Kind: domain.ArtifactRemuxEpisode, Path: ep1Target, SourcePath: ep1Src, Identity: evidence[0].Identity},
			{Kind: domain.ArtifactRemuxEpisode, Path: ep2Target, SourcePath: ep2Src, Identity: evidence[1].Identity},
		},
		Scopes: []domain.HistoryScope{{
			Root: readyDir,
			Paths: []domain.HistoryPath{
				{Path: ep1Target, Kind: domain.ArtifactRemuxEpisode, Identity: evidence[0].Identity},
				{Path: ep2Target, Kind: domain.ArtifactRemuxEpisode, Identity: evidence[1].Identity},
			},
			PrivateDirs: []string{renamedDir},
		}},
	}
	artifacts := []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "old-anime-hash", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Target, SourcePath: ep1Src, Identity: evidence[0].Identity},
		{ContentType: domain.CategoryAnime, TorrentHash: "old-anime-hash", Kind: domain.ArtifactRemuxEpisode, FilePath: ep2Target, SourcePath: ep2Src, Identity: evidence[1].Identity},
	}
	_, err = repo.SaveCompletedFlatRename(t.Context(), row, fact, artifacts)
	require.NoError(t, err)
}

func seedRDE2ERemuxAnime(
	t *testing.T,
	repo *db.Repository,
	rawDir, readyDir, targetDir, ep1Target, ep2Target string,
	evidence []domain.HistoryPathEvidence,
) {
	t.Helper()
	oldSnap := domain.BuildInputSnapshot("old-anime-hash", []domain.InputSnapshotFile{
		{Path: "Frieren [1-2]/Frieren - 01 [1080p].mkv", Size: 1000},
		{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka", Size: 100},
		{Path: "Frieren [1-2]/Frieren - 02 [1080p].mkv", Size: 1000},
		{Path: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka", Size: 100},
	}, rdE2EParserVersion, rdE2EConfigVersion)
	oldPlan := domain.AnimeEnrichmentPlan{
		TorrentHash:            "old-anime-hash",
		Title:                  "Frieren",
		SeasonCode:             "S01",
		Mode:                   domain.ModeManual,
		DefaultStrategy:        domain.StrategyRemux,
		SelectedStrategy:       domain.StrategyRemux,
		MatchedPattern:         "%t - %e %*",
		SelectedVoiceGroups:    []string{"StudioBand"},
		SelectedSubtitleGroups: []string{},
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "Frieren [1-2]/Frieren - 01 [1080p].mkv",
				BaseTargetName: "Frieren - S01E01", RemuxTargetName: "Frieren - S01E01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka"},
				},
			},
			{
				EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: "Frieren [1-2]/Frieren - 02 [1080p].mkv",
				BaseTargetName: "Frieren - S01E02", RemuxTargetName: "Frieren - S01E02.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: "Frieren [1-2]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka"},
				},
			},
		},
		Snapshot: oldSnap,
	}
	planBytes, err := json.Marshal(oldPlan)
	require.NoError(t, err)

	row := &domain.Anime{
		ID:               "a-remux-orig",
		TorrentHash:      "old-anime-hash",
		Title:            "Frieren",
		Season:           1,
		Strategy:         string(domain.StrategyRemux),
		Mode:             "manual",
		ProcessingStatus: string(domain.StatusCompleted),
		Applied:          true,
		Orphaned:         true,
		SavePath:         rawDir,
		TargetPath:       targetDir,
		VoiceGroups:      []string{"StudioBand"},
		PlanJSON:         string(planBytes),
		PlanDigest:       domain.ComputePlanDigest(planBytes),
	}
	fact := &domain.EnrichmentFact{
		CompletedAt: time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC),
		Category:    rdE2EAnimeEnriched,
		Steps:       []string{"remux episodes"},
		SourcePath:  rawDir,
		TargetPath:  targetDir,
		Summary:     domain.HistorySummaryData{Title: "Frieren", Subtitle: "S01", BasePath: targetDir, EpisodeCount: 2},
		Files: []domain.HistoryFactFile{
			{Kind: domain.ArtifactRemuxEpisode, Path: ep1Target, Identity: evidence[0].Identity},
			{Kind: domain.ArtifactRemuxEpisode, Path: ep2Target, Identity: evidence[1].Identity},
		},
		Scopes: []domain.HistoryScope{{
			Root: readyDir,
			Paths: []domain.HistoryPath{
				{Path: ep1Target, Kind: domain.ArtifactRemuxEpisode, Identity: evidence[0].Identity},
				{Path: ep2Target, Kind: domain.ArtifactRemuxEpisode, Identity: evidence[1].Identity},
			},
			PrivateDirs: []string{targetDir},
		}},
	}
	artifacts := []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "old-anime-hash", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Target, Identity: evidence[0].Identity},
		{ContentType: domain.CategoryAnime, TorrentHash: "old-anime-hash", Kind: domain.ArtifactRemuxEpisode, FilePath: ep2Target, Identity: evidence[1].Identity},
	}
	_, err = repo.SaveCompletedFlatRename(t.Context(), row, fact, artifacts)
	require.NoError(t, err)
}

func writeRDE2EAnimeSources(t *testing.T, rawDir string) {
	t.Helper()
	files := map[string]int{
		"Frieren [1-3]/Frieren - 01 [1080p].mkv":                      1000,
		"Frieren [1-3]/RUS Sound/StudioBand/Frieren - 01 [1080p].mka": 100,
		"Frieren [1-3]/Frieren - 02 [1080p].mkv":                      1200,
		"Frieren [1-3]/RUS Sound/StudioBand/Frieren - 02 [1080p].mka": 100,
		"Frieren [1-3]/Frieren - 03 [1080p].mkv":                      1000,
		"Frieren [1-3]/RUS Sound/StudioBand/Frieren - 03 [1080p].mka": 100,
	}
	for rel, sz := range files {
		full := filepath.Join(rawDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, make([]byte, sz), 0o600))
	}
}

func TestRedownloadIntegrationScheduledAutoScanBothCategoriesAndLiveOldBlock(t *testing.T) {
	dirs := makeRDE2EDirs(t)
	h := newRDE2EHarness(t, domain.RedownloadAuto, dirs)
	ctx := t.Context()

	seedRDE2EMovie(t, h.repo, "k-auto-1", "old-movie-1", "Dune", "2021",
		dirs[rdE2EMoviePending], dirs[rdE2EMovieEnriched],
		[]domain.InputSnapshotFile{{Path: "Dune (2021).mkv", Size: 5000}})
	seedRDE2ESerial(t, h.repo, "s-target-1", "old-serial-target-1", "Andor",
		dirs[rdE2ESeriesPending], dirs[rdE2ESeriesEnriched], false,
		[]domain.InputSnapshotFile{{Path: "Andor.S01E01.mkv", Size: 1000}}, nil, nil)
	seedRDE2ESerial(t, h.repo, "s-live-1", "old-serial-live-1", "Silo",
		dirs[rdE2ESeriesPending], dirs[rdE2ESeriesEnriched], false,
		[]domain.InputSnapshotFile{{Path: "Silo.S01E01.mkv", Size: 1000}}, nil, nil)

	h.qb.downloads = []qbtypes.Download{
		{Hash: "old-serial-live-1", Name: "Silo S01", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 1, Size: 1000},
		{Hash: "new-movie-1", Name: "Dune (2021)", Category: rdE2EMoviePending, SavePath: dirs[rdE2EMoviePending], ContentPath: filepath.Join(dirs[rdE2EMoviePending], "Dune (2021).mkv"), Progress: 1.0, State: rdE2EStateUploading, NumFiles: 1, Size: 6000},
		{Hash: "new-serial-target-1", Name: "Andor S01", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 2, Size: 2000},
		{Hash: "new-serial-live-1", Name: "Silo S01 v2", Category: rdE2ESeriesPending, SavePath: dirs[rdE2ESeriesPending], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 2, Size: 2000},
		{Hash: "manual-unrelated-target", Name: "Unrelated", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 1, Size: 500},
	}
	h.qb.filesByHash["old-serial-live-1"] = []qbtypes.File{{Name: "Silo - S01E01.mkv", Size: 1000}}
	h.qb.filesByHash["new-movie-1"] = []qbtypes.File{{Name: "Dune (2021).mkv", Size: 6000}}
	h.qb.filesByHash["new-serial-target-1"] = []qbtypes.File{
		{Name: "Andor.S01E01.mkv", Size: 1000},
		{Name: "Andor.S01E02.mkv", Size: 1000},
	}
	h.qb.filesByHash["new-serial-live-1"] = []qbtypes.File{
		{Name: "Silo.S01E01.mkv", Size: 1000},
		{Name: "Silo.S01E02.mkv", Size: 1000},
	}
	h.qb.filesByHash["manual-unrelated-target"] = []qbtypes.File{{Name: "Random.S01E01.mkv", Size: 500}}

	summary, err := h.redownloadSvc.ScanAuto(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, summary.Applied)
	require.Equal(t, 1, summary.Blocked)
	require.Equal(t, 0, summary.Errors)

	_, setCats, deletes, _ := h.qb.snapshotCalls()
	require.Empty(t, deletes)
	require.Equal(t, []string{"new-movie-1->" + rdE2EMovieEnriched}, setCats)

	kinoRow, err := h.repo.GetKinoByHash(ctx, "new-movie-1")
	require.NoError(t, err)
	require.Equal(t, "k-auto-1", kinoRow.ID)

	andorRow, err := h.repo.GetSerialByHash(ctx, "new-serial-target-1")
	require.NoError(t, err)
	require.Equal(t, "s-target-1", andorRow.ID)

	siloRow, err := h.repo.GetSerialByHash(ctx, "old-serial-live-1")
	require.NoError(t, err)
	require.Equal(t, "s-live-1", siloRow.ID)
}

func TestRedownloadIntegrationWebProtectedDelete(t *testing.T) {
	dirs := makeRDE2EDirs(t)
	h := newRDE2EHarness(t, domain.RedownloadManual, dirs)

	seedRDE2ESerial(t, h.repo, "s-comp-live", "completed-live-hash", "LiveShow",
		dirs[rdE2ESeriesPending], dirs[rdE2ESeriesEnriched], false,
		[]domain.InputSnapshotFile{{Path: "LiveShow.S01E01.mkv", Size: 1000}}, nil, nil)
	seedRDE2ESerial(t, h.repo, "s-old-gone", "old-gone-hash", "GoneShow",
		dirs[rdE2ESeriesPending], dirs[rdE2ESeriesEnriched], false,
		[]domain.InputSnapshotFile{{Path: "GoneShow.S01E01.mkv", Size: 1000}}, nil, nil)

	h.qb.downloads = []qbtypes.Download{
		{Hash: "completed-live-hash", Name: "LiveShow", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 1, Size: 1000},
		{Hash: "manual-target-hash", Name: "ManualTarget", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 1, Size: 500},
		{Hash: "confirmed-rd-target-hash", Name: "GoneShow v2", Category: rdE2ESeriesEnriched, SavePath: dirs[rdE2ESeriesEnriched], Progress: 1.0, State: rdE2EStateUploading, NumFiles: 2, Size: 2000},
	}
	h.qb.filesByHash["completed-live-hash"] = []qbtypes.File{{Name: "LiveShow - S01E01.mkv", Size: 1000}}
	h.qb.filesByHash["manual-target-hash"] = []qbtypes.File{{Name: "Manual.S01E01.mkv", Size: 500}}
	h.qb.filesByHash["confirmed-rd-target-hash"] = []qbtypes.File{
		{Name: "GoneShow.S01E01.mkv", Size: 1000},
		{Name: "GoneShow.S01E02.mkv", Size: 1000},
	}

	handler, err := web.NewHandler(e2eBasePath, web.Dependencies{
		Downloads:  h.downloadsSvc,
		Redownload: h.redownloadSvc,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	require.NoError(t, err)

	doGet := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
		handler.ServeHTTP(rec, req)
		return rec
	}
	doPost := func(hash string) *httptest.ResponseRecorder {
		form := url.Values{"type": {"serial"}, "hash": {hash}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, rdE2EDeletePath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		handler.ServeHTTP(rec, req)
		return rec
	}

	require.Equal(t, http.StatusConflict, doGet(rdE2EDeletePath+"?type=serial&hash=completed-live-hash").Code)
	require.Equal(t, http.StatusConflict, doPost("completed-live-hash").Code)
	_, _, deletes, _ := h.qb.snapshotCalls()
	require.Empty(t, deletes)

	require.Equal(t, http.StatusNotFound, doGet(rdE2EDeletePath+"?type=serial&hash=manual-target-hash").Code)
	require.Equal(t, http.StatusNotFound, doPost("manual-target-hash").Code)
	_, _, deletes, _ = h.qb.snapshotCalls()
	require.Empty(t, deletes)

	require.Equal(t, http.StatusOK, doGet(rdE2EDeletePath+"?type=serial&hash=confirmed-rd-target-hash").Code)
	postRes := doPost("confirmed-rd-target-hash")
	require.Equal(t, http.StatusSeeOther, postRes.Code)
	require.Equal(t, rdE2EDownloadsPath+"?type=serial", postRes.Header().Get("Location"))
	_, _, deletes, _ = h.qb.snapshotCalls()
	require.Equal(t, []string{"confirmed-rd-target-hash"}, deletes)
}

type rdBrowserDOM struct {
	Pathname          string `json:"pathname"`
	BodyText          string `json:"bodyText"`
	ScriptCount       int    `json:"scriptCount"`
	StylesheetCount   int    `json:"stylesheetCount"`
	StylesheetHref    string `json:"stylesheetHref"`
	StylesheetRuleLen int    `json:"stylesheetRuleLen"`
	BottomNavCount    int    `json:"bottomNavCount"`
	CardTitles        string `json:"cardTitles"`
}

type rdBrowserQBStub struct {
	mu               sync.Mutex
	server           *httptest.Server
	pendingDir       string
	enrichedDir      string
	renameCalls      []string
	setCategoryCalls []string
}

func newRedownloadBrowserQBStub(t *testing.T, pendingDir, enrichedDir string) *rdBrowserQBStub {
	t.Helper()
	stub := &rdBrowserQBStub{
		pendingDir:  pendingDir,
		enrichedDir: enrichedDir,
	}
	stub.server = httptest.NewServer(http.HandlerFunc(stub.serveHTTP))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *rdBrowserQBStub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == e2eQBLoginPath:
		http.SetCookie(w, &http.Cookie{Name: "e2e-sid", Value: "e2e-session", Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
	case r.Method == http.MethodGet && r.URL.Path == testTorrentsCategoriesPath:
		s.writeCategories(w)
	case r.Method == http.MethodGet && r.URL.Path == testTorrentsInfoPath:
		s.writeTorrents(w, r.URL.Query().Get("category"))
	case r.Method == http.MethodGet && r.URL.Path == rdE2ETorrentsFilesPath:
		s.writeFiles(w, r.URL.Query().Get("hash"))
	case r.Method == http.MethodPost && r.URL.Path == applyBrowserRenameFilePath:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		_ = r.ParseForm()
		s.mu.Lock()
		s.renameCalls = append(s.renameCalls, r.PostForm.Get("hash")+":"+r.PostForm.Get("oldPath")+"->"+r.PostForm.Get("newPath"))
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && r.URL.Path == applyBrowserSetCategoryPath:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		_ = r.ParseForm()
		s.mu.Lock()
		s.setCategoryCalls = append(s.setCategoryCalls, r.PostForm.Get("hashes")+"->"+r.PostForm.Get("category"))
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *rdBrowserQBStub) writeCategories(w http.ResponseWriter) {
	w.Header().Set("Content-Type", rdE2EContentTypeJSON)
	cats := map[string]qbtypes.Category{
		rdBrowserSeriesPending:  {Name: rdBrowserSeriesPending, SavePath: s.pendingDir},
		rdBrowserSeriesEnriched: {Name: rdBrowserSeriesEnriched, SavePath: s.enrichedDir},
		"e2e-movies-pending":    {Name: "e2e-movies-pending", SavePath: s.pendingDir},
		"e2e-movies-enriched":   {Name: "e2e-movies-enriched", SavePath: s.enrichedDir},
		"e2e-anime-pending":     {Name: "e2e-anime-pending", SavePath: s.pendingDir},
		"e2e-anime-enriched":    {Name: "e2e-anime-enriched", SavePath: s.enrichedDir},
	}
	_ = json.NewEncoder(w).Encode(cats)
}

func (s *rdBrowserQBStub) writeTorrents(w http.ResponseWriter, category string) {
	all := []qbtypes.Download{
		{
			Hash: rdBrowserNewHash, Name: "Severance S02 [1-3]", Category: rdBrowserSeriesEnriched,
			SavePath: s.enrichedDir, ContentPath: filepath.Join(s.enrichedDir, "Severance S02"),
			Size: 3000, NumFiles: 3, AddedOn: 1700000200, State: rdE2EStateUploading, Progress: 1.0,
		},
		{
			Hash: rdBrowserRegularHash, Name: "Regular Show S01", Category: rdBrowserSeriesPending,
			SavePath: s.pendingDir, ContentPath: filepath.Join(s.pendingDir, "Regular Show S01"),
			Size: 1000, NumFiles: 1, AddedOn: 1700000100, State: rdE2EStateUploading, Progress: 1.0,
		},
		{
			Hash: rdBrowserManualHash, Name: "Manual Only S01", Category: rdBrowserSeriesEnriched,
			SavePath: s.enrichedDir, ContentPath: filepath.Join(s.enrichedDir, "Manual Only S01"),
			Size: 500, NumFiles: 1, AddedOn: 1700000300, State: rdE2EStateUploading, Progress: 1.0,
		},
	}
	filtered := make([]qbtypes.Download, 0, len(all))
	for i := range all {
		if category == "" || all[i].Category == category {
			filtered = append(filtered, all[i])
		}
	}
	w.Header().Set("Content-Type", rdE2EContentTypeJSON)
	_ = json.NewEncoder(w).Encode(filtered)
}

func (*rdBrowserQBStub) writeFiles(w http.ResponseWriter, hash string) {
	filesByHash := map[string][]qbtypes.File{
		rdBrowserNewHash: {
			{Name: "Severance.S02E01.1080p.mkv", Size: 1000},
			{Name: "Severance.S02E02.1080p.mkv", Size: 1000},
			{Name: "Severance.S02E03.1080p.mkv", Size: 1000},
		},
		rdBrowserRegularHash: {
			{Name: "Regular.Show.S01E01.mkv", Size: 1000},
		},
		rdBrowserManualHash: {
			{Name: rdBrowserManualFile, Size: 500},
		},
	}
	files, ok := filesByHash[hash]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", rdE2EContentTypeJSON)
	_ = json.NewEncoder(w).Encode(files)
}

func (s *rdBrowserQBStub) snapshotCalls() (renames, setCats []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.renameCalls...), append([]string(nil), s.setCategoryCalls...)
}

// TestRedownloadBuiltBinaryBrowserSmoke verifies task 5.2 of redownload end-to-end
// using the compiled zamazka binary and an isolated browser:
// Overview -> Downloads (chronological order, adaptive 3-chip filter, target category badge,
// unrelated manual target torrent hidden) -> filter "Перезагрузки" -> Screen 10 "Перезагрузка" ->
// DryRun -> Apply (in-place without setCategory) -> SQLite history updated with same ID and new hash.
//
// Run from the repository root:
// ZAMAZKA_BROWSER_TEST=1 mise exec -- go test -race -count=1 -run '^TestRedownloadBuiltBinaryBrowserSmoke$' -v ./cmd/zamazka
func TestRedownloadBuiltBinaryBrowserSmoke(t *testing.T) {
	if os.Getenv(browserTestEnv) != "1" {
		t.Skipf("set %s=1 to enable the browser test harness", browserTestEnv)
	}

	pendingDir := t.TempDir()
	enrichedDir := t.TempDir()
	qb := newRedownloadBrowserQBStub(t, pendingDir, enrichedDir)
	binPath := buildWelcomeTestBinary(t, rdE2EAppVersion)
	cfg := writeE2EConfigFixture(t, qb.server.URL, false, domain.StrategyFlatRename)
	disableOrphanScheduleInConfig(t, cfg.configPath)
	seedRedownloadBrowserHistory(t, cfg.dataDir, pendingDir, enrichedDir)

	if err := os.Remove(cfg.logPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	proc := startE2EBinary(t, binPath, cfg.configDir, cfg.dataDir)
	waitForE2ELog(t, cfg.logPath, proc, `"msg":"application ready"`)

	closeBrowser, actionCtx, cancelActions, captured := startCapturedBrowser(t, applyBrowserTimeout)
	defer cancelActions()

	origin := fmt.Sprintf("http://%s:%d", webListenHost, cfg.port)
	baseURL := origin + e2eBasePath
	expectedCSS := baseURL + "/static/bulma.min.css"

	readDOM := func() rdBrowserDOM {
		snap, evalErr := chromedp.Run(actionCtx, chromedp.Evaluate[rdBrowserDOM](`(() => {
			const linkSheets = document.querySelectorAll('link[rel="stylesheet"]');
			const sheet = linkSheets[0]?.sheet || document.styleSheets[0];
			const titles = Array.from(document.querySelectorAll('article h2')).map(el => (el.textContent || "").trim()).join("|");
			return {
				pathname: document.location.pathname,
				bodyText: document.body?.innerText || "",
				scriptCount: document.querySelectorAll("script").length,
				stylesheetCount: linkSheets.length,
				stylesheetHref: sheet?.href || "",
				stylesheetRuleLen: sheet ? sheet.cssRules.length : 0,
				bottomNavCount: document.querySelectorAll(".app-bottom-nav").length,
				cardTitles: titles
			};
		})()`))
		require.NoError(t, evalErr)
		return snap
	}

	assertShell := func(snap *rdBrowserDOM) {
		t.Helper()
		require.Zero(t, snap.ScriptCount)
		require.Equal(t, 1, snap.StylesheetCount)
		require.Equal(t, expectedCSS, snap.StylesheetHref)
		require.Positive(t, snap.StylesheetRuleLen)
	}

	// 1. «Обзор» -> «Загрузки».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Navigate(baseURL)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady("main.section")))
	overview := readDOM()
	assertShell(&overview)
	require.Contains(t, overview.BodyText, "Стратегия перезагрузки")
	require.Contains(t, overview.BodyText, "ручной выбор (manual)")

	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href="`+rdE2EDownloadsPath+`"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`a[href="`+rdE2EDownloadsPath+`"][aria-current="page"]`)))
	list := readDOM()
	assertShell(&list)
	require.Contains(t, list.BodyText, "новые сверху")
	require.Contains(t, list.BodyText, "Все")
	require.Contains(t, list.BodyText, "Перезагрузки")
	require.Contains(t, list.BodyText, "Обычные")
	require.Contains(t, list.BodyText, "из "+rdBrowserSeriesEnriched)
	require.NotContains(t, list.BodyText, rdBrowserManualFile)
	require.NotContains(t, list.BodyText, "Manual Only S01")
	require.Equal(t, "Severance S02 [1-3]|Regular Show S01", list.CardTitles)

	// 2. Фильтр «Перезагрузки».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`nav[aria-label="Фильтр загрузок"] a[href*="filter=redownload"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`nav[aria-label="Фильтр загрузок"] a[href*="filter=redownload"][aria-current="page"]`)))
	filtered := readDOM()
	assertShell(&filtered)
	require.Equal(t, "Severance S02 [1-3]", filtered.CardTitles)

	// 3. Экран 10 «Перезагрузка».
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`a[href*="/redownload?"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`section[data-state="ready"]`)))
	screen10 := readDOM()
	assertShell(&screen10)
	require.Zero(t, screen10.BottomNavCount)
	require.Contains(t, screen10.BodyText, "‹ Загрузки")
	require.Contains(t, screen10.BodyText, "ЧТО ИЗМЕНИЛОСЬ")
	require.Contains(t, screen10.BodyText, "ПЛАН ОБОГАЩЕНИЯ")
	require.Contains(t, screen10.BodyText, rdBrowserSeriesTitle)
	require.Contains(t, screen10.BodyText, "Применить прежние исправления")
	require.Contains(t, screen10.BodyText, "Разобрать как новую")
	require.Contains(t, screen10.BodyText, "Ничего не делать")

	// 4. DryRun.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`button[type="submit"][name="dry_run"][value="1"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`section[data-state="dry_run"]`)))
	drySnap := readDOM()
	assertShell(&drySnap)
	require.Contains(t, drySnap.BodyText, "Пробный запуск (DryRun)")
	require.Contains(t, drySnap.BodyText, "Планируемые операции (3)")
	renamesBefore, setCatsBefore := qb.snapshotCalls()
	require.Empty(t, renamesBefore)
	require.Empty(t, setCatsBefore)

	// 5. Применить.
	require.NoError(t, chromedp.Do(actionCtx, chromedp.Click(`form[action$="/redownload/apply"] button[type="submit"][name="dry_run"][value="0"]`)))
	require.NoError(t, chromedp.Do(actionCtx, chromedp.WaitReady(`section[data-state="completed"]`)))
	doneSnap := readDOM()
	assertShell(&doneSnap)
	require.Contains(t, doneSnap.BodyText, "Готово")
	require.Contains(t, doneSnap.BodyText, "Открыть в истории")

	renamesAfter, setCatsAfter := qb.snapshotCalls()
	require.Len(t, renamesAfter, 3)
	require.Empty(t, setCatsAfter)

	require.NoError(t, closeBrowser())
	assertRedownloadBrowserRequests(t, cfg.port, captured())
	stopE2EBinaryAndVerifyClosed(t, proc, cfg.port)

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(cfg.dataDir, discardLogger)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, discardLogger)

	completed, err := repo.ListCompleted(t.Context(), domain.CategorySerial)
	require.NoError(t, err)
	require.Len(t, completed, 1)
	require.Equal(t, rdBrowserOldID, completed[0].Key.ID)
	require.Equal(t, rdBrowserNewHash, completed[0].TorrentHash)

	row, err := repo.GetSerialByHash(t.Context(), rdBrowserNewHash)
	require.NoError(t, err)
	require.False(t, row.Orphaned)
}

func seedRedownloadBrowserHistory(t *testing.T, dataDir, pendingDir, enrichedDir string) {
	t.Helper()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := db.New(dataDir, discardLogger)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	repo := db.NewRepository(store, discardLogger)

	seedRDE2ESerial(t, repo, rdBrowserOldID, rdBrowserOldHash, rdBrowserSeriesTitle,
		pendingDir, enrichedDir, false,
		[]domain.InputSnapshotFile{
			{Path: "Severance.S02E01.1080p.mkv", Size: 1000},
			{Path: "Severance.S02E02.1080p.mkv", Size: 1000},
		}, nil, nil)
}

func assertRedownloadBrowserRequests(t *testing.T, port int, requests []string) {
	t.Helper()
	origin := fmt.Sprintf("http://%s:%d", webListenHost, port)
	baseURL := origin + e2eBasePath
	faviconURL := origin + "/favicon.ico"

	require.Contains(t, requests, "GET "+baseURL+"/static/bulma.min.css")
	require.Contains(t, requests, "POST "+baseURL+"/redownload/apply")
	for _, req := range requests {
		_, rawURL, ok := strings.Cut(req, " ")
		require.True(t, ok, "malformed request %q", req)
		allowed := rawURL == baseURL || strings.HasPrefix(rawURL, baseURL+"/") || rawURL == faviconURL
		require.True(t, allowed, "unexpected external or root request %q", req)
	}
}
