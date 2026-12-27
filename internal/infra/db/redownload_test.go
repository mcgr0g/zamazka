package db

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func makeRedownloadAnimeRow(id, hash, title string, strategy domain.AnimeStrategy, status domain.AnimeProcessingStatus, applied bool) *domain.Anime {
	row := testAnimeRow(id, hash, title, string(strategy))
	row.ProcessingStatus = string(status)
	row.Applied = applied
	return row
}

func TestRepositoryListCompletedHashesAndIsCompletedHash(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	_, err := repo.SaveCompletedKino(ctx, testKinoRow("k-done", "h-k-done", "Film"), testHistoryFact("Film"))
	require.NoError(t, err)

	serialRow := &domain.Serial{
		ID: "s-done", TorrentHash: "h-s-done", Title: "Show", Mode: "auto",
		Applied: true, Orphaned: true, SavePath: "/dl/series",
	}
	_, err = repo.SaveCompletedSerial(ctx, serialRow, testHistoryFact("Show"))
	require.NoError(t, err)

	flatRow := makeRedownloadAnimeRow("a-flat", "h-a-flat", "Flat", domain.StrategyFlatRename, domain.StatusCompleted, true)
	_, err = repo.SaveCompletedFlatRename(ctx, flatRow, testHistoryFact("Flat"), nil)
	require.NoError(t, err)

	// Incomplete / failed / staged rows must NOT be returned.
	require.NoError(t, repo.SaveAnime(ctx, makeRedownloadAnimeRow("a-proc", "h-a-proc", "Proc", domain.StrategyRemux, domain.StatusProcessing, false)))
	require.NoError(t, repo.SaveAnime(ctx, makeRedownloadAnimeRow("a-fail", "h-a-fail", "Fail", domain.StrategyRemux, domain.StatusFailed, false)))
	require.NoError(t, repo.SaveAnime(ctx, makeRedownloadAnimeRow("a-staged", "h-a-staged", "Staged", domain.StrategyRemux, domain.StatusProcessing, false)))
	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: "h-a-staged", Tag: "zamazano", Fact: *testHistoryFact("Staged"),
	})
	require.NoError(t, err)

	hashes, err := repo.ListCompletedHashes(ctx)
	require.NoError(t, err)
	require.Len(t, hashes, 3)
	require.Contains(t, hashes, "h-k-done")
	require.Contains(t, hashes, "h-s-done")
	require.Contains(t, hashes, "h-a-flat")

	for _, h := range []string{"h-k-done", "h-s-done", "h-a-flat"} {
		ok, checkErr := repo.IsCompletedHash(ctx, h)
		require.NoError(t, checkErr)
		require.True(t, ok, "expected %s completed", h)
	}
	for _, h := range []string{"", "h-missing", "h-a-proc", "h-a-fail", "h-a-staged"} {
		ok, checkErr := repo.IsCompletedHash(ctx, h)
		require.NoError(t, checkErr)
		require.False(t, ok, "expected %s NOT completed", h)
	}
}

func TestRepositoryListCompletedForRedownload(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	snap := domain.BuildInputSnapshot("h-s-orph", []domain.InputSnapshotFile{
		{Path: "Show [1-8]/ep01.mkv", Size: 100},
	}, "v1", "v1")
	planBytes, err := json.Marshal(domain.SeriesRenamePlan{
		TorrentHash: "h-s-orph", Title: "Show", Snapshot: snap,
	})
	require.NoError(t, err)

	serialRow := &domain.Serial{
		ID: "s-orph", TorrentHash: "h-s-orph", Title: "Show", CustomPattern: "%t %e",
		Mode: "manual", Applied: true, Orphaned: true, SavePath: "/dl/series",
		PlanJSON: string(planBytes), PlanDigest: domain.ComputePlanDigest(planBytes),
	}
	_, err = repo.SaveCompletedSerial(ctx, serialRow, testHistoryFact("Show"))
	require.NoError(t, err)

	// Unapplied row must be excluded.
	require.NoError(t, repo.SaveSerial(ctx, &domain.Serial{
		ID: "s-draft", TorrentHash: "h-s-draft", Title: "Draft", Mode: "auto", Applied: false, SavePath: "/dl/sonarr",
	}))

	cands, err := repo.ListCompletedForRedownload(ctx, domain.CategorySerial)
	require.NoError(t, err)
	require.Len(t, cands, 1)
	require.Equal(t, "h-s-orph", cands[0].TorrentHash)
	require.True(t, cands[0].Orphaned)
	require.Equal(t, "%t %e", cands[0].CustomPattern)
	require.Len(t, cands[0].Snapshot.Files, 1)
	require.Equal(t, int64(100), cands[0].Snapshot.Files[0].Size)
}

func TestRepositoryReplaceCompletedHashesAndExternalFiles(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	saveRoot := filepath.FromSlash("/dl/series")
	oldFolder := filepath.FromSlash("/dl/series/Show [1-8]")
	newFolder := filepath.FromSlash("/dl/series/Show [1-10]")
	posterPath := filepath.Join(oldFolder, "poster.jpg")
	nfoPath := filepath.Join(oldFolder, "ep01.nfo")

	oldSnap := domain.BuildInputSnapshot("h-old", []domain.InputSnapshotFile{{Path: "Show [1-8]/ep01.mkv", Size: 100}}, "v1", "v1")
	oldPlanBytes, err := json.Marshal(domain.SeriesRenamePlan{TorrentHash: "h-old", Title: "Show", Snapshot: oldSnap})
	require.NoError(t, err)

	oldFact := testHistoryFact("Show")
	oldFact.Scopes = []domain.HistoryScope{{Root: saveRoot, PrivateDirs: []string{oldFolder}}}
	oldFact.Files = []domain.HistoryFactFile{
		{Kind: domain.ArtifactPosterFile, Path: posterPath, Identity: domain.FileIdentity{Size: 10, ModTimeUnixNano: 100}},
		{Kind: domain.ArtifactNFOFile, Path: nfoPath, Identity: domain.FileIdentity{Size: 20, ModTimeUnixNano: 200}},
	}
	oldFact.Summary.HasPoster = true
	oldFact.Summary.HasNFO = true

	key, err := repo.SaveCompletedSerial(ctx, &domain.Serial{
		ID: "s-1", TorrentHash: "h-old", Title: "Show", PosterURL: "https://example.com/p.jpg",
		Mode: "manual", Applied: true, Orphaned: true, SavePath: saveRoot, PlanJSON: string(oldPlanBytes),
	}, oldFact)
	require.NoError(t, err)

	entry, err := repo.GetCompleted(ctx, key)
	require.NoError(t, err)

	// Stale revision must fail without changing the row.
	_, _, err = repo.ReplaceCompletedSerialHash(ctx, &domain.HistoryReplaceTarget{
		Key: key, OldHash: "h-old", ExpectedRevision: "stale",
	}, &domain.Serial{TorrentHash: "h-new", Title: "Show", Mode: "auto", SavePath: saveRoot}, testHistoryFact("Show"))
	require.ErrorIs(t, err, domain.ErrRedownloadRevisionConflict)
	require.ErrorIs(t, err, domain.ErrHistoryRevisionConflict)

	// Root folder unchanged: poster_file and nfo_file stay retained and rebound to h-same.
	samePlanBytes, err := json.Marshal(domain.SeriesRenamePlan{
		TorrentHash: "h-same", Title: "Show",
		Snapshot: domain.BuildInputSnapshot("h-same", []domain.InputSnapshotFile{{Path: "Show [1-8]/ep01.mkv", Size: 120}}, "v1", "v1"),
	})
	require.NoError(t, err)

	sameFact := testHistoryFact("Show")
	sameFact.Scopes = []domain.HistoryScope{{Root: saveRoot, PrivateDirs: []string{oldFolder}}}
	sameKey, supersededSame, err := repo.ReplaceCompletedSerialHash(ctx, &domain.HistoryReplaceTarget{
		Key: key, OldHash: "h-old", ExpectedRevision: entry.Summary.Revision,
	}, &domain.Serial{
		TorrentHash: "h-same", Title: "Show", Mode: "auto", SavePath: saveRoot, PlanJSON: string(samePlanBytes),
	}, sameFact)
	require.NoError(t, err)
	require.Equal(t, key, sameKey)
	require.Empty(t, supersededSame)

	afterSame, err := repo.GetCompleted(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "h-same", afterSame.Summary.TorrentHash)
	require.True(t, afterSame.Summary.HasPoster)
	require.True(t, afterSame.Summary.HasNFO)
	require.Len(t, afterSame.Artifacts, 2)
	rowAfterSame, err := repo.GetSerialByHash(ctx, "h-same")
	require.NoError(t, err)
	require.False(t, rowAfterSame.Orphaned)
	require.Equal(t, "https://example.com/p.jpg", rowAfterSame.PosterURL)

	// Root folder changed ([1-8] -> [1-10]): old poster/nfo become supersededScopes.
	renamedPlanBytes, err := json.Marshal(domain.SeriesRenamePlan{
		TorrentHash: "h-renamed", Title: "Show",
		Snapshot: domain.BuildInputSnapshot("h-renamed", []domain.InputSnapshotFile{{Path: "Show [1-10]/ep01.mkv", Size: 120}}, "v1", "v1"),
	})
	require.NoError(t, err)

	_, supersededRenamed, err := repo.ReplaceCompletedSerialHash(ctx, &domain.HistoryReplaceTarget{
		Key: key, OldHash: "h-same", ExpectedRevision: afterSame.Summary.Revision,
	}, &domain.Serial{
		TorrentHash: "h-renamed", Title: "Show", Mode: "auto", SavePath: saveRoot, PlanJSON: string(renamedPlanBytes),
	}, testHistoryFact("Show"))
	require.NoError(t, err)
	require.Len(t, supersededRenamed, 1)
	require.Equal(t, saveRoot, supersededRenamed[0].Root)
	require.Len(t, supersededRenamed[0].Paths, 2)
	require.Equal(t, []string{oldFolder}, supersededRenamed[0].PrivateDirs)
	require.NotEqual(t, newFolder, oldFolder)

	oldArts, err := repo.ListExternalArtifacts(ctx, domain.CategorySerial, "h-same")
	require.NoError(t, err)
	require.Empty(t, oldArts)
}

func TestRepositoryReplaceCompletedKinoAndFlatRenameHash(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	kKey, err := repo.SaveCompletedKino(ctx, testKinoRow("k-1", "hk-old", "Dune"), testHistoryFact("Dune"))
	require.NoError(t, err)
	kEntry, err := repo.GetCompleted(ctx, kKey)
	require.NoError(t, err)

	gotKKey, _, err := repo.ReplaceCompletedKinoHash(ctx, &domain.HistoryReplaceTarget{
		Key: kKey, OldHash: "hk-old", ExpectedRevision: kEntry.Summary.Revision,
	}, &domain.Kino{
		TorrentHash: "hk-new", Title: "Dune", Year: "2021", Mode: "auto", SavePath: "/dl/movie",
	}, testHistoryFact("Dune"))
	require.NoError(t, err)
	require.Equal(t, kKey, gotKKey)

	items, err := repo.ListCompleted(ctx, domain.CategoryKino)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "hk-new", items[0].TorrentHash)

	oldIgn := filepath.FromSlash("/dl/ani-ready/Show [1-8]/Fonts/.ignore")
	newIgn := filepath.FromSlash("/dl/ani-ready/Show [1-10]/Fonts/.ignore")
	flatFact := testHistoryFact("Frieren")
	flatFact.Scopes = []domain.HistoryScope{{Root: filepath.FromSlash("/dl/ani-ready")}}
	aKey, err := repo.SaveCompletedFlatRename(ctx, makeRedownloadAnimeRow("a-1", "ha-old", "Frieren", domain.StrategyFlatRename, domain.StatusCompleted, true), flatFact, []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "ha-old", Kind: domain.ArtifactIgnoreFile, FilePath: oldIgn, Identity: domain.FileIdentity{Size: 0, ModTimeUnixNano: 55}},
	})
	require.NoError(t, err)
	aEntry, err := repo.GetCompleted(ctx, aKey)
	require.NoError(t, err)

	gotAKey, sup, err := repo.ReplaceCompletedFlatRenameHash(ctx, &domain.HistoryReplaceTarget{
		Key: aKey, OldHash: "ha-old", ExpectedRevision: aEntry.Summary.Revision,
	}, &domain.Anime{
		TorrentHash: "ha-new", Title: "Frieren", Season: 1, Strategy: string(domain.StrategyFlatRename),
		Mode: "auto", SavePath: filepath.FromSlash("/dl/ani-ready"),
	}, testHistoryFact("Frieren"), []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "ha-new", Kind: domain.ArtifactIgnoreFile, FilePath: newIgn, Identity: domain.FileIdentity{Size: 0, ModTimeUnixNano: 66}},
	})
	require.NoError(t, err)
	require.Equal(t, aKey, gotAKey)
	require.Len(t, sup, 1)
	require.Len(t, sup[0].Paths, 1)
	require.Equal(t, oldIgn, sup[0].Paths[0].Path)
	artsNew, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, "ha-new")
	require.NoError(t, err)
	require.Len(t, artsNew, 1)
	require.Equal(t, newIgn, artsNew[0].FilePath)
}

func TestRepositoryPublishRemuxCompletionReplaceHistory(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	oldRow := makeRedownloadAnimeRow("a-orig", "ha-remux-old", "Frieren", domain.StrategyRemux, domain.StatusCompleted, true)
	oldRow.Orphaned = true
	oldRow.PosterURL = "https://example.com/old-poster.jpg"
	origKey, err := repo.SaveCompletedFlatRename(ctx, oldRow, testHistoryFactAt("Frieren", time.Unix(100, 0).UTC()), []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "ha-remux-old", Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/Frieren/ep1.mkv", Identity: domain.FileIdentity{Size: 1000, ModTimeUnixNano: 1}},
	})
	require.NoError(t, err)
	origEntry, err := repo.GetCompleted(ctx, origKey)
	require.NoError(t, err)

	// Temporary staging row for new hash.
	tempRow := makeRedownloadAnimeRow("a-temp", "ha-remux-new", "Frieren", domain.StrategyRemux, domain.StatusProcessing, false)
	tempRow.PlanJSON = `{"title":"Frieren","v":2}`
	tempRow.PlanDigest = "digest-v2"
	require.NoError(t, repo.SaveAnime(ctx, tempRow))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "ha-remux-new", domain.AnimeCompletedEpisodeRecord{EpisodeNumber: 2, TargetName: "ep2", TargetFilePath: "/media/Frieren/ep2.mkv"}))

	replaceTarget := &domain.HistoryReplaceTarget{
		Key: origKey, OldHash: "ha-remux-old", ExpectedRevision: origEntry.Summary.Revision,
	}
	stageFact := testHistoryFactAt("Frieren", time.Unix(200, 0).UTC())
	stageFact.Files = []domain.HistoryFactFile{
		{Kind: domain.ArtifactRemuxEpisode, Path: "/media/Frieren/ep2.mkv", Identity: domain.FileIdentity{Size: 2000, ModTimeUnixNano: 2}},
	}
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: "ha-remux-new", Tag: "zamazano", Fact: *stageFact, ReplaceHistory: replaceTarget,
	})
	require.NoError(t, err)

	// Verify ReplaceHistory round-trips through GetRemuxFinalization and ListRemuxFinalizations.
	gotStage, err := repo.GetRemuxFinalization(ctx, "ha-remux-new")
	require.NoError(t, err)
	require.NotNil(t, gotStage.ReplaceHistory)
	require.Equal(t, *replaceTarget, *gotStage.ReplaceHistory)

	listed, err := repo.ListRemuxFinalizations(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.NotNil(t, listed[0].ReplaceHistory)

	// Publish transfers into existing id, updates hash, clears orphaned, deletes temp row and old artifacts.
	pubKey, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)
	require.Equal(t, origKey, pubKey)

	allAnime, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, allAnime, 1)
	require.Equal(t, "ha-remux-new", allAnime[0].TorrentHash)
	require.Equal(t, origKey.ID, allAnime[0].Key.ID)

	updatedRow, err := repo.GetAnimeByHash(ctx, "ha-remux-new")
	require.NoError(t, err)
	require.Equal(t, origKey.ID, updatedRow.ID)
	require.False(t, updatedRow.Orphaned)
	require.Equal(t, "https://example.com/old-poster.jpg", updatedRow.PosterURL)
	require.Equal(t, "digest-v2", updatedRow.PlanDigest)

	_, err = repo.GetAnimeByHash(ctx, "ha-remux-old")
	require.Error(t, err)
	oldArts, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, "ha-remux-old")
	require.NoError(t, err)
	require.Empty(t, oldArts)
	newArts, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, "ha-remux-new")
	require.NoError(t, err)
	require.Len(t, newArts, 1)
}
