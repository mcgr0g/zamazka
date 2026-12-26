package postactions

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type fakeRepo struct {
	mu          sync.Mutex
	records     map[domain.HistoryKey]*domain.PostActionRecord
	foreign     map[string]string
	updateErr   error
	updateCalls []*domain.PostActionDBUpdate
	foreignErr  error
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		records: make(map[domain.HistoryKey]*domain.PostActionRecord),
		foreign: make(map[string]string),
	}
}

func (r *fakeRepo) seed(rec *domain.PostActionRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records[rec.Completed.Summary.Key] = cloneRecord(rec)
}

func (r *fakeRepo) GetCompletedForPostActions(_ context.Context, key domain.HistoryKey) (*domain.PostActionRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.records[key]
	if !ok {
		return nil, domain.ErrHistoryNotFound
	}
	return cloneRecord(rec), nil
}

func (r *fakeRepo) UpdateCompletedPostActions(_ context.Context, update *domain.PostActionDBUpdate) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateCalls = append(r.updateCalls, update)
	if r.updateErr != nil {
		return r.updateErr
	}
	rec, ok := r.records[update.Key]
	if !ok {
		return domain.ErrHistoryNotFound
	}
	if rec.Completed.Summary.Revision != update.ExpectedRevision {
		return domain.ErrHistoryRevisionConflict
	}
	rec.Title = update.Title
	rec.Year = update.Year
	rec.Season = update.Season
	rec.Mode = update.Mode
	rec.CustomPattern = update.CustomPattern
	rec.PosterURL = update.PosterURL
	rec.TargetPath = update.TargetPath
	rec.MovieVersion = update.Fact.MovieVersion
	rec.Completed.Summary.Revision = update.NewRevision
	rec.Completed.Summary.HistorySummaryData = update.Fact.Summary
	rec.Completed.Fact = update.Fact
	rec.Completed.Fact.Revision = update.NewRevision

	// Apply artifact delta.
	removeSet := make(map[string]struct{}, len(update.RemoveArtifactPaths))
	for _, p := range update.RemoveArtifactPaths {
		removeSet[p] = struct{}{}
	}
	kept := make([]domain.ExternalArtifact, 0, len(rec.Completed.Artifacts)+len(update.UpsertArtifacts))
	for _, a := range rec.Completed.Artifacts {
		if _, rm := removeSet[a.FilePath]; rm {
			continue
		}
		kept = append(kept, a)
	}
	for _, u := range update.UpsertArtifacts {
		replaced := false
		for i := range kept {
			if kept[i].FilePath == u.FilePath {
				kept[i] = u
				replaced = true
				break
			}
		}
		if !replaced {
			kept = append(kept, u)
		}
	}
	rec.Completed.Artifacts = kept

	if update.ReplaceRemuxEpisodes {
		rec.RemuxEpisodes = append([]domain.AnimeCompletedEpisodeRecord(nil), update.RemuxEpisodes...)
	}
	return nil
}

func (r *fakeRepo) ListForeignExternalPaths(_ context.Context, excludeHash, root string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.foreignErr != nil {
		return nil, r.foreignErr
	}
	out := make(map[string]string)
	for p, owner := range r.foreign {
		if owner == excludeHash {
			continue
		}
		if root != "" && !isPathWithinRoot(root, p) {
			continue
		}
		out[p] = owner
	}
	return out, nil
}

func cloneRecord(src *domain.PostActionRecord) *domain.PostActionRecord {
	cp := *src
	cp.Completed.Fact.Steps = append([]string(nil), src.Completed.Fact.Steps...)
	cp.Completed.Fact.Renames = append([]domain.HistoryRename(nil), src.Completed.Fact.Renames...)
	cp.Completed.Fact.Files = append([]domain.HistoryFactFile(nil), src.Completed.Fact.Files...)
	cp.Completed.Fact.Scopes = make([]domain.HistoryScope, len(src.Completed.Fact.Scopes))
	for i := range src.Completed.Fact.Scopes {
		sc := src.Completed.Fact.Scopes[i]
		sc.Paths = append([]domain.HistoryPath(nil), sc.Paths...)
		sc.PrivateDirs = append([]string(nil), sc.PrivateDirs...)
		sc.SharedPaths = append([]string(nil), sc.SharedPaths...)
		cp.Completed.Fact.Scopes[i] = sc
	}
	cp.Completed.Artifacts = append([]domain.ExternalArtifact(nil), src.Completed.Artifacts...)
	cp.RemuxEpisodes = append([]domain.AnimeCompletedEpisodeRecord(nil), src.RemuxEpisodes...)
	return &cp
}

type fakeTorrents struct {
	mu           sync.Mutex
	views        map[string]domain.PostActionTorrentView
	inspectErr   error
	inspectCalls int
	renames      [][2]string
	renameFailAt int // 1-indexed failure, 0 means never fail
	renameErr    error
}

func newFakeTorrents() *fakeTorrents {
	return &fakeTorrents{
		views: make(map[string]domain.PostActionTorrentView),
	}
}

func (t *fakeTorrents) InspectWithFiles(_ context.Context, hash string) (domain.PostActionTorrentView, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.inspectCalls++
	if t.inspectErr != nil {
		return domain.PostActionTorrentView{}, t.inspectErr
	}
	v, ok := t.views[hash]
	if !ok {
		return domain.PostActionTorrentView{Hash: hash, Present: false}, nil
	}
	return v, nil
}

func (t *fakeTorrents) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	step := len(t.renames) + 1
	if t.renameFailAt > 0 && step == t.renameFailAt {
		if t.renameErr != nil {
			return t.renameErr
		}
		return fmt.Errorf("%w: injected rename failure", domain.ErrPostActionQBRejected)
	}
	t.renames = append(t.renames, [2]string{oldPath, newPath})
	if v, ok := t.views[hash]; ok {
		for i := range v.Files {
			if domain.NormalizeSnapshotPath(v.Files[i].Path) == domain.NormalizeSnapshotPath(oldPath) {
				v.Files[i].Path = newPath
				break
			}
		}
		t.views[hash] = v
	}
	return nil
}

type fakePosterFetcher struct {
	poster *domain.DownloadedPoster
	err    error
	calls  []string
}

func (f *fakePosterFetcher) FetchPoster(_ context.Context, rawURL string) (*domain.DownloadedPoster, error) {
	f.calls = append(f.calls, rawURL)
	if f.err != nil {
		return nil, f.err
	}
	return f.poster, nil
}

type fakeFiles struct {
	mu            sync.Mutex
	existing      map[string][]byte
	writtenNFO    map[string]*domain.EpisodeNFO
	removed       []string
	moves         []domain.PostActionFileMove
	cleanedDirs   []string
	checkErr      error
	writeErr      error
	writeNFOErr   error
	removeErr     error
	renameErr     error
	renameFailAt  int // 1-indexed partial failure
	cleanupResult []domain.PostActionDirCleanupResult
	nextInode     int64
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{
		existing:   make(map[string][]byte),
		writtenNFO: make(map[string]*domain.EpisodeNFO),
		nextInode:  100,
	}
}

func (f *fakeFiles) allocID(size int64) domain.FileIdentity {
	f.nextInode++
	return domain.FileIdentity{
		DeviceID:        1,
		Inode:           uint64(max(f.nextInode, 0)),
		Size:            size,
		ModTimeUnixNano: 1700000000000000000 + f.nextInode,
	}
}

func (f *fakeFiles) CheckFilesExist(_ context.Context, _ string, paths []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkErr != nil {
		return nil, f.checkErr
	}
	var missing []string
	for _, p := range paths {
		if _, ok := f.existing[filepath.Clean(p)]; !ok {
			missing = append(missing, p)
		}
	}
	return missing, nil
}

func (f *fakeFiles) PathExists(_ context.Context, _, targetPath string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.existing[filepath.Clean(targetPath)]
	return ok, nil
}

func (f *fakeFiles) WriteFileAtomic(_ context.Context, _, targetPath string, content []byte) (domain.FileIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return domain.FileIdentity{}, f.writeErr
	}
	clean := filepath.Clean(targetPath)
	f.existing[clean] = append([]byte(nil), content...)
	return f.allocID(int64(len(content))), nil
}

func (f *fakeFiles) WriteEpisodeNFO(_ context.Context, _, targetPath string, nfo *domain.EpisodeNFO) (domain.FileIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeNFOErr != nil {
		return domain.FileIdentity{}, f.writeNFOErr
	}
	clean := filepath.Clean(targetPath)
	cp := *nfo
	f.writtenNFO[clean] = &cp
	body := []byte(fmt.Sprintf("<episodedetails><title>%s</title></episodedetails>", nfo.Title))
	f.existing[clean] = body
	return f.allocID(int64(len(body))), nil
}

func (f *fakeFiles) RemoveFile(_ context.Context, _, targetPath string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return false, f.removeErr
	}
	clean := filepath.Clean(targetPath)
	f.removed = append(f.removed, clean)
	if _, ok := f.existing[clean]; !ok {
		return true, nil
	}
	delete(f.existing, clean)
	return false, nil
}

func (f *fakeFiles) RenameFiles(_ context.Context, _ string, moves []domain.PostActionFileMove) ([]domain.PostActionMovedFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var results []domain.PostActionMovedFile
	for i, m := range moves {
		if f.renameFailAt > 0 && i+1 == f.renameFailAt {
			err := f.renameErr
			if err == nil {
				err = fmt.Errorf("injected move failure on step %d", i+1)
			}
			return results, err
		}
		src := filepath.Clean(m.SourcePath)
		dst := filepath.Clean(m.TargetPath)
		content := f.existing[src]
		delete(f.existing, src)
		f.existing[dst] = content
		f.moves = append(f.moves, m)
		results = append(results, domain.PostActionMovedFile{
			SourcePath: src,
			TargetPath: dst,
			Kind:       m.Kind,
			Identity:   f.allocID(int64(len(content))),
		})
	}
	return results, nil
}

func (f *fakeFiles) RemoveEmptyDirs(_ context.Context, _ string, dirs []string) []domain.PostActionDirCleanupResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanedDirs = append(f.cleanedDirs, dirs...)
	if f.cleanupResult != nil {
		return f.cleanupResult
	}
	res := make([]domain.PostActionDirCleanupResult, 0, len(dirs))
	for _, d := range dirs {
		res = append(res, domain.PostActionDirCleanupResult{Dir: d, Removed: true})
	}
	return res
}

type fakeGuard struct {
	mu      sync.Mutex
	locked  []string
	unlocks int
}

func newFakeGuard() *fakeGuard {
	return &fakeGuard{}
}

func (g *fakeGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.mu.Lock()
	g.locked = append(g.locked, hash)
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		g.unlocks++
		g.mu.Unlock()
	}, nil
}

func newTestParsers() (*mediaparse.MovieParser, *mediaparse.SeriesParser, *mediaparse.AnimeParser) {
	ext := mediaparse.MediaExtensions{
		Video:     []string{".mkv", ".mp4"},
		Audio:     []string{".mka", ".flac"},
		Subtitles: []string{".ass", ".srt"},
	}
	return mediaparse.NewMovieParser(nil, ext),
		mediaparse.NewSeriesParser(nil, ext),
		mediaparse.NewAnimeParser(nil, ext, mediaparse.DefaultAnimeExtrasRules())
}

func mustMarshal(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func makeKinoRecord(id, hash, savePath, srcRel, curRel string) *domain.PostActionRecord {
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: id}
	plan := domain.MovieRenamePlan{
		TorrentHash:    hash,
		MainSourceFile: srcRel,
		TargetName:     filepath.Base(curRel),
		Title:          "Matrix",
		Year:           "1999",
		MatchedPattern: "%t (%y)",
	}
	return &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{
				Key:         key,
				TorrentHash: hash,
				Revision:    "rev-1",
				HistorySummaryData: domain.HistorySummaryData{
					Title:           "Matrix",
					Subtitle:        "1999",
					BasePath:        savePath,
					FirstTargetName: filepath.Base(curRel),
					LastTargetName:  filepath.Base(curRel),
				},
			},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    savePath,
				Summary: domain.HistorySummaryData{
					Title:           "Matrix",
					Subtitle:        "1999",
					BasePath:        savePath,
					FirstTargetName: filepath.Base(curRel),
					LastTargetName:  filepath.Base(curRel),
				},
				Renames: []domain.HistoryRename{
					{SourceName: srcRel, TargetName: curRel},
				},
			},
		},
		Title:         "Matrix",
		Year:          "1999",
		Mode:          string(domain.ModeAuto),
		CustomPattern: "%t (%y)",
		SavePath:      savePath,
		PlanJSON:      mustMarshal(plan),
	}
}

func makeSerialRecord(id, hash, savePath string, renames []domain.HistoryRename, changes []domain.SeriesRenameChange) *domain.PostActionRecord {
	const season = "S01"
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: id}
	plan := domain.SeriesRenamePlan{
		TorrentHash:    hash,
		Title:          "Severance",
		Season:         strings.TrimPrefix(season, "S"),
		SeasonCode:     season,
		MatchedPattern: "%t.S%sE%e.%*",
		Changes:        changes,
	}
	first, last := "", ""
	if len(renames) > 0 {
		first = filepath.Base(renames[0].TargetName)
		last = filepath.Base(renames[len(renames)-1].TargetName)
	}
	return &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{
				Key:         key,
				TorrentHash: hash,
				Revision:    "rev-1",
				HistorySummaryData: domain.HistorySummaryData{
					Title:           "Severance",
					Subtitle:        season,
					BasePath:        savePath,
					EpisodeCount:    len(renames),
					FirstTargetName: first,
					LastTargetName:  last,
				},
			},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    savePath,
				Summary: domain.HistorySummaryData{
					Title:           "Severance",
					Subtitle:        season,
					BasePath:        savePath,
					EpisodeCount:    len(renames),
					FirstTargetName: first,
					LastTargetName:  last,
				},
				Renames: renames,
			},
		},
		Title:         "Severance",
		Mode:          string(domain.ModeAuto),
		CustomPattern: "%t.S%sE%e.%*",
		SavePath:      savePath,
		PlanJSON:      mustMarshal(plan),
	}
}

func makeTestService(repo *fakeRepo, torrents *fakeTorrents, fetcher *fakePosterFetcher, files *fakeFiles, guard *fakeGuard) *Service {
	mp, sp, ap := newTestParsers()
	svc, err := NewService(&Dependencies{
		Repo:         repo,
		Torrents:     torrents,
		Fetcher:      fetcher,
		Files:        files,
		Guard:        guard,
		MovieParser:  mp,
		SeriesParser: sp,
		AnimeParser:  ap,
	})
	if err != nil {
		panic(err)
	}
	return svc
}
