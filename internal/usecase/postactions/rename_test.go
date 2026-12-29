package postactions

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"zamazka/internal/domain"
)

const (
	testRenamePathA = "dir/A.mkv"
	testRenamePathB = "dir/B.mkv"
	testRenamePathC = "dir/C.mkv"
)

func TestRename_KinoWithYearVersionAndSingleFilePoster(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "movies")
	oldPoster := filepath.Join(savePath, "Matrix (1999)-poster.jpg")
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	rec := makeKinoRecord("k-1", "h-k", savePath, "The.Matrix.1999.DC.mkv", "Matrix (1999).mkv")
	rec.Completed.Artifacts = []domain.ExternalArtifact{
		{ContentType: domain.CategoryKino, TorrentHash: "h-k", Kind: domain.ArtifactPosterFile, FilePath: oldPoster},
	}

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-k"] = domain.PostActionTorrentView{
		Hash:        "h-k",
		Present:     true,
		SavePath:    savePath,
		ContentPath: filepath.Join(savePath, "Matrix (1999).mkv"),
		Files:       []domain.InputSnapshotFile{{Path: "Matrix (1999).mkv", Size: 500}},
	}
	files := newFakeFiles()
	files.existing[oldPoster] = []byte("jpg")
	guard := newFakeGuard()
	svc := makeTestService(repo, torrents, nil, files, guard)

	if _, err := svc.PreviewRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "The Matrix", Year: "99",
	}); !errors.Is(err, domain.ErrPostActionInvalidInput) {
		t.Fatalf("expected invalid input for bad year, got %v", err)
	}

	assertKinoDryRunNoMutations(t, ctx, svc, key, torrents, files, repo)

	out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "The Matrix", Year: "1999", MovieVersion: "Director's Cut",
	})
	if err != nil || !out.Completed || !out.HistoryUpdated || out.NewRevision == "rev-1" {
		t.Fatalf("unexpected ApplyRename outcome: %+v / %v", out, err)
	}
	if len(torrents.renames) != 1 || torrents.renames[0][1] != "The Matrix (1999) - Director's Cut.mkv" {
		t.Fatalf("unexpected torrent renames: %+v", torrents.renames)
	}
	if _, ok := files.existing[filepath.Join(savePath, "The Matrix (1999) - Director's Cut-poster.jpg")]; !ok {
		t.Fatal("expected single-file poster moved")
	}
	if len(guard.locked) != 1 || guard.unlocks != 1 {
		t.Fatalf("expected guard lock/unlock once, got %v / %d", guard.locked, guard.unlocks)
	}

	updated, _ := repo.GetCompletedForPostActions(ctx, key)
	if updated.Completed.Fact.Renames[0].SourceName != "The.Matrix.1999.DC.mkv" || updated.PlanJSON != rec.PlanJSON || updated.MovieVersion != "Director's Cut" {
		t.Fatalf("unexpected updated record: %+v", updated)
	}
}

func assertKinoDryRunNoMutations(
	t *testing.T,
	ctx context.Context,
	svc *Service,
	key domain.HistoryKey,
	torrents *fakeTorrents,
	files *fakeFiles,
	repo *fakeRepo,
) {
	t.Helper()
	dry, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "The Matrix", Year: "1999", MovieVersion: "Director's Cut", DryRun: true,
	})
	if err != nil || !dry.DryRun || !dry.Completed || len(dry.Operations) != 2 {
		t.Fatalf("unexpected dry run outcome: %+v / %v", dry, err)
	}
	if len(torrents.renames) != 0 || len(files.moves) != 0 || len(repo.updateCalls) != 0 {
		t.Fatal("DryRun must not perform mutations")
	}
}

func TestRename_SerialDoubleRenameFromOriginalSourcesAndNFOCreation(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "series")
	oldNFO := filepath.Join(savePath, "Old Show - S01E01.nfo")
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1"}
	srcName := "show_01_ep05_raw.mkv"
	rec := makeSerialRecord("s-1", "h-s", savePath,
		[]domain.HistoryRename{{SourceName: srcName, TargetName: "Old Show - S01E01.mkv"}},
		[]domain.SeriesRenameChange{{EpisodeNumber: 1, SourcePath: srcName, TargetPath: "Old Show - S01E01.mkv"}},
	)
	rec.Title = "Old Show"
	rec.Completed.Artifacts = []domain.ExternalArtifact{
		{ContentType: domain.CategorySerial, TorrentHash: "h-s", Kind: domain.ArtifactNFOFile, FilePath: oldNFO},
	}

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-s"] = domain.PostActionTorrentView{
		Hash:     "h-s",
		Present:  true,
		SavePath: savePath,
		Files:    []domain.InputSnapshotFile{{Path: "Old Show - S01E01.mkv", Size: 100}},
	}
	files := newFakeFiles()
	files.existing[oldNFO] = []byte("<old/>")
	svc := makeTestService(repo, torrents, nil, files, newFakeGuard())

	// First rename using new pattern parsing original source ("01" as episode).
	out1, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "New Show", Season: "2", Pattern: "show_%e_%*",
	})
	if err != nil {
		t.Fatalf("first rename failed: %v", err)
	}
	if !out1.Completed || torrents.renames[0][1] != "New Show - S02E01.mkv" {
		t.Fatalf("unexpected first rename: %+v / %+v", out1, torrents.renames)
	}
	newNFO1 := filepath.Join(savePath, "New Show - S02E01.nfo")
	if _, ok := files.writtenNFO[newNFO1]; !ok {
		t.Fatalf("expected NFO recreated at %s", newNFO1)
	}
	if _, ok := files.existing[oldNFO]; ok {
		t.Fatal("expected old NFO removed")
	}

	// Second rename with a DIFFERENT pattern STILL applied to immutable SourceName ("05" as episode)!
	out2, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: out1.NewRevision, Title: "Final Show", Season: "3", Pattern: "show_%*_ep%e_%*",
	})
	if err != nil {
		t.Fatalf("second rename failed: %v", err)
	}
	if !out2.Completed || torrents.renames[1][1] != "Final Show - S03E05.mkv" {
		t.Fatalf("expected second rename to parse original SourceName, got %+v", torrents.renames)
	}
	after, _ := repo.GetCompletedForPostActions(ctx, key)
	if after.Completed.Fact.Renames[0].SourceName != srcName {
		t.Fatalf("SourceName mutated after 2 renames: %q", after.Completed.Fact.Renames[0].SourceName)
	}
}

func TestRename_SerialDuplicateEpisodePatternRejected(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "series")
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-dup"}
	rec := makeSerialRecord("s-dup", "h-dup", savePath,
		[]domain.HistoryRename{
			{SourceName: "Show.S01.E01.1080p.mkv", TargetName: "Show - S01E01.mkv"},
			{SourceName: "Show.S01.E02.1080p.mkv", TargetName: "Show - S01E02.mkv"},
		},
		[]domain.SeriesRenameChange{
			{EpisodeNumber: 1, SourcePath: "Show.S01.E01.1080p.mkv", TargetPath: "Show - S01E01.mkv"},
			{EpisodeNumber: 2, SourcePath: "Show.S01.E02.1080p.mkv", TargetPath: "Show - S01E02.mkv"},
		},
	)

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-dup"] = domain.PostActionTorrentView{
		Hash: "h-dup", Present: true, SavePath: savePath,
		Files: []domain.InputSnapshotFile{
			{Path: "Show - S01E01.mkv", Size: 100},
			{Path: "Show - S01E02.mkv", Size: 100},
		},
	}
	svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

	// Using season number as %e makes both files parse as episode 1 -> rejected!
	_, err := svc.PreviewRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "Show", Season: "1", Pattern: "Show.S%e.%*",
	})
	if !errors.Is(err, domain.ErrPostActionInvalidPattern) {
		t.Fatalf("expected invalid pattern for duplicate episodes, got %v", err)
	}
}

func TestRename_AnimeFlatRenameSynchronizesTracks(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "anime")
	plan := domain.AnimeEnrichmentPlan{
		TorrentHash:    "h-af",
		Title:          "Frieren",
		SeasonCode:     "S01",
		MatchedPattern: "Frieren_%e%*",
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				VideoSourcePath: "Rel/Frieren_01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Language: "ru", Group: "AniLibria", SourcePath: "Rel/Audio/Frieren_01.mka"},
					{Kind: domain.AnimeTrackKindSubtitles, Language: "ru", Group: "SovetRomantica", SourcePath: "Rel/Subs/Frieren_01.ass"},
				},
			},
		},
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-flat"}
	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: key, TorrentHash: "h-af", Revision: "rev-1"},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    savePath,
				Summary:       domain.HistorySummaryData{Title: "Frieren", Subtitle: "S01", Strategy: domain.StrategyFlatRename, EpisodeCount: 1},
				Renames: []domain.HistoryRename{
					{SourceName: "Rel/Frieren_01.mkv", TargetName: "Rel/Frieren - S01E01.mkv"},
					{SourceName: "Rel/Audio/Frieren_01.mka", TargetName: "Rel/Frieren - S01E01.ru.AniLibria.mka"},
					{SourceName: "Rel/Subs/Frieren_01.ass", TargetName: "Rel/Frieren - S01E01.ru.SovetRomantica.ass"},
				},
			},
		},
		Title:         "Frieren",
		Season:        1,
		Strategy:      domain.StrategyFlatRename,
		CustomPattern: "Frieren_%e%*",
		SavePath:      savePath,
		PlanJSON:      mustMarshal(plan),
	}

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-af"] = domain.PostActionTorrentView{
		Hash: "h-af", Present: true, SavePath: savePath,
		Files: []domain.InputSnapshotFile{
			{Path: "Rel/Frieren - S01E01.mkv"},
			{Path: "Rel/Frieren - S01E01.ru.AniLibria.mka"},
			{Path: "Rel/Frieren - S01E01.ru.SovetRomantica.ass"},
		},
	}
	svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

	out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "Sousou no Frieren", Season: "2",
	})
	if err != nil {
		t.Fatalf("flat_rename ApplyRename failed: %v", err)
	}
	if !out.Completed || len(torrents.renames) != 3 {
		t.Fatalf("expected 3 renames, got %+v / %+v", out, torrents.renames)
	}
	gotTargets := make(map[string]bool)
	for _, rn := range torrents.renames {
		gotTargets[rn[1]] = true
	}
	for _, want := range []string{
		"Rel/Sousou no Frieren - S02E01.mkv",
		"Rel/Sousou no Frieren - S02E01.ru.AniLibria.mka",
		"Rel/Sousou no Frieren - S02E01.ru.SovetRomantica.ass",
	} {
		if !gotTargets[want] {
			t.Fatalf("missing expected target %q in %+v", want, torrents.renames)
		}
	}
}

func TestRename_AnimeRemuxMovesDirectoryAndRecreatesNFO(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	savePath := filepath.Join(tmp, "downloads")
	mediaRoot := filepath.Join(tmp, "media")
	oldDir := filepath.Join(mediaRoot, "Old Anime", "Season 01")
	oldEp := filepath.Join(oldDir, "Old Anime - S01E01.mkv")
	oldPoster := filepath.Join(oldDir, "poster.jpg")
	oldExtra := filepath.Join(oldDir, "extras", "NCOP.mkv")
	oldNFO := filepath.Join(oldDir, "Old Anime - S01E01.nfo")

	plan := domain.AnimeEnrichmentPlan{
		TorrentHash: "h-ar",
		Title:       "Old Anime",
		SeasonCode:  "S01",
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				VideoSourcePath: "src/ep01.mkv",
				Tracks:          []domain.AnimeEpisodeTrackPlan{{Kind: domain.AnimeTrackKindAudio, SourcePath: "src/ep01.mka", Language: "ru", Group: "Dub"}},
			},
		},
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux"}
	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: key, TorrentHash: "h-ar", Revision: "rev-1"},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    oldDir,
				Scopes: []domain.HistoryScope{
					{Root: mediaRoot, MediaRoot: mediaRoot, PrivateDirs: []string{filepath.Join(oldDir, "extras"), oldDir, filepath.Dir(oldDir)}},
				},
				Renames: []domain.HistoryRename{
					{SourceName: "src/ep01.mkv", TargetName: oldEp},
				},
			},
			Artifacts: []domain.ExternalArtifact{
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ar", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEp, SourcePath: "src/ep01.mkv"},
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ar", Kind: domain.ArtifactRemuxPoster, FilePath: oldPoster, SourcePath: "src/poster.jpg"},
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ar", Kind: domain.ArtifactRemuxExtra, FilePath: oldExtra, SourcePath: "src/extras/NCOP.mkv"},
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ar", Kind: domain.ArtifactNFOFile, FilePath: oldNFO},
			},
		},
		Title:      "Old Anime",
		Season:     1,
		Strategy:   domain.StrategyRemux,
		SavePath:   savePath,
		TargetPath: oldDir,
		PlanJSON:   mustMarshal(plan),
	}

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.inspectErr = errors.New("qb must not be called")
	files := newFakeFiles()
	files.existing[oldEp] = []byte("mkv")
	files.existing[oldPoster] = []byte("jpg")
	files.existing[oldExtra] = []byte("ncop")
	files.existing[oldNFO] = []byte("nfo")

	svc := makeTestService(repo, torrents, nil, files, newFakeGuard())

	out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key: key, Revision: "rev-1", Title: "New Anime", Season: "2",
	})
	if err != nil {
		t.Fatalf("remux ApplyRename failed: %v", err)
	}
	newDir := filepath.Join(mediaRoot, "New Anime", "Season 02")
	if !out.Completed || out.NewTargetDir != newDir {
		t.Fatalf("unexpected remux outcome: %+v", out)
	}
	if torrents.inspectCalls != 0 || len(torrents.renames) != 0 {
		t.Fatal("remux must not touch qBittorrent")
	}
	newEp := filepath.Join(newDir, "New Anime - S02E01.mkv")
	requireFilesPresent(t, files,
		newEp,
		filepath.Join(newDir, "poster.jpg"),
		filepath.Join(newDir, "extras", "NCOP.mkv"),
	)
	if _, ok := files.writtenNFO[filepath.Join(newDir, "New Anime - S02E01.nfo")]; !ok {
		t.Fatal("expected NFO recreated in new target dir")
	}
	if len(files.cleanedDirs) != 3 {
		t.Fatalf("expected old private dirs cleaned up, got %v", files.cleanedDirs)
	}
	updated, _ := repo.GetCompletedForPostActions(ctx, key)
	assertRemuxEpisodeUpdated(t, updated, newDir, newEp, "src/ep01.mkv")
}

func findRemuxEpisodeArtifact(artifacts []domain.ExternalArtifact) *domain.ExternalArtifact {
	for i := range artifacts {
		if artifacts[i].Kind == domain.ArtifactRemuxEpisode {
			return &artifacts[i]
		}
	}
	return nil
}

func requireFilesPresent(t *testing.T, files *fakeFiles, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, ok := files.existing[p]; !ok {
			t.Fatalf("expected file at %s", p)
		}
	}
}

func assertRemuxEpisodeUpdated(t *testing.T, updated *domain.PostActionRecord, wantDir, wantEpPath, wantSource string) {
	t.Helper()
	if updated.TargetPath != wantDir {
		t.Fatalf("unexpected target path: got %q, want %q", updated.TargetPath, wantDir)
	}
	if len(updated.Completed.Fact.Renames) == 0 || updated.Completed.Fact.Renames[0].SourceName != wantSource {
		t.Fatalf("expected original SourceName %q preserved, got %+v", wantSource, updated.Completed.Fact.Renames)
	}
	epArt := findRemuxEpisodeArtifact(updated.Completed.Artifacts)
	if epArt == nil || epArt.FilePath != wantEpPath || epArt.SourcePath != wantSource {
		t.Fatalf("expected remux episode artifact moved to %q with source %q, got %+v", wantEpPath, wantSource, epArt)
	}
}

func TestResolveTorrentRenameSequence_ChainsAndCycles(t *testing.T) {
	t.Run("chain A->B, B->C runs B->C first", func(t *testing.T) {
		seq := resolveTorrentRenameSequence([]orderedRenameStep{
			{from: testRenamePathA, to: testRenamePathB},
			{from: testRenamePathB, to: testRenamePathC},
		})
		if len(seq) != 2 || seq[0].from != testRenamePathB || seq[1].from != testRenamePathA {
			t.Fatalf("unexpected chain sequence: %+v", seq)
		}
	})

	t.Run("cycle A<->B uses temp file in same dir", func(t *testing.T) {
		seq := resolveTorrentRenameSequence([]orderedRenameStep{
			{from: testRenamePathA, to: testRenamePathB},
			{from: testRenamePathB, to: testRenamePathA},
		})
		if len(seq) != 3 {
			t.Fatalf("expected 3 steps for 2-cycle, got %+v", seq)
		}
		if !strings.HasPrefix(seq[0].to, "dir/.zamazka-tmp-") {
			t.Fatalf("expected temp file in same dir, got %q", seq[0].to)
		}
		if seq[1].from != testRenamePathB || seq[1].to != testRenamePathA {
			t.Fatalf("expected B->A second, got %+v", seq[1])
		}
		if seq[2].from != seq[0].to || seq[2].to != testRenamePathB {
			t.Fatalf("expected tmp->B third, got %+v", seq[2])
		}
	})
}

func TestRename_PartialFailuresAndConflicts(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "series")

	t.Run("qb rename fails on step 2 stops without db commit", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-part"}
		rec := makeSerialRecord("s-part", "h-p", savePath,
			[]domain.HistoryRename{
				{SourceName: "Show.S01E01.mkv", TargetName: "Show - S01E01.mkv"},
				{SourceName: "Show.S01E02.mkv", TargetName: "Show - S01E02.mkv"},
			},
			[]domain.SeriesRenameChange{
				{EpisodeNumber: 1, SourcePath: "Show.S01E01.mkv", TargetPath: "Show - S01E01.mkv"},
				{EpisodeNumber: 2, SourcePath: "Show.S01E02.mkv", TargetPath: "Show - S01E02.mkv"},
			},
		)
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.renameFailAt = 2
		torrents.views["h-p"] = domain.PostActionTorrentView{
			Hash: "h-p", Present: true, SavePath: savePath,
			Files: []domain.InputSnapshotFile{{Path: "Show - S01E01.mkv"}, {Path: "Show - S01E02.mkv"}},
		}
		svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

		out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{Key: key, Revision: "rev-1", Title: "Renamed", Season: "1"})
		if !errors.Is(err, domain.ErrPostActionPartialFailure) {
			t.Fatalf("expected ErrPostActionPartialFailure, got %v", err)
		}
		if out.Completed || out.HistoryUpdated || len(out.ExecutedSteps) != 1 || len(out.RemainingSteps) != 1 {
			t.Fatalf("unexpected partial outcome: %+v", out)
		}
		if len(repo.updateCalls) != 0 {
			t.Fatal("DB must not be updated when torrent rename fails mid-way")
		}
	})

	t.Run("nfo recreation fails after renames commits files and reports partial", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-nfo-fail"}
		oldNFO := filepath.Join(savePath, "Show - S01E01.nfo")
		rec := makeSerialRecord("s-nfo-fail", "h-nf", savePath,
			[]domain.HistoryRename{{SourceName: "Show.S01E01.mkv", TargetName: "Show - S01E01.mkv"}},
			[]domain.SeriesRenameChange{{EpisodeNumber: 1, SourcePath: "Show.S01E01.mkv", TargetPath: "Show - S01E01.mkv"}},
		)
		rec.Completed.Artifacts = []domain.ExternalArtifact{
			{ContentType: domain.CategorySerial, TorrentHash: "h-nf", Kind: domain.ArtifactNFOFile, FilePath: oldNFO},
		}
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["h-nf"] = domain.PostActionTorrentView{
			Hash: "h-nf", Present: true, SavePath: savePath,
			Files: []domain.InputSnapshotFile{{Path: "Show - S01E01.mkv"}},
		}
		files := newFakeFiles()
		files.writeNFOErr = errors.New("disk full")
		svc := makeTestService(repo, torrents, nil, files, newFakeGuard())

		out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{Key: key, Revision: "rev-1", Title: "Renamed", Season: "1"})
		if !errors.Is(err, domain.ErrPostActionPartialFailure) {
			t.Fatalf("expected ErrPostActionPartialFailure, got %v", err)
		}
		if out.Completed || !out.HistoryUpdated {
			t.Fatalf("expected Completed=false, HistoryUpdated=true, got %+v", out)
		}
	})

	t.Run("db commit fails after external rename returns ExternalSucceeded", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-dbfail"}
		rec := makeKinoRecord("k-dbfail", "h-db", savePath, "Old.mkv", "Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		repo.updateErr = errors.New("sqlite locked")
		torrents := newFakeTorrents()
		torrents.views["h-db"] = domain.PostActionTorrentView{
			Hash: "h-db", Present: true, SavePath: savePath,
			Files: []domain.InputSnapshotFile{{Path: "Matrix (1999).mkv"}},
		}
		svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

		out, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{Key: key, Revision: "rev-1", Title: "New Matrix", Year: "1999"})
		if !errors.Is(err, domain.ErrPostActionHistorySaveFailed) {
			t.Fatalf("expected ErrPostActionHistorySaveFailed, got %v", err)
		}
		if !out.ExternalSucceeded || out.HistoryUpdated || out.Completed {
			t.Fatalf("unexpected outcome: %+v", out)
		}
	})

	t.Run("stale revision rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-rev"}
		rec := makeKinoRecord("k-rev", "h-rev", savePath, "Old.mkv", "Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		_, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{Key: key, Revision: "stale", Title: "New"})
		if !errors.Is(err, domain.ErrHistoryRevisionConflict) {
			t.Fatalf("expected ErrHistoryRevisionConflict, got %v", err)
		}
	})
}

func TestRename_AnimeRemuxRepeatedRenamePreservesReparsedEpisodeAndHandlesTitleWithE(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	savePath := filepath.Join(tmp, "downloads")
	mediaRoot := filepath.Join(tmp, "media")
	oldDir := filepath.Join(mediaRoot, "Area E51", "Season 01")
	oldEp := filepath.Join(oldDir, "Area E51 - S01E01.mkv")
	oldNFO := filepath.Join(oldDir, "Area E51 - S01E01.nfo")
	origVideo := "src/[Sub] Area E51 - 13.mkv"

	plan := domain.AnimeEnrichmentPlan{
		TorrentHash: "h-ae51",
		Title:       "Area E51",
		SeasonCode:  "S01",
		Episodes: []domain.AnimeEpisodePlan{
			{EpisodeNumber: 1, VideoSourcePath: origVideo},
		},
	}
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-e51"}
	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: key, TorrentHash: "h-ae51", Revision: "rev-1"},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    oldDir,
				Scopes:        []domain.HistoryScope{{Root: mediaRoot, MediaRoot: mediaRoot, PrivateDirs: []string{oldDir, filepath.Dir(oldDir)}}},
				Renames:       []domain.HistoryRename{{SourceName: origVideo, TargetName: oldEp}},
			},
			Artifacts: []domain.ExternalArtifact{
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ae51", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEp, SourcePath: origVideo},
				{ContentType: domain.CategoryAnime, TorrentHash: "h-ae51", Kind: domain.ArtifactNFOFile, FilePath: oldNFO},
			},
		},
		Title:      "Area E51",
		Season:     1,
		Strategy:   domain.StrategyRemux,
		SavePath:   savePath,
		TargetPath: oldDir,
		PlanJSON:   mustMarshal(plan),
	}

	repo := newFakeRepo()
	repo.seed(rec)
	files := newFakeFiles()
	files.existing[oldEp] = []byte("mkv")
	files.existing[oldNFO] = []byte("nfo")
	svc := makeTestService(repo, newFakeTorrents(), nil, files, newFakeGuard())

	// 1. Повторный разбор паттерном меняет номер эпизода с 01 на 13.
	out1, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key:      key,
		Revision: "rev-1",
		Title:    "Area E51",
		Season:   "S01",
		Pattern:  "[%*] Area E51 - %e",
	})
	if err != nil {
		t.Fatalf("first remux rename failed: %v", err)
	}
	ep13Path := filepath.Join(oldDir, "Area E51 - S01E13.mkv")
	requireFilesPresent(t, files, ep13Path)

	// 2. Повторная правка только названия (без смены паттерна) сохраняет E13, а не E51 из названия и не E01 из plan_json.
	out2, err := svc.ApplyRename(ctx, &domain.PostActionRenameRequest{
		Key:      key,
		Revision: out1.NewRevision,
		Title:    "Area E52",
		Season:   "S01",
	})
	if err != nil {
		t.Fatalf("second remux rename failed: %v", err)
	}
	newDir := filepath.Join(mediaRoot, "Area E52", "Season 01")
	finalEp := filepath.Join(newDir, "Area E52 - S01E13.mkv")
	finalNFO := filepath.Join(newDir, "Area E52 - S01E13.nfo")
	if !out2.Completed || out2.NewTargetDir != newDir {
		t.Fatalf("unexpected second rename outcome: %+v", out2)
	}
	requireFilesPresent(t, files, finalEp)
	writtenNFO := files.writtenNFO[finalNFO]
	if writtenNFO == nil || writtenNFO.ShowTitle != "Area E52" || writtenNFO.Episode != 13 {
		t.Fatalf("unexpected recreated NFO: %+v", writtenNFO)
	}
	updated, _ := repo.GetCompletedForPostActions(ctx, key)
	assertRemuxEpisodeUpdated(t, updated, newDir, finalEp, origVideo)
}

type hookPostActionTorrents struct {
	*fakeTorrents
	onRename func(ctx context.Context, call int) error
	calls    int
}

func (h *hookPostActionTorrents) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	h.calls++
	if h.onRename != nil {
		if err := h.onRename(ctx, h.calls); err != nil {
			return err
		}
	}
	return h.fakeTorrents.RenameFile(ctx, hash, oldPath, newPath)
}

func newDetachRenameFixture(t *testing.T) (domain.HistoryKey, *fakeRepo, *fakeTorrents, *fakeFiles, *fakeGuard) {
	t.Helper()
	savePath := filepath.Join(t.TempDir(), "series")
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-detach"}
	renames := []domain.HistoryRename{
		{SourceName: "Show.S01E01.mkv", TargetName: "Show - S01E01.mkv"},
		{SourceName: "Show.S01E02.mkv", TargetName: "Show - S01E02.mkv"},
	}
	changes := []domain.SeriesRenameChange{
		{SourcePath: "Show.S01E01.mkv", TargetPath: "Show - S01E01.mkv", EpisodeNumber: 1},
		{SourcePath: "Show.S01E02.mkv", TargetPath: "Show - S01E02.mkv", EpisodeNumber: 2},
	}
	rec := makeSerialRecord("s-detach", "h-s", savePath, renames, changes)
	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-s"] = domain.PostActionTorrentView{
		Hash:     "h-s",
		Present:  true,
		SavePath: savePath,
		Files: []domain.InputSnapshotFile{
			{Path: "Show - S01E01.mkv", Size: 100},
			{Path: "Show - S01E02.mkv", Size: 100},
		},
	}
	return key, repo, torrents, newFakeFiles(), newFakeGuard()
}

func makeDetachRenameService(lifeCtx context.Context, repo *fakeRepo, torrents TorrentOperations, files *fakeFiles, guard *fakeGuard) *Service {
	mp, sp, ap := newTestParsers()
	svc, err := NewService(&Dependencies{
		Repo:         repo,
		Torrents:     torrents,
		Files:        files,
		Guard:        guard,
		MovieParser:  mp,
		SeriesParser: sp,
		AnimeParser:  ap,
		LifecycleCtx: lifeCtx,
	})
	if err != nil {
		panic(err)
	}
	return svc
}

func TestRename_DetachedFromRequestContext(t *testing.T) {
	t.Run("canceling request context mid-rename finishes all renames and updates history", func(t *testing.T) {
		key, repo, baseTorrents, files, guard := newDetachRenameFixture(t)
		reqCtx, cancelReq := context.WithCancel(t.Context())
		defer cancelReq()

		torrents := &hookPostActionTorrents{
			fakeTorrents: baseTorrents,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelReq()
				}
				return ctx.Err()
			},
		}
		svc := makeDetachRenameService(t.Context(), repo, torrents, files, guard)

		out, err := svc.ApplyRename(reqCtx, &domain.PostActionRenameRequest{
			Key: key, Revision: "rev-1", Title: "New Show", Season: "S01",
		})
		if err != nil || !out.Completed || !out.HistoryUpdated {
			t.Fatalf("expected detached rename completion, got %+v / %v", out, err)
		}
		if len(baseTorrents.renames) != 2 || len(repo.updateCalls) != 1 {
			t.Fatalf("expected 2 renames and 1 history update, got %d / %d", len(baseTorrents.renames), len(repo.updateCalls))
		}
	})

	t.Run("canceling lifecycle context stops remaining renames", func(t *testing.T) {
		key, repo, baseTorrents, files, guard := newDetachRenameFixture(t)
		lifeCtx, cancelLife := context.WithCancel(t.Context())
		defer cancelLife()

		torrents := &hookPostActionTorrents{
			fakeTorrents: baseTorrents,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelLife()
					return nil
				}
				return ctx.Err()
			},
		}
		svc := makeDetachRenameService(lifeCtx, repo, torrents, files, guard)

		_, err := svc.ApplyRename(t.Context(), &domain.PostActionRenameRequest{
			Key: key, Revision: "rev-1", Title: "New Show", Season: "S01",
		})
		if !errors.Is(err, domain.ErrPostActionPartialFailure) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected partial failure wrapping context.Canceled, got %v", err)
		}
		if len(baseTorrents.renames) != 1 || len(repo.updateCalls) != 0 {
			t.Fatalf("expected 1 rename and 0 history updates, got %d / %d", len(baseTorrents.renames), len(repo.updateCalls))
		}
	})

	t.Run("already canceled request context aborts before any rename", func(t *testing.T) {
		key, repo, baseTorrents, files, guard := newDetachRenameFixture(t)
		reqCtx, cancelReq := context.WithCancel(t.Context())
		cancelReq()

		svc := makeDetachRenameService(t.Context(), repo, baseTorrents, files, guard)
		_, err := svc.ApplyRename(reqCtx, &domain.PostActionRenameRequest{
			Key: key, Revision: "rev-1", Title: "New Show", Season: "S01",
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if len(baseTorrents.renames) != 0 || len(repo.updateCalls) != 0 {
			t.Fatalf("expected zero mutations, got renames=%d updates=%d", len(baseTorrents.renames), len(repo.updateCalls))
		}
	})
}
