package postactions

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"zamazka/internal/domain"
)

func TestNFO_RejectsKinoAndMultipleEpisodes(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "series")

	t.Run("kino rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-nfo"}
		rec := makeKinoRecord("k-nfo", "h-kn", savePath, "Movie.mkv", "Movie (2020).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		_, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"})
		if !errors.Is(err, domain.ErrPostActionNFONotEligible) {
			t.Fatalf("expected ErrPostActionNFONotEligible for kino, got %v", err)
		}
	})

	t.Run("serial with 2 episodes rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-2ep"}
		rec := makeSerialRecord("s-2ep", "h-2", savePath,
			[]domain.HistoryRename{
				{SourceName: "s01e01.mkv", TargetName: "Show - S01E01.mkv"},
				{SourceName: "s01e02.mkv", TargetName: "Show - S01E02.mkv"},
			},
			nil,
		)
		repo := newFakeRepo()
		repo.seed(rec)
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		_, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"})
		if !errors.Is(err, domain.ErrPostActionNFONotEligible) {
			t.Fatalf("expected ErrPostActionNFONotEligible for 2 episodes, got %v", err)
		}
	})
}

func TestNFO_SerialSingleEpisodeLifecycle(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "series")
	key := domain.HistoryKey{ContentType: domain.CategorySerial, ID: "s-1ep"}
	rec := makeSerialRecord("s-1ep", "h-1", savePath,
		[]domain.HistoryRename{{SourceName: "s01e01.mkv", TargetName: "Show - S01E01.mkv"}},
		[]domain.SeriesRenameChange{{EpisodeNumber: 1, SourcePath: "s01e01.mkv", TargetPath: "Show - S01E01.mkv"}},
	)
	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-1"] = domain.PostActionTorrentView{
		Hash: "h-1", Present: true, SavePath: savePath,
		Files: []domain.InputSnapshotFile{{Path: "Show - S01E01.mkv"}},
	}
	files := newFakeFiles()
	svc := makeTestService(repo, torrents, nil, files, newFakeGuard())

	out1, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"})
	if err != nil {
		t.Fatalf("SaveNFO create failed: %v", err)
	}
	wantPath := filepath.Join(savePath, "Show - S01E01.nfo")
	if out1.Action != nfoActionCreated || out1.FilePath != wantPath {
		t.Fatalf("unexpected create outcome: %+v", out1)
	}

	out2, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: out1.NewRevision})
	if err != nil || out2.Action != nfoActionUpdated {
		t.Fatalf("expected updated action, got %+v / %v", out2, err)
	}

	files.removeErr = errors.New("permission denied")
	if _, err = svc.DeleteNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: out2.NewRevision}); !errors.Is(err, domain.ErrPostActionFilesystemFailed) {
		t.Fatalf("expected ErrPostActionFilesystemFailed, got %v", err)
	}
	if stillHas, _ := repo.GetCompletedForPostActions(ctx, key); !stillHas.Completed.Fact.Summary.HasNFO {
		t.Fatal("DB must keep HasNFO=true on FS delete error")
	}

	files.removeErr = nil
	delete(files.existing, wantPath)
	delOut, err := svc.DeleteNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: out2.NewRevision})
	if err != nil || !delOut.AlreadyAbsent || delOut.Action != "deleted" {
		t.Fatalf("unexpected delete outcome: %+v / %v", delOut, err)
	}
	if cleaned, _ := repo.GetCompletedForPostActions(ctx, key); cleaned.Completed.Fact.Summary.HasNFO || len(cleaned.Completed.Artifacts) != 0 {
		t.Fatalf("expected NFO removed from history, got %+v", cleaned.Completed)
	}
}

func TestNFO_AnimeFlatRenameSingleEpisodeWithTracksEligible(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "anime")
	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-1ep"}
	plan := domain.AnimeEnrichmentPlan{
		TorrentHash: "h-a1",
		Title:       "OVA",
		SeasonCode:  "S01",
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				VideoSourcePath: "OVA/ep1.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{Kind: domain.AnimeTrackKindAudio, Language: "ru", Group: "Dub", SourcePath: "OVA/ep1.mka"},
				},
			},
		},
	}
	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{Key: key, TorrentHash: "h-a1", Revision: "rev-1"},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				Summary:       domain.HistorySummaryData{Title: "OVA", Subtitle: "S01", EpisodeCount: 1, Strategy: domain.StrategyFlatRename},
				Renames: []domain.HistoryRename{
					{SourceName: "OVA/ep1.mkv", TargetName: "OVA/OVA - S01E01.mkv"},
					{SourceName: "OVA/ep1.mka", TargetName: "OVA/OVA - S01E01.ru.Dub.mka"},
				},
			},
		},
		Title:    "OVA",
		Season:   1,
		Strategy: domain.StrategyFlatRename,
		SavePath: savePath,
		PlanJSON: mustMarshal(plan),
	}
	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-a1"] = domain.PostActionTorrentView{
		Hash: "h-a1", Present: true, SavePath: savePath,
		Files: []domain.InputSnapshotFile{
			{Path: "OVA/OVA - S01E01.mkv"},
			{Path: "OVA/OVA - S01E01.ru.Dub.mka"},
		},
	}
	svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

	out, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"})
	if err != nil {
		t.Fatalf("expected 1-ep flat_rename NFO save to succeed, got %v", err)
	}
	if out.FilePath != filepath.Join(savePath, "OVA", "OVA - S01E01.nfo") {
		t.Fatalf("unexpected NFO path: %q", out.FilePath)
	}
}

func TestNFO_AnimeRemuxFromExternalArtifacts(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "media")
	targetDir := filepath.Join(mediaRoot, "Show", "Season 01")
	ep1Path := filepath.Join(targetDir, "Show - S01E01.mkv")
	ep2Path := filepath.Join(targetDir, "Show - S01E02.mkv")

	makeRec := func(id string, artifacts []domain.ExternalArtifact) *domain.PostActionRecord {
		return &domain.PostActionRecord{
			Completed: domain.CompletedEnrichment{
				Summary: domain.HistorySummary{
					Key:         domain.HistoryKey{ContentType: domain.CategoryAnime, ID: id},
					TorrentHash: "h-" + id,
					Revision:    "rev-1",
					HistorySummaryData: domain.HistorySummaryData{
						Title:        "Show",
						Subtitle:     "S01",
						Strategy:     domain.StrategyRemux,
						BasePath:     targetDir,
						EpisodeCount: len(artifacts),
					},
				},
				Fact: domain.EnrichmentFact{
					ReportVersion: domain.HistoryReportVersion,
					Revision:      "rev-1",
					TargetPath:    targetDir,
					Summary: domain.HistorySummaryData{
						Title:        "Show",
						Subtitle:     "S01",
						Strategy:     domain.StrategyRemux,
						BasePath:     targetDir,
						EpisodeCount: len(artifacts),
					},
					Scopes: []domain.HistoryScope{{Root: mediaRoot, MediaRoot: mediaRoot, PrivateDirs: []string{targetDir}}},
				},
				Artifacts: artifacts,
			},
			Title:      "Show",
			Season:     1,
			Strategy:   domain.StrategyRemux,
			TargetPath: targetDir,
		}
	}

	t.Run("single episode remux lifecycle without checkpoints", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-1ep"}
		repo := newFakeRepo()
		repo.seed(makeRec("a-remux-1ep", []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "h-a-remux-1ep", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Path, SourcePath: "raw/ep01.mkv"},
		}))
		files := newFakeFiles()
		files.existing[ep1Path] = []byte("mkv")
		svc := makeTestService(repo, newFakeTorrents(), nil, files, newFakeGuard())

		out1, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"})
		if err != nil {
			t.Fatalf("SaveNFO create failed: %v", err)
		}
		wantNFO := filepath.Join(targetDir, "Show - S01E01.nfo")
		if out1.Action != nfoActionCreated || out1.FilePath != wantNFO {
			t.Fatalf("unexpected create outcome: %+v", out1)
		}
		written := files.writtenNFO[wantNFO]
		if written == nil || written.Season != 1 || written.Episode != 1 {
			t.Fatalf("unexpected NFO metadata: %+v", written)
		}

		out2, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: out1.NewRevision})
		if err != nil || out2.Action != nfoActionUpdated {
			t.Fatalf("expected updated action, got %+v / %v", out2, err)
		}

		delOut, err := svc.DeleteNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: out2.NewRevision})
		if err != nil || delOut.Action != "deleted" || delOut.AlreadyAbsent {
			t.Fatalf("unexpected delete outcome: %+v / %v", delOut, err)
		}
	})

	t.Run("two episode remux rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-2ep"}
		repo := newFakeRepo()
		repo.seed(makeRec("a-remux-2ep", []domain.ExternalArtifact{
			{ContentType: domain.CategoryAnime, TorrentHash: "h-a-remux-2ep", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Path, SourcePath: "raw/ep01.mkv"},
			{ContentType: domain.CategoryAnime, TorrentHash: "h-a-remux-2ep", Kind: domain.ArtifactRemuxEpisode, FilePath: ep2Path, SourcePath: "raw/ep02.mkv"},
		}))
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		if _, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"}); !errors.Is(err, domain.ErrPostActionNFONotEligible) {
			t.Fatalf("expected ErrPostActionNFONotEligible for 2 episodes, got %v", err)
		}
	})

	t.Run("zero episode artifacts rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux-0ep"}
		repo := newFakeRepo()
		repo.seed(makeRec("a-remux-0ep", nil))
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		if _, err := svc.SaveNFO(ctx, &domain.PostActionNFORequest{Key: key, Revision: "rev-1"}); !errors.Is(err, domain.ErrPostActionNFONotEligible) {
			t.Fatalf("expected ErrPostActionNFONotEligible for 0 artifacts, got %v", err)
		}
	})
}
